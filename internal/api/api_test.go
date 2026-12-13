package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"usercounter/internal/api"
	"usercounter/internal/db"
)

// ---------------------------------------------------------------------------
// INTEGRATION TESTS
//
// Unlike a unit test, an integration test checks that several real pieces work
// TOGETHER: the HTTP router, the request handlers, and a real SQLite database.
//
// The app is deployed as TWO servers sharing one database — a PUBLIC counter
// server and an ADMIN flags server. Our test environment starts both against a
// fresh temp database, so we can talk to each over real HTTP and also prove the
// security boundary between them (see TestServerBoundaries).
//
// Run just these:   go test ./internal/api/ -v
// ---------------------------------------------------------------------------

// testEnv holds the two servers, both backed by the same fresh database file.
type testEnv struct {
	counter *httptest.Server // public: counter ops + read-only flag evaluate
	flags   *httptest.Server // admin: all flag config / experiment / audit

	counterSrv *api.Server // the public server itself, so tests can Flush() its evaluation log
}

// flush forces the public server to write its buffered flag evaluations to the
// database. Evaluation logging is batched (written every ~200ms, not per
// request), so analytics are eventually consistent -- a test that reads analytics
// right after evaluating must flush first.
func (e *testEnv) flush() { e.counterSrv.Flush() }

// newTestEnv spins up both servers against a brand-new SQLite database.
// t.TempDir() is cleaned up automatically, so every test starts empty.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	database, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Seed(database); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() { database.Close() })

	counterSrv := api.NewCounterServer(database, "") // "" = no static files
	env := &testEnv{
		counter:    httptest.NewServer(counterSrv),
		flags:      httptest.NewServer(api.NewFlagsServer(database, "")),
		counterSrv: counterSrv,
	}
	t.Cleanup(env.counter.Close)
	t.Cleanup(env.flags.Close)
	t.Cleanup(counterSrv.Close) // flushes + stops the evaluation batcher (runs before database.Close)
	return env
}

// counterResponse mirrors the JSON the API returns for a counter.
type counterResponse struct {
	ID    string `json:"id"`
	Value int64  `json:"value"`
}

// The full lifecycle a user performs: create -> increment (x3) -> get -> delete.
// This is the single most valuable integration test: it exercises every counter
// endpoint and the database in one realistic flow — all on the PUBLIC server.
func TestCounterLifecycle(t *testing.T) {
	env := newTestEnv(t)
	base := env.counter.URL

	// 1) CREATE
	res, err := http.Post(base+"/api/counters", "application/json",
		bytes.NewBufferString(`{"id":"demo-counter"}`))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create: want 201, got %d", res.StatusCode)
	}
	var created counterResponse
	decode(t, res, &created)
	if created.ID != "demo-counter" || created.Value != 0 {
		t.Fatalf("create: want {demo-counter,0}, got %+v", created)
	}

	// 2) INCREMENT three times; value should climb 1 -> 2 -> 3.
	for want := int64(1); want <= 3; want++ {
		res, err := http.Post(base+"/api/counters/demo-counter/increment", "", nil)
		if err != nil {
			t.Fatalf("increment request: %v", err)
		}
		var c counterResponse
		decode(t, res, &c)
		if c.Value != want {
			t.Fatalf("increment: want value %d, got %d", want, c.Value)
		}
	}

	// 3) GET the current value.
	res, err = http.Get(base + "/api/counters/demo-counter")
	if err != nil {
		t.Fatalf("get request: %v", err)
	}
	var got counterResponse
	decode(t, res, &got)
	if got.Value != 3 {
		t.Fatalf("get: want value 3, got %d", got.Value)
	}

	// 4) DELETE it.
	req, _ := http.NewRequest(http.MethodDelete, base+"/api/counters/demo-counter", nil)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("delete request: %v", err)
	}
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: want 204, got %d", res.StatusCode)
	}

	// 5) GET again -> 404, because it's gone.
	res, err = http.Get(base + "/api/counters/demo-counter")
	if err != nil {
		t.Fatalf("get-after-delete request: %v", err)
	}
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("get after delete: want 404, got %d", res.StatusCode)
	}
}

// Creating a counter with an illegal custom id must 400. This proves the pure
// counter.ValidateID logic (covered exhaustively by the UNIT tests) is actually
// wired into the create endpoint -- the seam a unit test alone can't check.
func TestCreateCounterRejectsInvalidID(t *testing.T) {
	env := newTestEnv(t)
	res, err := http.Post(env.counter.URL+"/api/counters", "application/json",
		bytes.NewBufferString(`{"id":"has a space"}`))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid id: want 400, got %d", res.StatusCode)
	}
}

// Incrementing a counter that was never created must 404 rather than silently
// creating one. Error cases matter as much as happy paths.
func TestIncrementMissingCounterReturns404(t *testing.T) {
	env := newTestEnv(t)
	res, err := http.Post(env.counter.URL+"/api/counters/nope/increment", "", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("want 404, got %d", res.StatusCode)
	}
}

// Concurrent increments of ONE counter must each get a unique value 1..N.
// With a read-after-write (UPDATE, then a separate SELECT) two requests can
// interleave and both read the same value; a single atomic
// "UPDATE ... RETURNING" statement can't.
func TestConcurrentIncrementsReturnUniqueValues(t *testing.T) {
	env := newTestEnv(t)
	base := env.counter.URL

	res, err := http.Post(base+"/api/counters", "application/json", bytes.NewBufferString(`{"id":"race"}`))
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("create: %v / %v", err, res)
	}
	res.Body.Close()

	const n = 60
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		values []int
	)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := http.Post(base+"/api/counters/race/increment", "", nil)
			if err != nil {
				t.Errorf("increment: %v", err)
				return
			}
			var c counterResponse
			decode(t, r, &c)
			mu.Lock()
			values = append(values, int(c.Value))
			mu.Unlock()
		}()
	}
	wg.Wait()

	sort.Ints(values)
	for i, v := range values {
		if v != i+1 {
			t.Fatalf("increments must return exactly 1..%d once each; got %v", n, values)
		}
	}
	if len(values) != n {
		t.Fatalf("want %d responses, got %d (%s)", n, len(values), fmt.Sprint(values))
	}
}

// The feature-flag evaluation must return "new" for someone below the rollout
// and "old" once we disable the flag. This spans BOTH servers: an admin changes
// the config on the flags server, and a user's evaluation on the public counter
// server immediately reflects it (they share the database).
func TestFlagEvaluateAndKillSwitch(t *testing.T) {
	env := newTestEnv(t)
	key := db.DefaultFlagKey

	// Admin bumps the rollout to 100% on the FLAGS server...
	setFlag(t, env.flags.URL, key, true, 100)
	// ...and the user's evaluation on the PUBLIC server now says "new".
	eval := evaluate(t, env.counter.URL, key, "alice")
	if eval.Variant != "new" {
		t.Fatalf("at 100%%, alice should be new, got %q", eval.Variant)
	}

	// Kill switch: disable the flag -> everyone is "old", even at 100%.
	setFlag(t, env.flags.URL, key, false, 100)
	eval = evaluate(t, env.counter.URL, key, "alice")
	if eval.Variant != "old" {
		t.Fatalf("with kill switch on, alice should be old, got %q", eval.Variant)
	}
}

// Analytics on the flags server should count the distinct users the PUBLIC
// server has evaluated — the two servers meet through the shared database.
func TestFlagAnalyticsCountsUsers(t *testing.T) {
	env := newTestEnv(t)
	key := db.DefaultFlagKey

	for _, u := range []string{"alice", "bob", "carol", "alice"} { // alice twice
		evaluate(t, env.counter.URL, key, u)
	}
	env.flush() // evaluation logging is batched; make the writes visible

	res, err := http.Get(env.flags.URL + "/api/flags/" + key + "/analytics")
	if err != nil {
		t.Fatalf("analytics request: %v", err)
	}
	var a struct {
		TotalEvaluations int `json:"totalEvaluations"`
		UniqueUsers      int `json:"uniqueUsers"`
	}
	decode(t, res, &a)
	if a.TotalEvaluations != 4 {
		t.Errorf("want 4 total evaluations, got %d", a.TotalEvaluations)
	}
	if a.UniqueUsers != 3 { // alice, bob, carol
		t.Errorf("want 3 unique users, got %d", a.UniqueUsers)
	}
}

// Targeting: an allowlisted user is served "new" even at 0% rollout. The admin
// sets the rule on the flags server; the user is evaluated on the public server.
func TestTargetingAllowlistOverridesRollout(t *testing.T) {
	env := newTestEnv(t)
	key := db.DefaultFlagKey

	// 0% rollout, but "carol" is on the allowlist. (allowDecrease: dropping the
	// seeded 30% to 0% is a ramp-down, and here we mean it.)
	body, _ := json.Marshal(map[string]any{
		"enabled": true, "rolloutPercentage": 0, "allowlist": []string{"carol"}, "allowDecrease": true,
	})
	req, _ := http.NewRequest(http.MethodPut, env.flags.URL+"/api/flags/"+key, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if _, err := http.DefaultClient.Do(req); err != nil {
		t.Fatalf("update request: %v", err)
	}

	if eval := evaluate(t, env.counter.URL, key, "carol"); eval.Variant != "new" {
		t.Errorf("allowlisted carol at 0%% should be new, got %q", eval.Variant)
	}
	if eval := evaluate(t, env.counter.URL, key, "bob"); eval.Variant != "old" {
		t.Errorf("non-targeted bob at 0%% should be old, got %q", eval.Variant)
	}
}

// Audit log: a change is recorded, and restoring a past version re-applies it.
// All on the admin flags server.
func TestHistoryAndRestore(t *testing.T) {
	env := newTestEnv(t)
	key := db.DefaultFlagKey

	// Seeded flag starts at 30%. Change it to 90%.
	setFlag(t, env.flags.URL, key, true, 90)

	// History should now contain that change (newest first).
	var history []struct {
		ID       int64 `json:"id"`
		Snapshot struct {
			RolloutPercentage int `json:"rolloutPercentage"`
		} `json:"snapshot"`
	}
	get, err := http.Get(env.flags.URL + "/api/flags/" + key + "/history")
	if err != nil {
		t.Fatalf("history request: %v", err)
	}
	decode(t, get, &history)
	if len(history) == 0 {
		t.Fatalf("expected at least one history entry")
	}
	if history[0].Snapshot.RolloutPercentage != 90 {
		t.Fatalf("newest snapshot should be 90%%, got %d", history[0].Snapshot.RolloutPercentage)
	}

	// Restore that 90% snapshot after moving to something else.
	setFlag(t, env.flags.URL, key, true, 10)
	restoreID := history[0].ID
	body, _ := json.Marshal(map[string]int64{"version": restoreID})
	res, err := http.Post(env.flags.URL+"/api/flags/"+key+"/restore", "application/json",
		bytes.NewReader(body))
	if err != nil {
		t.Fatalf("restore request: %v", err)
	}
	var restored struct {
		RolloutPercentage int `json:"rolloutPercentage"`
	}
	decode(t, res, &restored)
	if restored.RolloutPercentage != 90 {
		t.Errorf("after restore, rollout = %d%%, want 90%%", restored.RolloutPercentage)
	}
}

// TestRolloutDecreaseGuard verifies the ramp-down guardrail: lowering a live
// flag's rollout % is rejected with 409 unless the request acknowledges it with
// "allowDecrease": true. Raising the % and the kill switch are never blocked.
func TestRolloutDecreaseGuard(t *testing.T) {
	env := newTestEnv(t)
	key := db.DefaultFlagKey

	// putFlag sends a raw update and returns the HTTP status (body drained).
	putFlag := func(body map[string]any) int {
		t.Helper()
		blob, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPut, env.flags.URL+"/api/flags/"+key, bytes.NewReader(blob))
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("put flag: %v", err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	currentPct := func() int {
		t.Helper()
		var f struct {
			RolloutPercentage int `json:"rolloutPercentage"`
		}
		get, err := http.Get(env.flags.URL + "/api/flags/" + key)
		if err != nil {
			t.Fatalf("read flag: %v", err)
		}
		decode(t, get, &f)
		return f.RolloutPercentage
	}

	// Seeded at 30%. Raising is always fine.
	if code := putFlag(map[string]any{"enabled": true, "rolloutPercentage": 60}); code != http.StatusOK {
		t.Fatalf("raising 30%%->60%% should be 200, got %d", code)
	}

	// Lowering without acknowledgement is blocked, and must not change anything.
	if code := putFlag(map[string]any{"enabled": true, "rolloutPercentage": 10}); code != http.StatusConflict {
		t.Errorf("ramp-down without allowDecrease should be 409, got %d", code)
	}
	if pct := currentPct(); pct != 60 {
		t.Errorf("blocked ramp-down must not mutate the flag: rollout is %d%%, want 60%%", pct)
	}

	// The same lowering with an explicit acknowledgement goes through.
	if code := putFlag(map[string]any{"enabled": true, "rolloutPercentage": 10, "allowDecrease": true}); code != http.StatusOK {
		t.Errorf("ramp-down WITH allowDecrease should be 200, got %d", code)
	}
	if pct := currentPct(); pct != 10 {
		t.Errorf("acknowledged ramp-down should apply: rollout is %d%%, want 10%%", pct)
	}

	// The kill switch is the sanctioned abort, never a "decrease" -- always allowed
	// even though it drops everyone to old.
	if code := putFlag(map[string]any{"enabled": false, "rolloutPercentage": 100}); code != http.StatusOK {
		t.Errorf("kill switch should be 200, got %d", code)
	}
}

// TestServerBoundaries is the whole point of splitting the app in two: the
// PUBLIC counter server must not expose any way to read or change flag config or
// to list every counter, and the ADMIN flags server must not expose
// counter-mutation routes. These endpoints are simply absent from each mux, so a
// request for one gets a 4xx — never a 2xx that does the work.
func TestServerBoundaries(t *testing.T) {
	env := newTestEnv(t)
	key := db.DefaultFlagKey

	// absent asserts the server did NOT serve the endpoint. Any 4xx is fine (404
	// for a route that doesn't exist, 405 for a real path with the wrong method);
	// a 2xx/3xx would mean it's reachable — the failure we're guarding against.
	absent := func(what string, call func() (*http.Response, error)) {
		t.Helper()
		res, err := call()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		res.Body.Close()
		if res.StatusCode < 400 || res.StatusCode >= 500 {
			t.Errorf("%s should be unreachable, got %d", what, res.StatusCode)
		}
	}
	GET := func(url string) func() (*http.Response, error) {
		return func() (*http.Response, error) { return http.Get(url) }
	}

	// --- The PUBLIC counter server exposes no flag control plane. ---
	absent("public PUT /api/flags", func() (*http.Response, error) {
		body := bytes.NewBufferString(`{"enabled":true,"rolloutPercentage":100}`)
		req, _ := http.NewRequest(http.MethodPut, env.counter.URL+"/api/flags/"+key, body)
		req.Header.Set("Content-Type", "application/json")
		return http.DefaultClient.Do(req)
	})
	absent("public GET flag config", GET(env.counter.URL+"/api/flags/"+key))
	absent("public GET flag history", GET(env.counter.URL+"/api/flags/"+key+"/history"))
	// Accepts POST /api/counters (sign in) but not a GET that enumerates everyone.
	absent("public GET /api/counters (list)", GET(env.counter.URL+"/api/counters"))

	// The forbidden PUT above must not have changed anything: the flag is still
	// at its seeded 30%.
	var f struct {
		RolloutPercentage int `json:"rolloutPercentage"`
	}
	get, err := http.Get(env.flags.URL + "/api/flags/" + key)
	if err != nil {
		t.Fatalf("read flag: %v", err)
	}
	decode(t, get, &f)
	if f.RolloutPercentage != 30 {
		t.Errorf("public PUT must not mutate the flag: rollout is %d%%, want the seeded 30%%", f.RolloutPercentage)
	}

	// --- The ADMIN flags server exposes no counter-mutation routes. ---
	absent("admin POST .../increment", func() (*http.Response, error) {
		return http.Post(env.flags.URL+"/api/counters/steve/increment", "", nil)
	})
}

// --- test helpers ---

func decode(t *testing.T, res *http.Response, v any) {
	t.Helper()
	defer res.Body.Close()
	if err := json.NewDecoder(res.Body).Decode(v); err != nil {
		t.Fatalf("decode response: %v", err)
	}
}

type evalResponse struct {
	Variant string `json:"variant"`
	On      bool   `json:"on"`
	Bucket  int    `json:"bucket"`
}

// evaluate hits the PUBLIC counter server's read-only flag evaluation.
func evaluate(t *testing.T, counterURL, key, user string) evalResponse {
	t.Helper()
	res, err := http.Get(counterURL + "/api/flags/" + key + "/evaluate?userId=" + user)
	if err != nil {
		t.Fatalf("evaluate request: %v", err)
	}
	var e evalResponse
	decode(t, res, &e)
	return e
}

// setFlag hits the ADMIN flags server to change a flag's config.
func setFlag(t *testing.T, flagsURL, key string, enabled bool, pct int) {
	t.Helper()
	// This helper is the test's unrestricted "admin sets state" knob, so it always
	// acknowledges ramp-downs. The decrease guardrail is exercised directly in
	// TestRolloutDecreaseGuard.
	body, _ := json.Marshal(map[string]any{"enabled": enabled, "rolloutPercentage": pct, "allowDecrease": true})
	req, _ := http.NewRequest(http.MethodPut, flagsURL+"/api/flags/"+key, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("set flag request: %v", err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("set flag: want 200, got %d", res.StatusCode)
	}
	res.Body.Close()
}

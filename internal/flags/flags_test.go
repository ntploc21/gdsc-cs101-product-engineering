package flags

import (
	"fmt"
	"testing"
)

// ---------------------------------------------------------------------------
// UNIT TESTS
//
// A unit test checks ONE small piece of logic in complete isolation: no
// database, no network, no clock. Because flags.Evaluate is a pure function,
// we can test it exhaustively and fast (this whole file runs in milliseconds).
//
// Run just these:   go test ./internal/flags/ -v
// ---------------------------------------------------------------------------

const testFlagKey = "new-button-color"

// newFlag is a tiny helper to build a flag config for a test.
func newFlag(enabled bool, pct int) Flag {
	return Flag{Key: testFlagKey, Enabled: enabled, RolloutPercentage: pct}
}

// 1) Determinism: the SAME user with the SAME config always gets the SAME
//    answer. Without this, a user's button color could flicker on every click.
func TestEvaluate_IsDeterministic(t *testing.T) {
	f := newFlag(true, 50)
	first := Evaluate(f, "alice")
	for i := 0; i < 1000; i++ {
		got := Evaluate(f, "alice")
		if got.Variant != first.Variant || got.Bucket != first.Bucket {
			t.Fatalf("evaluation changed between calls: %+v vs %+v", first, got)
		}
	}
}

// 2) Kill switch: when the flag is disabled, EVERYONE gets "old" no matter what
//    their bucket or the rollout percentage is.
func TestEvaluate_KillSwitchSendsEveryoneToOld(t *testing.T) {
	f := newFlag(false, 100) // disabled, but 100% rollout
	for _, user := range []string{"alice", "bob", "carol", "dave", "erin"} {
		got := Evaluate(f, user)
		if got.Variant != VariantOld || got.On {
			t.Errorf("user %q: want old/off with kill switch, got %+v", user, got)
		}
	}
}

// 3) Edges: 0% means nobody, 100% means everybody.
func TestEvaluate_ZeroAndHundredPercent(t *testing.T) {
	users := []string{"alice", "bob", "carol", "dave", "erin", "frank"}

	zero := newFlag(true, 0)
	for _, u := range users {
		if Evaluate(zero, u).Variant != VariantOld {
			t.Errorf("at 0%%, user %q should be old", u)
		}
	}

	hundred := newFlag(true, 100)
	for _, u := range users {
		if Evaluate(hundred, u).Variant != VariantNew {
			t.Errorf("at 100%%, user %q should be new", u)
		}
	}
}

// 4) THE STICKY PROPERTY (the heart of a safe rollout):
//    As you ramp the percentage UP, a user who was already on "new" must NEVER
//    fall back to "old". We prove it by walking the percentage from 0 to 100
//    for many users and asserting the decision only ever flips old -> new.
func TestEvaluate_RollingUpIsSticky(t *testing.T) {
	for i := 0; i < 500; i++ {
		user := fmt.Sprintf("user-%d", i)
		wasOn := false
		for pct := 0; pct <= 100; pct++ {
			on := Evaluate(newFlag(true, pct), user).On
			if wasOn && !on {
				t.Fatalf("user %q flipped BACK to old when rollout rose to %d%% "+
					"(rollouts must be sticky)", user, pct)
			}
			wasOn = on
		}
	}
}

// 4b) TARGETING rules override the percentage rollout, in a defined order.
//     This is the platform behaviour: individual targeting beats the rollout.
func TestEvaluate_Targeting(t *testing.T) {
	// An allowlisted user is ON even at 0% rollout.
	allow := Flag{Key: testFlagKey, Enabled: true, RolloutPercentage: 0, Allowlist: []string{"vip"}}
	if got := Evaluate(allow, "vip"); got.Variant != VariantNew {
		t.Errorf("allowlisted user at 0%% should be new, got %+v", got)
	}

	// A blocklisted user is OFF even at 100% rollout.
	block := Flag{Key: testFlagKey, Enabled: true, RolloutPercentage: 100, Blocklist: []string{"banned"}}
	if got := Evaluate(block, "banned"); got.Variant != VariantOld {
		t.Errorf("blocklisted user at 100%% should be old, got %+v", got)
	}

	// The kill switch still beats an allowlist.
	killed := Flag{Key: testFlagKey, Enabled: false, RolloutPercentage: 100, Allowlist: []string{"vip"}}
	if got := Evaluate(killed, "vip"); got.Variant != VariantOld {
		t.Errorf("kill switch should beat allowlist, got %+v", got)
	}

	// Blocklist beats allowlist when a user is (mis)configured into both.
	both := Flag{Key: testFlagKey, Enabled: true, RolloutPercentage: 100, Allowlist: []string{"x"}, Blocklist: []string{"x"}}
	if got := Evaluate(both, "x"); got.Variant != VariantOld {
		t.Errorf("blocklist should beat allowlist, got %+v", got)
	}
}

// 5) Buckets are always in range [0, 100).
func TestBucket_AlwaysInRange(t *testing.T) {
	for i := 0; i < 10000; i++ {
		b := BucketFor(testFlagKey, fmt.Sprintf("user-%d", i))
		if b < 0 || b >= 100 {
			t.Fatalf("bucket out of range: %d", b)
		}
	}
}

// 6) Distribution sanity: across a large population, roughly N% of users should
//    be enabled at N% rollout. A badly distributed hash would fail this.
func TestEvaluate_DistributionRoughlyMatchesPercentage(t *testing.T) {
	const population = 10000
	for _, pct := range []int{10, 30, 60, 90} {
		f := newFlag(true, pct)
		on := 0
		for i := 0; i < population; i++ {
			if Evaluate(f, fmt.Sprintf("user-%d", i)).On {
				on++
			}
		}
		gotPct := float64(on) / float64(population) * 100
		// Allow a 4 percentage-point tolerance for hashing noise.
		if gotPct < float64(pct)-4 || gotPct > float64(pct)+4 {
			t.Errorf("at %d%% rollout, %.1f%% of users were enabled (want ~%d%%)",
				pct, gotPct, pct)
		}
	}
}

// 7) Table-driven test: a compact way to cover many cases at once and a common Go
//    testing style.
func TestEvaluate_TableDriven(t *testing.T) {
	// "alice" happens to land in a low bucket; we look it up so the test stays
	// correct even if the hash changes.
	aliceBucket := BucketFor(testFlagKey, "alice")

	tests := []struct {
		name     string
		enabled  bool
		pct      int
		wantNew  bool
	}{
		{"disabled always old", false, 100, false},
		{"just below alice's bucket", true, aliceBucket, false},
		{"just above alice's bucket", true, aliceBucket + 1, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(Flag{Key: testFlagKey, Enabled: tc.enabled, RolloutPercentage: tc.pct}, "alice")
			gotNew := got.Variant == VariantNew
			if gotNew != tc.wantNew {
				t.Errorf("got new=%v, want new=%v (%+v)", gotNew, tc.wantNew, got)
			}
		})
	}
}

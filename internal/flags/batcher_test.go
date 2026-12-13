package flags_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"usercounter/internal/db"
	"usercounter/internal/flags"
)

// ---------------------------------------------------------------------------
// EvalBatcher tests. The batcher turns "one INSERT (= one commit) per flag
// evaluation" into "one transaction per ~200ms". It lives in an external test
// package (flags_test) because it needs the real database, and the db package
// imports flags.
// ---------------------------------------------------------------------------

func newStore(t *testing.T) (*flags.Store, *sql.DB) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "batch.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := db.Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return flags.NewStore(database), database
}

func count(t *testing.T, database *sql.DB) int {
	t.Helper()
	var n int
	if err := database.QueryRow(`SELECT COUNT(*) FROM flag_evaluations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func eval(user string) flags.Evaluation {
	return flags.Evaluation{FlagKey: "new-button-color", UserID: user, Variant: "old"}
}

// Slow ticker so only an explicit Flush (or Close) can write: proves Flush works.
var manual = flags.BatcherOptions{FlushEvery: time.Hour, MaxBatch: 1000, MaxBuffer: 100000}

func TestBatcher_FlushWritesEverythingQueued(t *testing.T) {
	store, database := newStore(t)
	b := flags.NewEvalBatcher(store, manual)
	defer b.Close()

	for i := 0; i < 25; i++ {
		b.Log(eval(fmt.Sprintf("u%d", i)))
	}
	if got := count(t, database); got != 0 {
		t.Fatalf("rows should still be buffered, found %d in DB", got)
	}
	b.Flush()
	if got := count(t, database); got != 25 {
		t.Fatalf("after Flush want 25 rows, got %d", got)
	}
}

func TestBatcher_BackgroundFlushHappensOnItsOwn(t *testing.T) {
	store, database := newStore(t)
	b := flags.NewEvalBatcher(store, flags.BatcherOptions{FlushEvery: 20 * time.Millisecond, MaxBatch: 1000, MaxBuffer: 1000})
	defer b.Close()

	b.Log(eval("alice"))
	deadline := time.Now().Add(3 * time.Second)
	for count(t, database) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("row was never flushed by the background loop")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestBatcher_FlushesEarlyWhenBatchIsFull(t *testing.T) {
	store, database := newStore(t)
	b := flags.NewEvalBatcher(store, flags.BatcherOptions{FlushEvery: time.Hour, MaxBatch: 10, MaxBuffer: 1000})
	defer b.Close()

	for i := 0; i < 10; i++ {
		b.Log(eval(fmt.Sprintf("u%d", i)))
	}
	deadline := time.Now().Add(3 * time.Second)
	for count(t, database) < 10 {
		if time.Now().After(deadline) {
			t.Fatalf("a full batch should flush without waiting for the ticker; have %d rows", count(t, database))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A graceful shutdown (systemd stop / deploy) must not lose the pending batch.
func TestBatcher_CloseFlushes(t *testing.T) {
	store, database := newStore(t)
	b := flags.NewEvalBatcher(store, manual)
	b.Log(eval("alice"))
	b.Log(eval("bob"))
	b.Close()
	if got := count(t, database); got != 2 {
		t.Fatalf("Close should flush: want 2 rows, got %d", got)
	}
	b.Close() // idempotent
}

// Logging is best-effort and must never block or break a request: when the
// buffer is full the row is dropped (and counted), not queued forever.
func TestBatcher_DropsWhenBufferFull(t *testing.T) {
	store, database := newStore(t)
	b := flags.NewEvalBatcher(store, flags.BatcherOptions{FlushEvery: time.Hour, MaxBatch: 1000, MaxBuffer: 5})
	defer b.Close()

	for i := 0; i < 8; i++ {
		b.Log(eval(fmt.Sprintf("u%d", i)))
	}
	if got := b.Dropped(); got != 3 {
		t.Errorf("want 3 dropped, got %d", got)
	}
	b.Flush()
	if got := count(t, database); got != 5 {
		t.Errorf("want the 5 buffered rows written, got %d", got)
	}
}

// evaluated_at is when the user was evaluated, NOT when the batch happened to
// be written.
func TestBatcher_TimestampsAtEnqueueNotFlush(t *testing.T) {
	store, database := newStore(t)
	b := flags.NewEvalBatcher(store, manual)
	defer b.Close()

	b.Log(eval("alice"))
	time.Sleep(1200 * time.Millisecond) // RFC3339 has 1s resolution
	b.Flush()

	var ts string
	if err := database.QueryRow(`SELECT evaluated_at FROM flag_evaluations`).Scan(&ts); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t.Fatal(err)
	}
	if age := time.Since(at); age < time.Second {
		t.Errorf("timestamp looks like flush time (age %v); want enqueue time", age)
	}
}

// Run with -race: many request goroutines logging while the loop flushes.
func TestBatcher_ConcurrentLogging(t *testing.T) {
	store, database := newStore(t)
	b := flags.NewEvalBatcher(store, flags.BatcherOptions{FlushEvery: 5 * time.Millisecond, MaxBatch: 50, MaxBuffer: 100000})

	var wg sync.WaitGroup
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				b.Log(eval(fmt.Sprintf("g%d-%d", g, i)))
			}
		}(g)
	}
	wg.Wait()
	b.Close()

	if got := count(t, database); got != 1000 {
		t.Fatalf("want 1000 rows, got %d (dropped %d)", got, b.Dropped())
	}
}

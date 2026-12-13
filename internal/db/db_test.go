package db

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// These tests pin down the *performance-relevant* SQLite settings, so a refactor
// can't silently undo them. They are integration-flavoured (a real database file)
// because a PRAGMA only means something on a live connection.

func openTemp(t *testing.T) *sql.DB {
	t.Helper()
	database, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return database
}

// WAL + synchronous=NORMAL: commits no longer fsync individually (only at
// checkpoints). In WAL mode that is still corruption-safe; the trade-off is that
// an OS crash / power loss can drop the last few commits.
func TestOpen_UsesWALAndNormalSynchronous(t *testing.T) {
	database := openTemp(t)

	var mode string
	if err := database.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}

	var sync int
	if err := database.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if sync != 1 { // 0=OFF 1=NORMAL 2=FULL
		t.Errorf("synchronous = %d, want 1 (NORMAL)", sync)
	}
}

// The dashboard polls "list all counters ordered by created_at" every 2s, and
// analytics runs "distinct users for a flag". Both must be served by an index
// rather than a full scan + sort.
func TestMigrate_CreatesQueryIndexes(t *testing.T) {
	database := openTemp(t)

	for _, name := range []string{"idx_counters_created", "idx_eval_flag_user"} {
		var got string
		err := database.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&got)
		if err != nil {
			t.Errorf("index %s missing: %v", name, err)
		}
	}

	plan := func(q string) string {
		rows, err := database.Query(`EXPLAIN QUERY PLAN ` + q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var b strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			b.WriteString(detail + "\n")
		}
		return b.String()
	}

	if p := plan(`SELECT id, value, created_at FROM counters ORDER BY created_at ASC`); strings.Contains(p, "TEMP B-TREE") {
		t.Errorf("counters list still sorts in a temp b-tree:\n%s", p)
	}
	if p := plan(`SELECT DISTINCT user_id FROM flag_evaluations WHERE flag_key = 'k'`); !strings.Contains(p, "idx_eval_flag_user") {
		t.Errorf("distinct-users query does not use idx_eval_flag_user:\n%s", p)
	}
}

// Migrate runs on every start-up against existing databases, so it must be
// idempotent (the new indexes use IF NOT EXISTS).
func TestMigrate_IsIdempotent(t *testing.T) {
	database := openTemp(t)
	if err := Migrate(database); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

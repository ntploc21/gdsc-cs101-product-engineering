// Package db owns the SQLite connection, the schema, and the seed data.
package db

import (
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"time"

	"usercounter/internal/flags"

	// Pure-Go SQLite driver: registers the "sqlite" driver name. No CGO, no C
	// compiler, no external database server -- the whole DB is one file.
	_ "modernc.org/sqlite"
)

// DefaultFlagKey is the feature flag used by the app (the button color rollout). The canonical
// definition lives in the flags package; re-exported here for convenience.
var DefaultFlagKey = flags.DefaultFlagKey

// DemoUsers are optional sample counters (see SEED_DEMO_USERS) with known users
// to test against. Each user id also doubles as its feature-flag bucketing key.
//
// These names were hand-picked so their fixed buckets spread evenly across
// 0..99, which makes rollout behaviour predictable in manual tests:
//
//	bucket:  steve 7 | amy 13 | quinn 25 | chris 35 | wendy 45 |
//	         ivan 56 | sam 63 | bob 75 | uma 85 | carol 97
//
//	at 30% rollout -> steve, amy, quinn are ON            (3/10)
//	at 60% rollout -> + chris, wendy, ivan flip ON        (6/10)  <- nobody flips back
//	kill switch    -> everyone OFF
var DemoUsers = []string{
	"steve", "amy", "quinn", "chris", "wendy",
	"ivan", "sam", "bob", "uma", "carol",
}

// Open opens (creating if needed) the SQLite database at path.
func Open(path string) (*sql.DB, error) {
	// busy_timeout: wait instead of erroring if the file is briefly locked.
	// journal_mode=WAL: better read/write concurrency.
	// synchronous=NORMAL: in WAL mode, don't fsync on every commit (only when the
	// WAL is checkpointed). The database can't be corrupted by this; the trade-off
	// is that an OS crash or power loss may lose the last few committed
	// transactions. A process crash loses nothing. For a counter + analytics log
	// that is the right trade -- and it removes the per-write disk sync that
	// dominated latency under load.
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", path)
	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite is happiest with a single writer. Serializing access through one
	// connection keeps access simple and lock-free. (Under heavy load this single
	// connection can become the bottleneck; see loadtest/README.md.)
	database.SetMaxOpenConns(1)
	if err := database.Ping(); err != nil {
		return nil, err
	}
	return database, nil
}

// Migrate creates the tables if they don't exist.
func Migrate(database *sql.DB) error {
	_, err := database.Exec(`
CREATE TABLE IF NOT EXISTS counters (
  id         TEXT PRIMARY KEY,
  value      INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS feature_flags (
  key                TEXT PRIMARY KEY,
  description        TEXT NOT NULL DEFAULT '',
  enabled            INTEGER NOT NULL DEFAULT 0,
  rollout_percentage INTEGER NOT NULL DEFAULT 0,
  allowlist          TEXT NOT NULL DEFAULT '',
  blocklist          TEXT NOT NULL DEFAULT '',
  updated_at         TEXT NOT NULL
);

-- Audit log: one row per configuration change (for history + one-click restore).
CREATE TABLE IF NOT EXISTS flag_changes (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  flag_key   TEXT NOT NULL,
  actor      TEXT NOT NULL,
  summary    TEXT NOT NULL,
  snapshot   TEXT NOT NULL,
  changed_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_changes_flag ON flag_changes(flag_key);

CREATE TABLE IF NOT EXISTS flag_evaluations (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  flag_key     TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  variant      TEXT NOT NULL,
  evaluated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_eval_flag ON flag_evaluations(flag_key);

-- The dashboard polls "all counters, oldest first" every 2s: serve it from an
-- index instead of a full scan + sort.
CREATE INDEX IF NOT EXISTS idx_counters_created ON counters(created_at);

-- Analytics asks for the DISTINCT users of a flag: a covering (flag_key, user_id)
-- index answers that without touching the table. (idx_eval_flag stays: it serves
-- "newest 20 for this flag", because an index on flag_key alone is implicitly
-- ordered by rowid.)
CREATE INDEX IF NOT EXISTS idx_eval_flag_user ON flag_evaluations(flag_key, user_id);
`)
	if err != nil {
		return err
	}

	// Add targeting columns to databases created before this feature existed.
	// SQLite has no "ADD COLUMN IF NOT EXISTS", so we just try and ignore the
	// "duplicate column" error on databases that already have them.
	for _, col := range []string{"allowlist", "blocklist"} {
		database.Exec(fmt.Sprintf(
			`ALTER TABLE feature_flags ADD COLUMN %s TEXT NOT NULL DEFAULT ''`, col))
	}
	return nil
}

// Seed inserts the feature flag and (optionally) the sample users if they aren't there yet. It is
// safe to call on every startup (INSERT OR IGNORE never overwrites live edits).
func Seed(database *sql.DB) error {
	now := time.Now().UTC().Format(time.RFC3339)

	// The flag starts ON at a 30% rollout.
	if _, err := database.Exec(
		`INSERT OR IGNORE INTO feature_flags
		   (key, description, enabled, rollout_percentage, updated_at)
		 VALUES (?, ?, 1, 30, ?)`,
		DefaultFlagKey, "Show the new button color to a percentage of users", now,
	); err != nil {
		return err
	}

	// Sample users are NOT seeded by default. Set SEED_DEMO_USERS=true to boot with
	// the 10 sample counters pre-populated (e.g. for manual flag testing). The flag seed
	// above is unaffected.
	if !seedDemoUsers() {
		return nil
	}

	for _, u := range DemoUsers {
		if _, err := database.Exec(
			`INSERT OR IGNORE INTO counters (id, value, created_at) VALUES (?, 0, ?)`,
			u, now,
		); err != nil {
			return err
		}
	}
	return nil
}

// seedDemoUsers reports whether the sample users should be seeded. It's false
// unless SEED_DEMO_USERS is explicitly set to a truthy value ("true", "1", ...).
func seedDemoUsers() bool {
	v := os.Getenv("SEED_DEMO_USERS")
	if v == "" {
		return false
	}
	parsed, err := strconv.ParseBool(v)
	if err != nil {
		return false // unrecognized value -> keep default behavior
	}
	return parsed
}

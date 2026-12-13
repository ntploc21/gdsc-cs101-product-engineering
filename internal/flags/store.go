package flags

import (
	"database/sql"
	"errors"
	"time"
)

// ErrNotFound is returned when a flag key does not exist.
var ErrNotFound = errors.New("flag not found")

// ErrDecreaseBlocked is returned when an update would lower a live flag's rollout
// percentage without the caller explicitly acknowledging the ramp-down. Reducing
// the percentage is the one config change that flips users who already have the
// feature back to the old experience, so we make it a deliberate act.
var ErrDecreaseBlocked = errors.New("rollout percentage decrease requires acknowledgement")

// Store persists flag configuration and evaluation history in SQLite.
type Store struct {
	db *sql.DB
}

// NewStore wraps an open database handle.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Get loads a single flag's configuration, including its targeting lists.
func (s *Store) Get(key string) (Flag, error) {
	var (
		f                  Flag
		enabledInt         int
		updated            string
		allowCSV, blockCSV string
	)
	err := s.db.QueryRow(
		`SELECT key, description, enabled, rollout_percentage, allowlist, blocklist, updated_at
		   FROM feature_flags WHERE key = ?`, key,
	).Scan(&f.Key, &f.Description, &enabledInt, &f.RolloutPercentage, &allowCSV, &blockCSV, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Flag{}, ErrNotFound
	}
	if err != nil {
		return Flag{}, err
	}
	f.Enabled = enabledInt != 0
	f.Allowlist = parseList(allowCSV)
	f.Blocklist = parseList(blockCSV)
	f.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
	return f, nil
}

// Update applies a new configuration to a flag and records the change in the
// audit log. The percentage is clamped to 0..100. actor is a label for who made
// the change (there's no auth, so the dashboard just sends "admin").
//
// allowDecrease is the operator's explicit acknowledgement that they intend to
// lower the rollout percentage of a live flag. Without it, a ramp-down is
// rejected with ErrDecreaseBlocked (see the guardrail below).
func (s *Store) Update(key string, cfg FlagConfig, actor string, allowDecrease bool) (Flag, error) {
	old, err := s.Get(key) // also gives us "not found" and the before-state for the diff
	if err != nil {
		return Flag{}, err
	}

	pct := cfg.RolloutPercentage
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}

	// Guardrail: reducing the rollout % is the only change that flips users who
	// already have the feature back to "old" -- everything else (raising %,
	// allowlisting) is additive. Block a ramp-down unless it's explicitly
	// acknowledged. We never block the kill switch (cfg.Enabled == false) or
	// re-enabling a flag that was off: in both cases no user is mid-experience
	// with the feature, so nobody gets yanked back.
	if !allowDecrease && old.Enabled && cfg.Enabled && pct < old.RolloutPercentage {
		return Flag{}, ErrDecreaseBlocked
	}

	if _, err := s.db.Exec(
		`UPDATE feature_flags
		    SET enabled = ?, rollout_percentage = ?, allowlist = ?, blocklist = ?, updated_at = ?
		  WHERE key = ?`,
		boolToInt(cfg.Enabled), pct, joinList(cfg.Allowlist), joinList(cfg.Blocklist),
		time.Now().UTC().Format(time.RFC3339), key,
	); err != nil {
		return Flag{}, err
	}

	updated, err := s.Get(key)
	if err != nil {
		return Flag{}, err
	}
	if summary := diffFlags(old, updated); summary != "" {
		_ = s.logChange(key, actor, summary, updated) // best-effort audit entry
	}
	return updated, nil
}

// LogEvaluation records that a user was shown a particular variant. The
// dashboard reads this table to build its analytics.
func (s *Store) LogEvaluation(e Evaluation) error {
	_, err := s.db.Exec(
		`INSERT INTO flag_evaluations (flag_key, user_id, variant, evaluated_at)
		 VALUES (?, ?, ?, ?)`,
		e.FlagKey, e.UserID, e.Variant, time.Now().UTC().Format(time.RFC3339),
	)
	return err
}

// RecentEval is one row of evaluation history.
type RecentEval struct {
	UserID      string    `json:"userId"`
	Variant     string    `json:"variant"`
	EvaluatedAt time.Time `json:"evaluatedAt"`
}

// Analytics is an aggregated view of a flag's evaluation history, recomputed
// against the flag's CURRENT configuration.
type Analytics struct {
	FlagKey          string       `json:"flagKey"`
	TotalEvaluations int          `json:"totalEvaluations"`
	UniqueUsers      int          `json:"uniqueUsers"`
	OnNew            int          `json:"onNew"` // distinct users currently on "new"
	OnOld            int          `json:"onOld"` // distinct users currently on "old"
	Recent           []RecentEval `json:"recent"`
}

// Analytics summarizes evaluation history for a flag. The new/old split is
// recomputed for the flag's current config, so raising the rollout percentage
// immediately shifts users from "old" to "new" here -- a nice way to watch a
// rollout happen live.
func (s *Store) Analytics(f Flag) (Analytics, error) {
	a := Analytics{FlagKey: f.Key, Recent: []RecentEval{}}

	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM flag_evaluations WHERE flag_key = ?`, f.Key,
	).Scan(&a.TotalEvaluations); err != nil {
		return a, err
	}

	// Re-evaluate every distinct user against the current config.
	rows, err := s.db.Query(
		`SELECT DISTINCT user_id FROM flag_evaluations WHERE flag_key = ?`, f.Key)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return a, err
		}
		a.UniqueUsers++
		if Evaluate(f, uid).Variant == VariantNew {
			a.OnNew++
		} else {
			a.OnOld++
		}
	}
	if err := rows.Err(); err != nil {
		return a, err
	}

	// Most recent 20 evaluations, newest first.
	rr, err := s.db.Query(
		`SELECT user_id, variant, evaluated_at
		   FROM flag_evaluations WHERE flag_key = ?
		  ORDER BY id DESC LIMIT 20`, f.Key)
	if err != nil {
		return a, err
	}
	defer rr.Close()
	for rr.Next() {
		var (
			re RecentEval
			t  string
		)
		if err := rr.Scan(&re.UserID, &re.Variant, &t); err != nil {
			return a, err
		}
		re.EvaluatedAt, _ = time.Parse(time.RFC3339, t)
		a.Recent = append(a.Recent, re)
	}
	return a, rr.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

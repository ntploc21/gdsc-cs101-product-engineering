package counter

import (
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound is returned when a counter id does not exist.
var ErrNotFound = errors.New("counter not found")

// ErrExists is returned when creating a counter whose id is already taken.
var ErrExists = errors.New("counter already exists")

// ErrInvalidID is returned when a user-supplied counter id fails ValidateID.
var ErrInvalidID = errors.New("invalid counter id")

// MaxIDLen bounds how long a counter id may be. Longer than this is almost
// always a mistake (or abuse), so we reject it before touching the database.
const MaxIDLen = 64

// Counter is a single named tally.
type Counter struct {
	ID        string    `json:"id"`
	Value     int64     `json:"value"`
	CreatedAt time.Time `json:"createdAt"`
}

// NewID generates a short, URL-friendly random id like "u_a1b2c3d4".
func NewID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
	return "u_" + strings.ToLower(enc)
}

// ValidateID checks a user-supplied counter id WITHOUT touching the database.
// This is the kind of small, PURE function unit tests love: a string goes in,
// an error (or nil) comes out, and the same input always gives the same answer.
//
// Rules: 1..MaxIDLen characters, each a letter, digit, '_' or '-'. No spaces,
// no punctuation, no emoji -- that keeps ids URL-safe and easy to type.
func ValidateID(id string) error {
	if id == "" {
		return fmt.Errorf("%w: id is empty", ErrInvalidID)
	}
	if len(id) > MaxIDLen {
		return fmt.Errorf("%w: id is longer than %d characters", ErrInvalidID, MaxIDLen)
	}
	for _, r := range id {
		if !isIDChar(r) {
			return fmt.Errorf("%w: %q is not allowed (use letters, digits, '_' or '-')", ErrInvalidID, r)
		}
	}
	return nil
}

// isIDChar reports whether r is allowed in a counter id.
func isIDChar(r rune) bool {
	return r >= 'a' && r <= 'z' ||
		r >= 'A' && r <= 'Z' ||
		r >= '0' && r <= '9' ||
		r == '_' || r == '-'
}

// Store persists counters in SQLite. Notice how thin these methods are: they
// are almost pure database I/O, which is why we cover them with INTEGRATION
// tests (real HTTP + real DB). The pure logic that IS worth a fast unit test --
// checking a user-supplied id -- lives in ValidateID above, not in here.
type Store struct {
	db *sql.DB
}

// NewStore wraps an open database handle.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Create inserts a new counter starting at 0.
func (s *Store) Create(id string) (Counter, error) {
	now := time.Now().UTC()
	_, err := s.db.Exec(
		`INSERT INTO counters (id, value, created_at) VALUES (?, 0, ?)`,
		id, now.Format(time.RFC3339),
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "PRIMARY") {
			return Counter{}, ErrExists
		}
		return Counter{}, err
	}
	return Counter{ID: id, Value: 0, CreatedAt: now}, nil
}

// Get returns one counter, or ErrNotFound.
func (s *Store) Get(id string) (Counter, error) {
	var (
		c       Counter
		created string
	)
	err := s.db.QueryRow(
		`SELECT id, value, created_at FROM counters WHERE id = ?`, id,
	).Scan(&c.ID, &c.Value, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Counter{}, ErrNotFound
	}
	if err != nil {
		return Counter{}, err
	}
	c.CreatedAt, _ = time.Parse(time.RFC3339, created)
	return c, nil
}

// Increment adds 1 to a counter and returns the new value.
//
// It is ONE atomic statement (UPDATE ... RETURNING): the value we hand back is
// exactly the one this call produced. The old "UPDATE, then SELECT" pair was two
// round trips, and between them another request could increment too -- so two
// callers could be told the same number.
func (s *Store) Increment(id string) (Counter, error) {
	var (
		c       Counter
		created string
	)
	err := s.db.QueryRow(
		`UPDATE counters SET value = value + 1 WHERE id = ?
		 RETURNING id, value, created_at`, id,
	).Scan(&c.ID, &c.Value, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Counter{}, ErrNotFound
	}
	if err != nil {
		return Counter{}, err
	}
	c.CreatedAt, _ = time.Parse(time.RFC3339, created)
	return c, nil
}

// Delete removes a counter, or returns ErrNotFound.
func (s *Store) Delete(id string) error {
	res, err := s.db.Exec(`DELETE FROM counters WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// List returns all counters, oldest first.
func (s *Store) List() ([]Counter, error) {
	rows, err := s.db.Query(
		`SELECT id, value, created_at FROM counters ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Counter{}
	for rows.Next() {
		var (
			c       Counter
			created string
		)
		if err := rows.Scan(&c.ID, &c.Value, &created); err != nil {
			return nil, err
		}
		c.CreatedAt, _ = time.Parse(time.RFC3339, created)
		out = append(out, c)
	}
	return out, rows.Err()
}

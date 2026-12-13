package counter

import (
	"errors"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// UNIT TESTS
//
// A unit test checks ONE small piece of logic in complete isolation: no
// database, no network, no clock. counter.ValidateID is a PURE function -- a
// string goes in, an error (or nil) comes out -- so we can test it exhaustively
// and instantly (this whole file runs in well under a millisecond).
//
// Why this function and not Create/Increment/Delete? Those are almost pure
// database I/O, which we cover with INTEGRATION tests. Validating a user's id is
// pure logic, and pure logic is exactly what unit tests are best at. Match the test type to the
// code.
//
// Run just these:   go test ./internal/counter/ -v
// ---------------------------------------------------------------------------

// 1) Table-driven test: the clearest way to cover many cases in one place, and a
//    common Go style. Each row is one
//    (input, expectation) pair; a single loop runs them all as sub-tests. Note
//    how we test the EDGES (empty, too long, bad characters), not just the happy
//    path -- that's where bugs hide.
func TestValidateID(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		wantErr bool
	}{
		{"simple name", "alice", false},
		{"with digits", "user42", false},
		{"underscore and dash", "team_a-01", false},
		{"single character", "x", false},
		{"exactly max length", strings.Repeat("a", MaxIDLen), false},

		{"empty is rejected", "", true},
		{"space is rejected", "alice smith", true},
		{"slash is rejected", "a/b", true},
		{"emoji is rejected", "cool\U0001F60E", true},
		{"too long is rejected", strings.Repeat("a", MaxIDLen+1), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateID(tc.id)
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateID(%q) error = %v, wantErr = %v", tc.id, err, tc.wantErr)
			}
		})
	}
}

// 2) Rejections must be reported as ErrInvalidID so callers (like the HTTP
//    handler) can translate them into a 400. errors.Is checks the wrapped
//    sentinel, not the exact human-readable message.
func TestValidateID_WrapsErrInvalidID(t *testing.T) {
	err := ValidateID("nope!")
	if !errors.Is(err, ErrInvalidID) {
		t.Errorf("want error to wrap ErrInvalidID, got %v", err)
	}
}

// 3) An invariant worth locking down: every id we generate ourselves must pass
//    our own validator. If NewID ever produced something ValidateID rejected,
//    creating a counter without a custom id would 400 -- a nasty, hard-to-spot
//    bug. One tiny test guards that whole class of failure.
func TestNewID_IsAlwaysValid(t *testing.T) {
	for i := 0; i < 1000; i++ {
		id := NewID()
		if err := ValidateID(id); err != nil {
			t.Fatalf("NewID() produced an invalid id %q: %v", id, err)
		}
	}
}

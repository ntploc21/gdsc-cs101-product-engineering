package flags

import "time"

// DefaultFlagKey is the app's feature flag (the button color rollout). It lives here so every package agrees on one name.
const DefaultFlagKey = "new-button-color"

// Variant names the experience a user is served for a flag.
const (
	VariantNew = "new" // the feature is ON  (e.g. the fancy new button color)
	VariantOld = "old" // the feature is OFF (the original experience)
)

// Flag is the stored configuration for one feature flag.
type Flag struct {
	Key               string    `json:"key"`
	Description       string    `json:"description"`
	Enabled           bool      `json:"enabled"`           // master on/off (kill switch)
	RolloutPercentage int       `json:"rolloutPercentage"` // 0..100
	Allowlist         []string  `json:"allowlist"`         // targeting: always ON, ignores %
	Blocklist         []string  `json:"blocklist"`         // targeting: always OFF, ignores %
	UpdatedAt         time.Time `json:"updatedAt"`
}

// FlagConfig is the mutable part of a flag that an operator can change from the
// dashboard.
type FlagConfig struct {
	Enabled           bool     `json:"enabled"`
	RolloutPercentage int      `json:"rolloutPercentage"`
	Allowlist         []string `json:"allowlist"`
	Blocklist         []string `json:"blocklist"`
}

// Evaluation is the decision for one (flag, user) pair.
type Evaluation struct {
	FlagKey string `json:"flagKey"`
	UserID  string `json:"userId"`
	Variant string `json:"variant"` // "new" or "old"
	On      bool   `json:"on"`      // is the feature active for this user?
	Bucket  int    `json:"bucket"`  // 0..99 -- fixed for this user
	Reason  string `json:"reason"`  // human-readable explanation
}

// Evaluate decides which variant a user should receive for a flag.
//
// This is a PURE function: given the same flag config and user id it always
// returns the same result. It touches no database, no clock, and no randomness.
// That is exactly why it is the ideal target for UNIT TESTS -- see flags_test.go.
//
// The rules are checked in the same order real platforms use -- individual
// TARGETING first, then the percentage rollout:
//
//	1. kill switch   -> flag disabled means everyone gets old
//	2. blocklist     -> this user is forced OFF (even at 100%)
//	3. allowlist     -> this user is forced ON  (even at 0%)
//	4. % rollout     -> bucket < rolloutPercentage
func Evaluate(f Flag, userID string) Evaluation {
	bucket := BucketFor(f.Key, userID)
	result := func(variant, reason string) Evaluation {
		return Evaluation{
			FlagKey: f.Key,
			UserID:  userID,
			Variant: variant,
			On:      variant == VariantNew,
			Bucket:  bucket,
			Reason:  reason,
		}
	}

	// 1. Kill switch: a disabled flag sends EVERYONE to old, no exceptions.
	if !f.Enabled {
		return result(VariantOld, "flag disabled (kill switch)")
	}

	// 2. Blocklist wins over everything except the kill switch, so an explicit
	//    "never show this user" is always safe.
	if contains(f.Blocklist, userID) {
		return result(VariantOld, "excluded by targeting (blocklist)")
	}

	// 3. Allowlist: force the feature ON for specific users regardless of %.
	//    Handy for the internal team or beta testers.
	if contains(f.Allowlist, userID) {
		return result(VariantNew, "targeted on (allowlist)")
	}

	// 4. Percentage rollout. The user's fixed bucket must fall below the current
	//    percentage. Ramping % up only ever adds users (sticky).
	if bucket < f.RolloutPercentage {
		return result(VariantNew, "bucket < rollout% (rolled out to this user)")
	}
	return result(VariantOld, "bucket >= rollout% (not yet rolled out to this user)")
}

func contains(list []string, id string) bool {
	for _, x := range list {
		if x == id {
			return true
		}
	}
	return false
}

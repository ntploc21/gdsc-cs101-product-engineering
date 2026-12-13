package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"usercounter/internal/flags"
)

// GET /api/flags/{key}
func (s *Server) handleGetFlag(w http.ResponseWriter, r *http.Request) {
	f, err := s.flags.Get(r.PathValue("key"))
	if errors.Is(err, flags.ErrNotFound) {
		writeError(w, http.StatusNotFound, "flag not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// PUT /api/flags/{key}
// Body: {"enabled": true, "rolloutPercentage": 60,
//        "allowlist": ["steve"], "blocklist": ["bob"], "actor": "admin",
//        "allowDecrease": false}
// This is what the dashboard calls when you change the switch, slider, or
// targeting rules. Every change is recorded in the audit log.
//
// Lowering rolloutPercentage on a live flag is rejected with 409 unless
// allowDecrease is true -- reducing the % flips users back to the old experience,
// so it must be a deliberate act. Raising the %, the kill switch, and restores
// are never blocked.
func (s *Server) handleUpdateFlag(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled           bool     `json:"enabled"`
		RolloutPercentage int      `json:"rolloutPercentage"`
		Allowlist         []string `json:"allowlist"`
		Blocklist         []string `json:"blocklist"`
		Actor             string   `json:"actor"`
		AllowDecrease     bool     `json:"allowDecrease"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	actor := body.Actor
	if actor == "" {
		actor = "admin"
	}

	cfg := flags.FlagConfig{
		Enabled:           body.Enabled,
		RolloutPercentage: body.RolloutPercentage,
		Allowlist:         body.Allowlist,
		Blocklist:         body.Blocklist,
	}
	f, err := s.flags.Update(r.PathValue("key"), cfg, actor, body.AllowDecrease)
	if errors.Is(err, flags.ErrNotFound) {
		writeError(w, http.StatusNotFound, "flag not found")
		return
	}
	if errors.Is(err, flags.ErrDecreaseBlocked) {
		writeError(w, http.StatusConflict,
			`reducing the rollout % flips users back to the old experience; resend with "allowDecrease": true to confirm`)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// GET /api/flags/{key}/evaluate?userId=alice
// Returns which variant this user gets, and records it for analytics.
// The counter frontend calls this to decide the button color.
func (s *Server) handleEvaluateFlag(w http.ResponseWriter, r *http.Request) {
	userID := r.URL.Query().Get("userId")
	if userID == "" {
		writeError(w, http.StatusBadRequest, "missing userId query parameter")
		return
	}

	f, err := s.flags.Get(r.PathValue("key"))
	if errors.Is(err, flags.ErrNotFound) {
		writeError(w, http.StatusNotFound, "flag not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	eval := flags.Evaluate(f, userID)

	// Record the evaluation for the dashboard's analytics. This is best-effort:
	// a logging hiccup should never break the user's request. On the public
	// server it is an in-memory enqueue (written to SQLite in batches); the
	// synchronous insert is only the fallback when no batcher is attached.
	if s.evals != nil {
		s.evals.Log(eval)
	} else {
		_ = s.flags.LogEvaluation(eval)
	}
	writeJSON(w, http.StatusOK, eval)
}

// GET /api/flags/{key}/analytics
func (s *Server) handleFlagAnalytics(w http.ResponseWriter, r *http.Request) {
	f, err := s.flags.Get(r.PathValue("key"))
	if errors.Is(err, flags.ErrNotFound) {
		writeError(w, http.StatusNotFound, "flag not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	a, err := s.flags.Analytics(f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// GET /api/flags/{key}/history
// Returns the audit log for a flag, newest first.
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	history, err := s.flags.History(r.PathValue("key"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, history)
}

// POST /api/flags/{key}/restore
// Body: {"version": 3}. Re-applies a past configuration snapshot.
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Version int64  `json:"version"`
		Actor   string `json:"actor"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	actor := body.Actor
	if actor == "" {
		actor = "admin"
	}

	f, err := s.flags.Restore(r.PathValue("key"), body.Version, actor)
	if errors.Is(err, flags.ErrNotFound) {
		writeError(w, http.StatusNotFound, "flag or change not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, f)
}

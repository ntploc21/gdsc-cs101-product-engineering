// Package api wires HTTP routes to the counter and flags stores.
//
// The application is split into TWO independently-deployable servers so the
// public counter app and the admin experimentation control plane never share an
// attack surface:
//
//   - NewCounterServer — the PUBLIC, internet-facing app. It creates and
//     increments counters and can *read* a feature flag's decision for a user
//     (GET .../evaluate) so it knows which button color to show. It exposes NO
//     flag configuration and NO experiment data: there is simply no route to
//     change a flag here, so an ordinary user can't touch the rollout.
//   - NewFlagsServer — the ADMIN-ONLY feature-flag control plane. It owns every
//     flag config, analytics, and audit endpoint and serves the dashboard.
//     Deploy it on an internal network so only staff can reach it.
//
// Both talk to the SAME SQLite database, so a flag an admin changes on the flags
// server is immediately reflected by the counter server's evaluations.
package api

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"

	"usercounter/internal/counter"
	"usercounter/internal/flags"
)

// Server is one of the application's HTTP handlers (counter or flags).
type Server struct {
	counters *counter.Store
	flags    *flags.Store
	handler  http.Handler

	// evals batches flag-evaluation logging (public counter server only; nil on
	// the flags server, which never evaluates). See flags.EvalBatcher.
	evals *flags.EvalBatcher
}

// NewCounterServer builds the PUBLIC counter app and its API. webDir is the
// folder of static files served at "/" (the counter app); pass "" to disable
// static serving (useful in tests).
//
// It deliberately exposes only counter operations plus the read-only flag
// *evaluation* the app needs to pick a variant — never any flag configuration.
func NewCounterServer(db *sql.DB, webDir string) *Server {
	s := &Server{
		counters: counter.NewStore(db),
		flags:    flags.NewStore(db),
	}
	// Evaluations are logged in batches (one commit per ~200ms instead of one per
	// request). Call Close on shutdown so the last batch is flushed.
	s.evals = flags.NewEvalBatcher(s.flags, flags.BatcherOptions{})

	mux := http.NewServeMux()

	// --- Counter API: operations an end user performs on their own counter ---
	mux.HandleFunc("POST /api/counters", s.handleCreateCounter)
	mux.HandleFunc("GET /api/counters/{id}", s.handleGetCounter)
	mux.HandleFunc("POST /api/counters/{id}/increment", s.handleIncrementCounter)
	mux.HandleFunc("DELETE /api/counters/{id}", s.handleDeleteCounter)

	// --- Read-only feature-flag evaluation (like a flag SDK) ---
	// "Which variant does THIS user get?" The app reads the decision to choose a
	// button color; it can never change the flag's config from here.
	mux.HandleFunc("GET /api/flags/{key}/evaluate", s.handleEvaluateFlag)

	// Any other /api/ path is a clean 404 — never a static file (see apiNotFound).
	mux.HandleFunc("/api/", apiNotFound)

	// --- Static frontend: the counter app (web/counter) ---
	if webDir != "" {
		mux.Handle("/", http.FileServer(http.Dir(webDir)))
	}

	s.handler = withCORS(mux)
	return s
}

// NewFlagsServer builds the ADMIN-ONLY feature-flag control plane and its
// dashboard. webDir serves the dashboard's static files (web/dashboard); pass ""
// to disable static serving (tests).
//
// Every flag mutation, analytics, and audit endpoint lives here and nowhere
// else, so this server should sit on an internal network reachable only by
// staff. The counter app never talks to it.
func NewFlagsServer(db *sql.DB, webDir string) *Server {
	s := &Server{
		counters: counter.NewStore(db),
		flags:    flags.NewStore(db),
	}

	mux := http.NewServeMux()

	// --- Read-only list of the experiment's subjects ---
	// The dashboard's bucket grid annotates buckets with real user ids. This is a
	// read-only view; the PUBLIC counter server does not expose it.
	mux.HandleFunc("GET /api/counters", s.handleListCounters)

	// --- Feature flag config: read + write ---
	mux.HandleFunc("GET /api/flags/{key}", s.handleGetFlag)
	mux.HandleFunc("PUT /api/flags/{key}", s.handleUpdateFlag)
	mux.HandleFunc("GET /api/flags/{key}/analytics", s.handleFlagAnalytics)

	// --- Audit log / change history ---
	mux.HandleFunc("GET /api/flags/{key}/history", s.handleHistory)
	mux.HandleFunc("POST /api/flags/{key}/restore", s.handleRestore)

	// Any other /api/ path is a clean 404 — never a static file (see apiNotFound).
	mux.HandleFunc("/api/", apiNotFound)

	// --- Static frontend: the admin dashboard (web/dashboard) ---
	if webDir != "" {
		mux.Handle("/", http.FileServer(http.Dir(webDir)))
	}

	s.handler = withCORS(mux)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// Flush writes any buffered flag evaluations to the database now. Analytics are
// otherwise eventually consistent (rows land within ~200ms). A no-op on the
// flags server.
func (s *Server) Flush() {
	if s.evals != nil {
		s.evals.Flush()
	}
}

// Close flushes buffered evaluations and stops the background writer. Call it
// after the HTTP server has stopped accepting requests and before closing the
// database. Safe to call more than once; a no-op on the flags server.
func (s *Server) Close() {
	if s.evals != nil {
		s.evals.Close()
	}
}

// withCORS allows a frontend to be hosted separately from the API (e.g. a
// dedicated client server on another port), which mirrors the system design
// User -> Client server -> Backend API server.
func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- small JSON helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			log.Printf("write json: %v", err)
		}
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// apiNotFound answers any /api/ path that matches no registered endpoint. It's
// registered on both servers so an unknown — or deliberately withheld — API route
// returns a clean JSON 404 instead of falling through to the static file server
// (which would otherwise mask it, e.g. reply 200 with index.html). This keeps
// each server's API surface explicit and the security boundary honest.
func apiNotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "not found")
}

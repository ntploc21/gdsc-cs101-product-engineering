// Command counter-server runs the PUBLIC User Counter app: the counter JSON API
// over SQLite plus the counter frontend. It can read a feature flag's decision
// to choose a button color, but exposes NO flag configuration — that lives on
// the separate, admin-only flags-server (see cmd/flags-server).
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"usercounter/internal/api"
	appdb "usercounter/internal/db"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	dbPath := flag.String("db", "data/counters.db", "path to the SQLite database file")
	webDir := flag.String("web", "web/counter", "directory of static frontend files")
	flag.Parse()

	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o755); err != nil {
		log.Fatalf("create db dir: %v", err)
	}

	database, err := appdb.Open(*dbPath)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer database.Close()

	// Each server ensures the schema so it can be deployed independently.
	if err := appdb.Migrate(database); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	if err := appdb.Seed(database); err != nil {
		log.Fatalf("seed: %v", err)
	}

	srv := api.NewCounterServer(database, *webDir)
	log.Printf("Counter app (public) running:")
	log.Printf("  Counter app  ->  http://localhost%s/", *addr)
	log.Printf("  API base     ->  http://localhost%s/api", *addr)
	log.Printf("  Database     ->  %s", *dbPath)
	log.Printf("  Feature-flag dashboard is a SEPARATE, admin-only server — run `make run-flags`.")

	// Graceful shutdown: on SIGINT/SIGTERM (Ctrl-C, `systemctl restart`, a deploy)
	// stop accepting requests, let in-flight ones finish, then flush the buffered
	// flag-evaluation log to SQLite -- otherwise the last ~200ms of analytics
	// would be lost on every restart.
	httpSrv := &http.Server{Addr: *addr, Handler: srv}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			srv.Close()
			database.Close()
			log.Fatal(err)
		}
	case <-ctx.Done():
		log.Printf("shutting down...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}
	srv.Close() // flush buffered evaluations before the DB closes
}

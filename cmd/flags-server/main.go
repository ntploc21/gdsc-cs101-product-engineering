// Command flags-server runs the ADMIN-ONLY feature-flag / experimentation
// platform: the flag config / experiment / audit JSON API plus the dashboard.
// Keep it on an internal network — anyone who can reach it can change the
// rollout. End users only ever touch the separate counter-server.
package main

import (
	"database/sql"
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"usercounter/internal/api"
	appdb "usercounter/internal/db"
	"usercounter/internal/flags"
)

func main() {
	addr := flag.String("addr", ":8090", "HTTP listen address")
	dbPath := flag.String("db", "data/counters.db", "path to the SQLite database file")
	webDir := flag.String("web", "web/dashboard", "directory of static dashboard files")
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

	printSampleUsers(database)

	srv := api.NewFlagsServer(database, *webDir)
	log.Printf("Feature-flag dashboard (admin only) running:")
	log.Printf("  Dashboard    ->  http://localhost%s/", *addr)
	log.Printf("  API base     ->  http://localhost%s/api", *addr)
	log.Printf("  Database     ->  %s", *dbPath)
	log.Printf("  This is the INTERNAL control plane — keep it off the public internet.")
	if err := http.ListenAndServe(*addr, srv); err != nil {
		log.Fatal(err)
	}
}

// printSampleUsers logs each seeded user's fixed bucket and current variant.
// Handy when testing: you can see who is on "new" vs "old" and predict who
// will flip as the rollout percentage changes.
func printSampleUsers(database *sql.DB) {
	store := flags.NewStore(database)
	f, err := store.Get(appdb.DefaultFlagKey)
	if err != nil {
		return
	}
	log.Printf("Feature flag %q: enabled=%v rollout=%d%%", f.Key, f.Enabled, f.RolloutPercentage)
	log.Printf("  %-8s %-7s %s", "user", "bucket", "variant")
	for _, u := range appdb.DemoUsers {
		e := flags.Evaluate(f, u)
		log.Printf("  %-8s %-7d %s", u, e.Bucket, e.Variant)
	}
}

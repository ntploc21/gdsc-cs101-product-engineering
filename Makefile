# User Counter — common commands.
# Run `make help` to see everything.

.PHONY: help run run-counter run-flags test test-unit test-integration test-verbose loadtest buckets build reset tidy

# Seed 10 sample users on startup (false by default, so init boots with an
# empty counters table). Set to true for manual feature-flag testing, e.g.:
#   make run-counter SEED_DEMO_USERS=true
SEED_DEMO_USERS ?= false

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

run: run-counter ## Alias for run-counter (the public app)

run-counter: ## Start the PUBLIC counter app (http://localhost:8080). SEED_DEMO_USERS=true seeds sample users.
	SEED_DEMO_USERS=$(SEED_DEMO_USERS) go run ./cmd/counter-server

run-flags: ## Start the ADMIN feature-flag dashboard (http://localhost:8090). Run in a second terminal.
	SEED_DEMO_USERS=$(SEED_DEMO_USERS) go run ./cmd/flags-server

test: ## Run ALL tests (unit + integration)
	go test ./...

test-unit: ## Run only the UNIT tests (id validation + feature-flag logic)
	go test ./internal/counter/ ./internal/flags/ -v

test-integration: ## Run only the INTEGRATION tests (API + real SQLite)
	go test ./internal/api/ -v

test-verbose: ## Run all tests with verbose output
	go test ./... -v

loadtest: ## Run the k6 load test (server must be running; needs k6 installed)
	k6 run loadtest/counter_load.js

buckets: ## Print each sample user's feature-flag bucket
	go run ./cmd/buckets

build: ## Compile both server binaries to ./bin
	go build -o bin/counter-server ./cmd/counter-server
	go build -o bin/flags-server ./cmd/flags-server

reset: ## Delete the local database (fresh start)
	rm -f data/counters.db data/counters.db-wal data/counters.db-shm
	@echo "database reset."

reset-users: ## Clear all users/counters + evaluation events in place (keeps flag config)
	sqlite3 data/counters.db "PRAGMA busy_timeout=5000; DELETE FROM counters; DELETE FROM flag_evaluations;"
	@echo "all users cleared. Restart servers with SEED_DEMO_USERS=true to bring the sample users back."

tidy: ## Tidy go.mod / go.sum
	go mod tidy

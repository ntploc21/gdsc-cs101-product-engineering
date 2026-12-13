# User Counter — Testing & Feature Flags

A small web app used to exercise **automated testing** (unit, integration, load)
and **feature-flag rollouts**.

```
   User
    │
    ▼
┌──────────────┐    HTTP/JSON     ┌────────────────────┐           ┌──────────┐
│  Frontend    │ ───────────────► │  Backend API server │ ────────► │ Database │
└──────────────┘ ◄─────────────── └────────────────────┘ ◄──────── └──────────┘
```

The product is a **User Counter**: create a counter, increment it, read it,
delete it. On top of that sits a **feature flag** that changes one button's
color for a percentage of users.

---

## Quick start

**Prerequisites:** [Go](https://go.dev/dl/) 1.22+. (For the load test only:
[k6](https://k6.io) — `brew install k6`.)

The app runs as **two separate servers** that share one database — a public
counter app and an admin-only feature-flag dashboard. Start each in its own
terminal:

```bash
# Terminal 1 — PUBLIC counter app  (what real users see)
make run-counter    # ->  http://localhost:8080/

# Terminal 2 — ADMIN feature-flag dashboard  (internal)
make run-flags      # ->  http://localhost:8090/
```

(`make run` is an alias for `make run-counter`.) The feature flag is created on
first run (ON at 30%), so either server can start on its own. The counters table
starts **empty**; pass `SEED_DEMO_USERS=true` (e.g.
`make run-counter SEED_DEMO_USERS=true`) to pre-populate 10 sample users with
known feature-flag buckets, which is handy for manual flag testing.

> **Why two servers?** The **counter app** is what a real user sees: they sign in
> with a username, which becomes their counter id and their feature-flag
> bucketing key. The **dashboard** is the admin control plane. The public server
> exposes no flag-configuration endpoints and never serves the dashboard, so an
> ordinary user cannot reach the rollout config. The public server can only
> *read* a flag decision (`GET /api/flags/{key}/evaluate`). In production, keep
> the admin server on an internal network.

```bash
make test              # run every test
make test-unit         # unit tests
make test-integration  # integration tests
make loadtest          # k6 load test (a server must be running)
make buckets           # print each sample user's flag bucket
make reset             # wipe the local database for a fresh start
```

---

## Testing methods

| Method | What it checks | Run it |
|---|---|---|
| **Unit** | one piece of logic in isolation (id validation, flag evaluation) | `make test-unit` |
| **Integration** | the real API working together with a real database | `make test-integration` |
| **Load** | speed and reliability under many concurrent users | `make loadtest` |

Match the test type to the code: pure logic gets fast, exhaustive unit tests;
behaviour that spans the API and the database is verified with integration tests.

Details: **[docs/testing.md](docs/testing.md)**

---

## The feature flag

The flag `new-button-color` decides whether a user sees the new (**red**) or
old (**grey**) Increment button. Each user is assigned a fixed **bucket** from
0 to 99, and the feature is **ON** for a user when their bucket is below the
rollout percentage. This gives:

- **Percentage rollout:** at 30%, about 30% of users get the new button.
- **Sticky ramp-up:** raising 30% → 60% only adds users; nobody who had the
  feature loses it, and a user's experience doesn't change between reloads.
- **Kill switch:** disabling the flag sends everyone back to the old button
  immediately.

The dashboard adds:

- **Targeting rules:** an allowlist ("always on") and a blocklist ("always off")
  for specific users, applied before the percentage.
- **Change history and restore:** every config change is recorded and can be
  restored.
- **Live analytics:** the new/old split and a feed of recent evaluations.
- **Ramp-down guardrail:** lowering the percentage of a live flag requires explicit
  confirmation.

How it behaves and how to test it: **[docs/feature-flag-testing.md](docs/feature-flag-testing.md)**

---

## API reference

The two servers own disjoint route sets (the only flag route on the public
server is the read-only `evaluate`). Anything absent from a server returns 404.

**Public counter server — `:8080`**

| Method & path | Purpose |
|---|---|
| `POST /api/counters` | create a counter (`{"id":"alice"}` optional; invalid id → 400) |
| `GET /api/counters/{id}` | read one counter |
| `POST /api/counters/{id}/increment` | +1 |
| `DELETE /api/counters/{id}` | delete |
| `GET /api/flags/{key}/evaluate?userId=…` | read-only: which variant a user gets (logged) |

**Admin flags server — `:8090`**

| Method & path | Purpose |
|---|---|
| `GET /api/counters` | list all counters (read-only) |
| `GET /api/flags/{key}` | read flag config (incl. targeting lists) |
| `PUT /api/flags/{key}` | update `{enabled, rolloutPercentage, allowlist, blocklist, actor}` |
| `GET /api/flags/{key}/analytics` | aggregated new/old split + recent evaluations |
| `GET /api/flags/{key}/history` | audit log of config changes |
| `POST /api/flags/{key}/restore` | re-apply a past config (`{"version": id}`) |

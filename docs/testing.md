# Testing guide

How the User Counter is tested and how to run each kind of test.

| Test type | Question it answers | Command |
|---|---|---|
| Unit | Is this piece of logic correct? | `make test-unit` |
| Integration | Do the real parts work together? | `make test-integration` |
| Load | Does it stay fast and reliable under many users? | `make loadtest` |
| Feature flag (manual) | Does the rollout behave correctly end to end? | see [feature-flag-testing.md](feature-flag-testing.md) |

`make test` runs every automated test. Run the suite with the race detector
(`go test -race ./...`) before merging changes that touch concurrency.

## Unit tests

A unit test exercises one piece of logic in isolation: no database, no network,
no clock. They run in milliseconds, so they can be exhaustive.

**Counter id validation.** An id is allowed if it is 1–64 characters of letters,
digits, `_` or `-`. The tests are table-driven and cover the edges as well as the
happy path:

| id | allowed | reason |
|---|---|---|
| `alice`, `user42`, `team_a-01` | yes | valid characters |
| 64-character string | yes | at the maximum length |
| empty string | no | nothing to store |
| `alice smith`, `a/b`, an emoji | no | illegal characters |
| 65-character string | no | over the maximum length |

Rejections must be reported as an invalid-id error (so the API can answer 400),
and every id the system generates itself must pass validation.

**Feature-flag evaluation.** The decision of which variant a user gets is
deterministic, so it is covered thoroughly:

- the same user and config always give the same variant
- the kill switch sends everyone to the old variant
- 0% and 100% rollouts at the extremes
- raising the percentage only adds users, never removes any
- targeting order: blocklist, then allowlist, then percentage
- user buckets stay in range and the share of users enabled is close to the target percentage

## Integration tests

These run the real API against a real database (a fresh one per test), over
HTTP. They catch wiring problems that unit tests cannot: a wrong route, a wrong
column, a wrong status code.

They cover:

- the counter lifecycle: create (201) → increment ×3 → read → delete (204) → read (404)
- error paths: invalid id on create (400), incrementing a missing counter (404)
- concurrency: many simultaneous increments of one counter return distinct, consecutive values
- the feature-flag API: evaluation and kill switch, targeting, change history and restore, the ramp-down guardrail, analytics counts
- server boundaries: the public server exposes no flag-config endpoints and does not serve the dashboard; the admin server does
- persistence: evaluation events are written reliably, including on shutdown

Unit tests prove the logic; integration tests prove the wiring. For example, the
id rule is unit-tested, while "the endpoint turns a bad id into a 400" is
integration-tested.

## Load tests

Load tests measure latency and error rate under concurrent users, using
[k6](https://k6.io). See [loadtest/README.md](../loadtest/README.md) for setup,
the two scripts, and how to read the output.

Key terms:

- **VU (virtual user):** one simulated concurrent user.
- **Throughput:** requests per second.
- **p95 latency:** 95% of requests were faster than this value; a better health signal than the mean, which hides slow outliers.
- **Threshold:** a pass/fail rule. If one fails, k6 exits non-zero, so a load test can gate a deploy in CI.

## CI

On each pull request, CI runs `go vet`, the unit tests and the integration tests,
then builds both servers and smoke-tests the public counter server and the admin
flags server separately.

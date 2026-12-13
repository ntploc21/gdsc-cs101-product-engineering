# Feature flag testing

How the `new-button-color` flag behaves, what the automated tests cover, and a
manual test plan to check it end to end in the running apps.

## Behaviour

The flag decides whether a user sees the new (**red**) or the old (**grey**)
Increment button. The counter behaves identically either way.

For each user, the flag is evaluated with these rules, in order:

1. **Kill switch:** if the flag is disabled, everyone gets the old variant.
2. **Blocklist:** a listed user always gets the old variant, even at 100%.
3. **Allowlist:** a listed user always gets the new variant, even at 0%.
4. **Percentage rollout:** the user gets the new variant when their fixed **bucket** (0–99) is below the rollout percentage.

A user's bucket never changes, so:

| Action | Effect |
|---|---|
| Rollout 30% | about 30% of users are on |
| Ramp 30% → 60% | more users turn on; users already on stay on |
| Kill switch | everyone is off immediately |
| Lower the percentage | the highest buckets flip back to old (see the guardrail below) |

Other behaviour:

- **Ramp-down guardrail:** lowering the percentage of a live flag is rejected with HTTP 409 unless explicitly acknowledged (the *Allow reducing %* checkbox in the dashboard). To abort a rollout, use the kill switch instead.
- **Change history:** every config change is recorded (who, when, what changed) and any earlier state can be restored; a restore is itself recorded.
- **Exposure logging:** each call to `GET /api/flags/{key}/evaluate` is recorded and shown in the dashboard's analytics.
- **Server split:** the public counter server (`:8080`) can only read a flag decision; all config, analytics and history endpoints are on the admin server (`:8090`).
- **Dashboard preview:** the dashboard's bucket grid is computed in the browser and must agree with what the server returns.

## Automated coverage

Run everything with `make test`.

| Behaviour | Level |
|---|---|
| Deterministic result per user and config | unit |
| Kill switch sends everyone to old | unit, integration |
| 0% and 100% rollouts | unit |
| Raising the percentage only adds users | unit |
| Allowlist/blocklist precedence over the percentage | unit, integration |
| Share of enabled users close to the percentage | unit |
| Evaluate endpoint | integration |
| History and restore | integration |
| Ramp-down guardrail | integration |
| Analytics counts | integration |
| Public server exposes no config endpoints | integration |

## Manual test plan

### Setup

```bash
make reset                              # fresh database; the flag is seeded ON at 30%
make run-counter SEED_DEMO_USERS=true   # terminal 1: http://localhost:8080
make run-flags                          # terminal 2: http://localhost:8090
make buckets                            # print the fixed bucket of each sample user
```

Open the counter app (`:8080`) in one tab and the dashboard (`:8090`) in another.
The counter app asks for a username, which becomes the counter id and the
flag-evaluation key. It remembers the name across reloads; **Use a different name**
switches user.

Sample users and their fixed buckets (a user is on when `bucket < rollout%`):

| user | bucket | on at 30% | on at 60% |
|---|---|---|---|
| steve | 7 | yes | yes |
| amy | 13 | yes | yes |
| quinn | 25 | yes | yes |
| chris | 35 | no | yes |
| wendy | 45 | no | yes |
| ivan | 56 | no | yes |
| sam | 63 | no | no |
| bob | 75 | no | no |
| uma | 85 | no | no |
| carol | 97 | no | no |

### FF-1: rollout at 30%

1. In the counter app, sign in as `steve`.
2. In the dashboard, check the bucket grid: the first 30 cells are red.

Expected: `steve` sees a red button and the banner "You're in the NEW experience". Sign in as `chris` instead and the button is grey (classic experience). Incrementing works the same for both.

### FF-2: ramping up is sticky

1. Start at 30% with `chris` signed in (grey).
2. In the dashboard, click the **60%** preset. The grid shows 60 red cells, and `chris`, `wendy` and `ivan` switch to `new` in the users table.
3. In the counter app, click **Reload** as `chris`.
4. Sign in as `steve`, then as `sam`.

Expected: `chris` is now red. `steve` is still red (nobody who was on is removed). `sam` (bucket 63) is still grey.

### FF-3: kill switch

1. In the dashboard, click **Kill switch** (or turn off **Feature enabled**).
2. In the counter app, reload as `steve`.

Expected: the whole grid goes grey and `steve`'s button is grey. Turning the flag back on restores the previous percentage behaviour.

### FF-4: targeting overrides the percentage

Reset the flag to 30% first.

1. Add `carol` to **Always ON (allowlist)**.
2. Add `steve` to **Always OFF (blocklist)**.
3. In the counter app, reload as `carol`, then as `steve`.

Expected: `carol` (bucket 97) is red despite being outside the rollout. `steve` (bucket 7) is grey despite being inside it. In the grid, `carol`'s cell is red with a ring and `steve`'s is grey with a dashed outline. Remove both entries to return to percentage-only behaviour.

### FF-5: ramp-down guardrail

1. At 60%, drag the slider or click the **30%** preset without ticking **Allow reducing %**.
2. Tick **Allow reducing %** and repeat.

Expected: the first attempt is rejected (HTTP 409) and the percentage stays at 60%. The second attempt succeeds, the users above the new percentage go back to the old variant, and the checkbox clears itself afterwards.

### FF-6: change history and restore

1. After running FF-2 to FF-4, open **Change history**.
2. Click **Restore** on an earlier entry.

Expected: each change appears with who, when and a summary such as `rollout 30%→60%` or `allowlist []→[carol]`. Restoring returns the dashboard to that configuration, and the restore appears as a new history entry.

### FF-7: live analytics

1. Sign in as several different users in the counter app.
2. Watch **Live analytics** in the dashboard (it refreshes about every 2 seconds).

Expected: **users seen**, the **on new / on old** split and **Recent evaluations** update. The split matches each user's variant. Changing the config does not reset the history; `make reset` does.

### FF-8: public server boundary

```bash
curl -i http://localhost:8080/api/flags/new-button-color        # expect 404
curl -i http://localhost:8080/dashboard/                        # expect 404
curl -s "http://localhost:8080/api/flags/new-button-color/evaluate?userId=steve"   # expect 200 + variant
curl -i http://localhost:8090/api/flags/new-button-color        # expect 200 (admin server)
```

Expected: the public server answers only the read-only `evaluate` route.

## Troubleshooting

- **Button color does not change:** hard-refresh the tab (Cmd-Shift-R); the frontend caches JS.
- **Stuck as the wrong user:** click **Use a different name**.
- **Unexpected variant:** run `make buckets` and check `bucket < rollout%`, then check the allowlist and blocklist.
- **Numbers look off:** `make reset` and restart both servers for a fresh database.

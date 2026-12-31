# Hand-off: Canary and A/B testing lab

Brief 14, built in auto mode. Every ticket T0–T9 is done, reviewed, and pushed. `make test` and `make test-int` are green, and the click flow passes on the real stack at 1280 px and 390 px.

## Run it

    make up      # builds and starts postgres, stable, candidate, router (all healthy)
    open http://localhost:8014     # dashboard and control API
    open http://localhost:9140     # the shop page, as a real user sees it (cookie uid)
    make down    # stops everything and wipes the Postgres volume

`make test` runs the fast tests, on in-memory fakes. `make test-int` runs the Postgres tests through testcontainers. `make logs` follows the router.

## What works

Each step below was driven in headless Chromium against `make up`, not the mock. Each passed at 1280×800 and at 390×844, with no console errors, no horizontal scroll, and no text under 14 px.

| Step (brief walkthrough) | Result on the real stack |
|---|---|
| Load 3,000 rps → Start canary | The traffic bar shows 1 % and the dots stream. The ladder lights 1 → 5 → 25 → 50 → 100 % with 3 held windows on each step below 100 %, then `Promoted to 100%: canary complete` (about 2 min). The p95 of both versions is about 30 ms in every window. |
| Start canary again → at 25 % turn on "5% candidate errors" | Rolls back after one window: `Rolled back: error rate 4.9% vs 0.0%`. The 25 % step stays lit red, and the weight goes to 0 %. |
| Abort, blue-green flip, all to stable | The status reads `aborted`. The weight goes to 100 % and back to 0 %. |
| A/B, pA 10 %, pB 12 %, 600 rps | The verdict stays `Not enough data` while counts grow, then settles at 3,841 per variant with the progress bar full. Across 4 runs: `B wins` twice (CI 1.05 to 3.78 pt, clears zero) and `No difference` twice (CI crosses zero). That fits 80 % power: B misses about 1 run in 5. |
| Inspector `u00042` → Visit 10 times | Shows hash, bucket and variant. All 10 chips match under split by user, and they mix under split by request. |
| Split by request, full runs at 3,000 rps | A's measured rate rises to about 10.7 % and the lift shrinks from about 1.8 to 1.4 pt (2 runs each way). A user exposed as A who later sees B converts, and the conversion is credited to A. |
| Run A/A ×20 at 5,000 rps | Tally `Peeking: 9 of 20 false winners · Fixed N: 1 of 20`, and `6 of 20 · 1 of 20` on the second run. Well above 1 in 20 with peeking, about 1 in 20 without it. |
| Bad input (rps 6000, A/B weight 0) | The 400 message shows under the input that caused it. |

Postgres check: `exposures` has exactly one row per user per experiment, enforced by the primary key. A conversion without an exposure is refused by the foreign key; integration test 24 asserts SQLSTATE 23505 and 23503.

## Decisions made without asking

Each line links to its full entry in [PLAN.md](PLAN.md#decisions-made-without-asking).

1. Name `canary-ab-testing-lab`.
2. Go, the brief's language.
3. Claude wrote all the code.
4. Started fresh, because brief 07 was never built. Only layout ideas came from `blue-green-deployment`.
5. The router never touches Docker. The fault switch is an HTTP admin endpoint on the candidate.
6. Two listeners: dashboard and API on 8014, routed traffic on 9140.
7. Postgres 18, not the brief's 16.
8. 20,000 simulated users, not the brief's 5,000. With 5,000, the 3,841 per variant can never be reached.
9. User ids are `u%05d`.
10. The router records exposures and conversions. The apps stay stateless.
11. A conversion counts once per user and only after an exposure; the schema enforces both.
12. Simulated users convert by a deterministic sha256 draw, so the true rates are exactly pA and pB.
13. 20 ± 10 ms base latency in the apps, so the p95 rule never fires on noise.
14. Default load is 3,000 rps; the 1 % step needs 2,000 rps to reach 200 candidate requests per window.
15. Forced requests record nothing.
16. Peeking looks every 100 exposures.
17. A fixed-horizon test ends at requiredN. One A/A run yields both the peeking outcome and the fixed-N outcome.
18. An `A wins` verdict exists alongside the brief's three.
19. Extra endpoints: `/api/ab/split`, `/api/ab/peeking`, `/api/ab/aa`, `/api/bucket`, `/api/health`, plus SSE `metrics` and `log` events.
20. requiredN uses pA as the baseline, with a 2 pt MDE.
21. SSE `routed`, `exposure` and `conversion` events are capped at 25 per second each.
22. `make test` uses fakes only; the Postgres tests run under `make test-int`.
23. The click flow is a scratch Playwright script and is not committed.

Changes made during review, all recorded in [TICKETS.md](TICKETS.md#review):
- pA is capped at 0.98, because `RequiredN` overflows above that; pB may be anything from 0 to 1.
- Aborting a canary that is not running only sets the weight to 0.
- A top-level `storeErrors` counter was added to the metrics.

## Review findings rejected

- **A clock seam for router latency.** The tests do not need to control it, and the real `time.Now` is the thing being measured.
- **`NewHubWith(opts)` instead of documented test fields on the events hub.** It gains nothing for a single test.
- **Trimming the indirect dependencies in go.mod.** testcontainers is test-only; `go list -deps ./cmd/router` shows it is not linked into either binary.
- **Trimming the element-id comment at the top of `viz/app.js`.** That list is the contract the click-flow script drives, so it was kept and updated.
- **Partly rejected: uid generation still uses `crypto/rand.Read`.** It does not use `rand.Text()`, to keep PLAN's `v-` + 12 hex format; Go 1.24+ never returns an error there.
- **Partly rejected: the faults read-modify-write uses a handler-only mutex.** It does not take the main lock, because `Tick` needs that lock every window.

## Known limits (worth a line in HOW-IT-WORKS.md)

- **Conversion lag at the horizon.** An experiment freezes the moment both variants reach 3,841. Users exposed in the last few milliseconds may buy after that, so they count in `n` but not in `x`. Measured rates run about 1–3 % low (relative), and the lift barely moves. Real systems wait out a conversion window before reading the result.
- **Mild contamination under split by request.** With 20,000 users and about 9,600 visits per run, only about 20 % of visits come from returning users, so the lift shrinks modestly. Fewer users means more returning visits and a stronger effect (`users` in the header).
- **The load generator drops visits above its 1,000 in-flight cap.** You see this as the `dropped` counter rising at 5,000 rps; none were dropped at 3,000.

## Frontend to-do (ranked)

Nothing is open. All 11 items found while driving the click flow are fixed in `viz/`:

1. **Verdict flash.** The flash is now an outer ring, not an inset fill. The badge colours change at once, because a cross-fade also hid the text midway. Log rows keep a soft background flash, since their scroll box would clip a ring.
2. **Dots over the traffic-bar label.** The labels sit in a strip at the top of the bar and the dots run in a lane below it.
3. **Mobile header.** Under 600 px the load controls are a grid of two columns and three rows: inputs, buttons, counters. Buttons and counters do not fit on one row at 390 px without shrinking the 28 px counters.
4. **Toggles.** Each toggle is a white button with a switch in it, so it no longer looks like a primary button.
5. **Event log rows.** Every row has the same style and an `[HH:MM:SS]` stamp. Rollback rows differ only by their red text. The stamp is the browser's local time on arrival: `promoted` and `rolled_back` events carry no time, and the server's `log` stamps are in UTC. The page strips those so that all rows use one clock.
6. **Chart pulse.** The plot area has 20 px of right padding, enough for the pulse at its largest.
7. **Threshold gaps.** Where the stable version had no traffic, the threshold is drawn faint at the nearest known value. It is a visual guide, not a value measured in that window.
8. **Ladder at 390 px.** One row of five. The current step stays at 28 px and the others are 16 px.
9. **Inspector before the first inspect.** It shows "Inspect a user to see their bucket" instead of dashes.
10. **A/B speed hint.** A line under `#ab-start` suggests 500 to 1,000 rps. The page does not preset the rps, because the load is shared by all tabs.
11. **Legend.** It says "threshold" and stays on one line at 390 px.

## Not done here

- Phase 3 (the walkthrough and the predictions column in PLAN.md) waits for Darshan. The learning doc is written: [docs/HOW-IT-WORKS.md](docs/HOW-IT-WORKS.md).
- The Lane B worktree at `.claude/worktrees/agent-a5d0aeaa9289525f3` (branch `worktree-agent-a5d0aeaa9289525f3`, merged at 5ba165e) is left in place and gitignored. Remove it with `git worktree remove` when you no longer need it.

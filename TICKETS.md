# Tickets: Canary and A/B testing lab

Vertical slices from [PLAN.md](PLAN.md). A ticket starts only when every ticket in "Blocked by" is done.

How to work a ticket:
1. Set its status to `in progress`.
2. Write the failing tests first, then the code, until the ticket's tests and all earlier tests pass (`make test`).
3. Commit with the ticket id in the message, e.g. `T2: z-test, CI and sample size`.
4. Set its status to `done`, fill in the commit hash, and add one line to "Notes" for anything the next ticket must know.

Run mode: two lanes. Lane A is the backend chain T1 to T8, in order. Lane B is T9, built in a worktree against the API contract in PLAN.md with a mock server, once T0 is done. After each ticket: spec review and standards review on its diff, findings applied. Then merge Lane B, drive the click flow on the real stack, and push once at the end.

| # | Ticket | Blocked by | Lane | Status | Commit |
|---|---|---|---|---|---|
| T0 | Scaffold | none | – | done | a801d61 |
| T1 | Bucketing (pure) | T0 | A | done | 2343347 |
| T2 | Statistics (pure) | T0 | A | done | 081b55f |
| T3 | App service | T0 | A | done | beaf066 |
| T4 | Window recorder and canary rule | T0 | A | done | 9069352 |
| T5 | A/B tracker and A/A tally | T2 | A | done | 0aa4730 |
| T6 | Router on fakes | T1, T4, T5 | A | done | e61f80a |
| T7 | Postgres store and integration test | T6 | A | done | 202458a |
| T8 | Load generator, API, SSE, wiring | T3, T7 | A | done | c48cad7 |
| T9 | Visualiser | T0 | B | done | 193d4d9 |

## What each ticket delivers

**T0 Scaffold.** From `~/Developer/system-design`, run `bin/new-project.sh 14 canary-ab-testing-lab go "Canary and A/B testing lab"`. It keeps this PLAN.md and TICKETS.md and creates the private GitHub repo. Then:
- `server/go.mod` (module `canarylab`, Go 1.26). `server/Dockerfile`: one `golang:1.26-alpine` build stage, two `FROM scratch` targets `app` and `router`, each with a `HEALTHCHECK` on its `healthcheck` subcommand.
- Stub `cmd/app` (`/health`, `/` with the variant's page, `healthcheck`) and stub `cmd/router` (traffic `:8080` proxies everything to `STABLE_URL`; control `:9000` serves `/viz` static, `GET /api/health`, `GET /api/metrics` with a fixed body in the contract's shape; `healthcheck` subcommand).
- `compose.yaml`: `postgres` (18-alpine, `127.0.0.1:5514:5432`), `stable` and `candidate` (same image, `VARIANT=A` / `B`, no host ports), `router` (`127.0.0.1:8014:9000`, `127.0.0.1:9140:8080`, `./viz:/viz:ro`, depends on all three healthy).
- Makefile: `up` adds `--build`; `test-int` (`cd server && go test -tags integration -count=1 ./...`); `dev` (`docker compose up --build`, attached); `logs` (`docker compose logs -f router`).
- `.env.example` with PLAN.md's config, `API_PORT=8014`, `TRAFFIC_PORT=9140`; CLAUDE.md ports line: dashboard/API 8014, traffic 9140, Postgres 5514, mock 5114.
- `viz/index.html` placeholder.

Done when `make up` reports all four services healthy, `curl localhost:8014/api/health` is 200, `curl -i localhost:9140/` returns the A page, and `make down` removes everything.

**T1 Bucketing (pure).** `internal/bucket`. Tests 1–3.

**T2 Statistics (pure).** `internal/stats`: `ZTest`, `RequiredN`, `Verdict`. Tests 4–7.

**T3 App service.** `internal/appserver` + real `cmd/app`: variant pages, `/buy`, base latency with jitter (latency source injectable so tests run fast), `/admin/faults`, `/health`. Tests: A and B pages differ in button text and colour; `/buy` returns the variant; with errorRate 1.0 `/` is 500 and `/health` is still 200; extraLatencyMs is added; base latency 0 in tests.

**T4 Window recorder and canary rule.** `internal/window` and `internal/canary` (`Evaluate`, `Start`, `Abort`). Tests 8–13.

**T5 A/B tracker and A/A tally.** `internal/abtest`: `Start`, `AddExposure`, `AddConversion`, looks, peek and fixed verdicts, `SetPeeking`, verdict-change callback, A/A tally bookkeeping (the runner loop that starts runs lives in T8). Tests 14–16.

**T6 Router on fakes.** `internal/store` (interface) + `store/memstore` + `internal/router` (routing table, the per-request rules, cookie, override, `X-Variant`, window recording, exposure and conversion recording, sampled `routed` callback). Shared store contract tests in `store/storetest` run against `memstore`. Tests 17–22, 23 on `memstore`.

**T7 Postgres store and integration test.** `store/pgstore` (pgx v5 pool, schema at startup, the two statements in PLAN.md). Integration tests behind the `integration` build tag with testcontainers-go (`postgres:18-alpine`): test 23 on `pgstore` and test 24. Done when `make test-int` passes and `make test` still runs without Docker.

**T8 Load generator, API, SSE, wiring.** `internal/loadgen`, `internal/events`, `internal/api`, real `cmd/router` (env config with startup validation, pgstore, window loop, A/A runner, metrics publisher, both listeners). README: what it shows, run, the two ports. Tests 25–29. Done when, on `make up`, `POST /api/load {"rps":3000}` then `POST /api/canary/start` shows `canary.stepIndex` reaching 1 within ~35 s in `GET /api/metrics`, and `POST /api/ab/start` makes `exposures` rows appear in Postgres.

**T9 Visualiser.** `viz/index.html`, `app.js`, `style.css`, plain JS, no build step. Everything in PLAN.md's Visualiser section. Built against `tests/mock/server.mjs` (Node, no dependencies, port 5114). Done when the brief's walkthrough 1–5 works on the mock at desktop width and 390 px.

## Notes

- T1: bucket.Hash(exp, uid) uint32, bucket.Bucket(exp, uid) int, bucket.Assign(exp, uid, weight) (variant, hash, bucket); B when bucket < weight.
- T2: stats.ZTest(nA,xA,nB,xB) Result (fields NA,XA,NB,XB,RateA,RateB,Lift=RateB-RateA,Z,P,CILow,CIHigh), stats.RequiredN(baseline,mde,alpha,power) int, stats.Verdict(r, requiredN) string; consts stats.NotEnoughData/BWins/AWins/NoDifference.
- T3: appserver.New(appserver.Config{Variant,BaseLatency,Jitter,Sleep,Rand}) http.Handler; Sleep/Rand nil default to time.Sleep/rand.Float64. POST /admin/faults {errorRate,extraLatencyMs}: omitted fields keep value, invalid is 400 (plain text); X-Variant set on every response incl. /health. cmd/app reads VARIANT (A|B, required), BASE_LATENCY_MS (default 20), jitter fixed +/-10 ms.
- T4: window.New() *Recorder; Record(variant "A"|"B", latency, isErr); Close(at) Window{At,Stable,Candidate window.Stats{Requests,Errors,ErrorRate,P95Ms}} with JSON tags matching the contract (no decision field: T8 wraps it). canary.DefaultConfig(), canary.Start(cfg) (State, Decision), canary.Abort(st), canary.Evaluate(cfg, st, w); consts Idle/Running/Complete/RolledBack/Aborted and None/Wait/Hold/Promote/Rollback; Decision.Weight is the resulting candidate weight (0 after rollback/abort, 100 when complete); State has JSON tags status/stepIndex/held. Error-margin compare has a 1e-9 epsilon so exactly +1 pp holds.
- T5: abtest.New(onVerdict func(experimentID, verdict string)) *Tracker; Start(Config{ID,Weight,PA,PB,Split}), Stop() (running->idle, counts kept), AddExposure(v), AddConversion(v), SetPeeking(bool), Snapshot() abtest.Snapshot (JSON = ab block incl. nested aa; z/p/CI computed live from current counts; extra Looks field is json:"-"). Status consts abtest.Idle/Running/Done. A/A: StartAA(runs) resets tally and sets running; T8 loop per run calls Start (tally survives), waits for Snapshot().Status==Done, then FinishRun() (counts peek/fixed false winner once, clears aa.running after the last run); StopAA() on /api/ab/start or abort. Callback runs outside the lock; displayed verdict starts at "Not enough data" on Start without an event. Ambiguity: PeekVerdict can latch before requiredN and keeps once set; status done freezes counters but T6 must also stop recording when Status==Done.
- T6: store.Store{RecordExposure, RecordConversion} (variant only meaningful when inserted); memstore.New(); storetest.Run(t, func(*testing.T) store.Store) for adapters. router.New(router.Config{Stable, Candidate *url.URL, Store, Window *window.Recorder, Tracker *abtest.Tracker, Rand func() float64, OnRouted func(variant, status, latency)}); Router is an http.Handler with Table()/SetTable(router.Table{Mode,Weight,ExperimentID,Split}) (JSON tags match routing block). Router records only non-forced requests; A/B exposure/conversion only while Tracker.Status()==Running (added abtest.Tracker.Status()). Cookie uid made with crypto/rand, so Config.Rand is called once per canary or split=request decision only. Unreachable backend gives 502 + X-Variant and counts as a window error.
- T7: pgstore.New(ctx, databaseURL) (*Store, error) creates schema if missing; Close(); Pool() for raw SQL. Integration tests (build tag integration) start one postgres:18-alpine container and a fresh database per test; make test-int takes about 4 s. go.mod now has pgx v5 and testcontainers-go (test only).
- T8: loadgen.New(Config{BaseURL,Client,Params,Tick,MaxInflight}) Gen: Set/Stats/Run, loadgen.Draw(exp, uid). events.NewHub(): Subscribe/Publish/PublishSampled/ServeSSE. api.New(api.Config{Router,Window,Tracker,Load,Hub,Canary,WindowSeconds,SetFaults,TrafficURL,Client,Now,AAPoll}): Handler() serves /api/*, Tick(at) is the window step (only Promote/Rollback touch the routing weight), Run(ctx) = window + 1 s metrics tickers, Metrics(). /api/mode, /api/ab/start, /api/ab/aa abort a running canary or reset any other canary state to idle; /api/mode and /api/ab/start also stop the runner. pA must be in (0, 0.98], pB in (0, 1); required body fields: mode and weight, split, on. Router got OnExposure/OnConversion callbacks and its own http.Transport (default keeps 2 idle conns per host: at 3000 rps the router saturated at 350% CPU with multi-second latency; with 512 idle conns it uses about 65% CPU). abtest got Config() and Status(). Real stack at 3000 rps (6 cores, WSL): p95 about 30 ms for both versions per 10 s window (stable 29.7k requests, candidate 295 at 1%), router ~66% CPU, stable app ~26%, no drops; stepIndex 1 after ~30 s; A/B with 3000 rps reaches 3841 per variant in under 8 s (3865 A, 4035 B, 916 conversions in Postgres). /api/bucket visits use the traffic listener so they record real exposures.
- Review (T1-T5): canary.Start returns Action `started` (not promote); canary.Abort changes only a running canary, so /api/canary/abort on an idle, complete or rolled-back canary sets weight 0 but leaves the status. abtest.Start and canary Config.Validate return errors; abtest callback runs under the tracker lock. stats.Alpha is exported; RequiredN returns 0 for an invalid domain.

- T9: built in a worktree against `tests/mock/server.mjs` (port 5114, no dependencies; windows close every 2 s), merged at 5ba165e. Element ids for scripts are listed at the top of `viz/app.js`. Charts size their SVG viewBox to the element's pixels (ResizeObserver), so chart text renders at its CSS size; one chart column below 760 px. A/B inputs fill once from the first metrics frame and never from an `aa-` run.

## Review

Each ticket's diff had a spec review and a standards review (reviews ran per batch: T1-T5, T6-T8, T9, each finding tied to its ticket's commit).

Applied after the T1-T5 review (c6f0267, 11c7aa7, 44e4a5b, d7aea79, 53f44c6): `RequiredN` returns 0 outside its domain (pA 0.99 used to give a negative requiredN and end the test at its first look) and the API rejects pA > 0.98; `setFaults` no longer loses concurrent updates; canary config is validated and a bad step index cannot panic; a completed canary no longer flips the weight back to 100 (T8 applies the weight only on promote or rollback); abtest `Start` validates, publishes the reset verdict, and verdict events keep their order; `stats.Alpha` is the single 0.05.

Applied after the T9 review (9b2f584): the rps input no longer syncs to 0, so Start load after a stop sends the real rate; chart text is at least 14 px rendered at every width; candidate orange darkened to #b45309 (white text 5:1); threshold drawn per window; lines break where a version had no requests; one accent for "just happened", ink for lasting state; dashed candidate line; SVG built with createElementNS; accessible field errors, toggles and progress bar; inspector and log visible on every tab; the mock mirrors the backend (abort, A/A needs load, returning visitors).
- Found while driving the click flow on the real stack: Start test and Run A/A now render their POST response at once. Before, the A/A tally kept the previous run's numbers until the next metrics frame (one second), so a script, or a reader, could see a stale "20 of 20".
- Rejected: trimming the element-id comment at the top of `viz/app.js` (it is the contract the click-flow script drives; kept and updated).


Applied after the T6-T8 review (commits `Review: ...`):
- router: records only when the tracker's running experiment id equals the table's (`Tracker.RunningID`); api sets the table before starting the tracker; store writes detached from the client with a 2 s timeout; store errors counted (`storeErrors`, top level of `/api/metrics`, added to PLAN.md) and logged at most every 10 s; uid cookie must match `^[A-Za-z0-9_-]{1,64}$`; proxy dial timeout 3 s and response header timeout 10 s; `router.ModeBlueGreen/ModeCanary/ModeAB`.
- pgstore: `Pool()` removed, wrapped errors, container cleaned up when TestMain fails.
- loadgen: injected tick channel and `Intn`, visits outlive `Run` (`Gen.Wait()` for tests), `Params.Mode` became `Params.Convert`. events: marshal outside the lock, SSE subscribes before building the first frame (`ServeSSE` takes a func), `Hub.Subscribers()`.
- api: pB accepted in [0, 1] (abtest.Start too), pA stays (0, 0.98] (reason in PLAN.md), window `at` whole seconds UTC, abort logs only for a running canary, faults handled under one lock, A/A ids use unix ms and skip used ids, runner in `api/aa.go`, no null arrays. cmd/router: SIGTERM, shutdown errors logged, bad DATABASE_URL and non-http(s) service URLs fail at once, traffic server read and idle timeouts; healthchecks use a 2 s timeout and close the body.
- Rejected: a clock seam for router latency (tests do not need to control it, and real `time.Now` is what is measured); `NewHubWith(opts)` instead of documented test fields (no gain for one test); trimming go.mod indirect deps (they are test-only: `go list -deps ./cmd/router` shows testcontainers is not linked into the binaries).
- Partly rejected: uid generation still uses `crypto/rand.Read` with a panic on error (Go 1.24+ never returns an error from it), not `rand.Text()`, to keep the `v-` plus 12 hex format in PLAN.md. Faults: the read-modify-write holds a handler-only mutex across the candidate call, not `s.mu`, because `Tick` needs `s.mu` every window.

# Plan: Canary and A/B testing lab

Brief: `docs/BRIEF.md` (copied from `documentation/briefs/14-canary-ab-testing.md` by `new-project.sh`).

Language: **Go**, as the brief says. Reference repo: `github.com/DarshanGupta17/blue-green-deployment` (Python/FastAPI + nginx, Darshan's own). Brief 07 was not built, so this lab starts fresh with the brief's nginx-free Go router. Claude writes all code; Darshan does the walkthrough at the end, then we write the learning doc together.

## Core rule in my own words

(Darshan writes this after the walkthrough: why canary splits by request but A/B splits by user, how `hash(experimentId:uid) mod 100` gives sticky variants with no stored assignment, when the canary promotes or rolls back, and why peeking inflates false winners.)

## Environment (overrides the brief)

| Thing | Brief says | This repo |
|---|---|---|
| Go | not pinned | 1.26 (`golang:1.26-alpine` build stage, `FROM scratch` runtime) |
| Docker | Docker Desktop | native Docker Engine in WSL. Compose runs `stable` and `candidate` as two fixed services; the router never calls the Docker API. |
| Postgres | 16 | 18 (`postgres:18-alpine`), host port 5514 |
| Ports | not given | dashboard + control API on host **8014**; routed app traffic (the "public" side of the router) on host **9140** (extra-services block); 5114 is used only by the Lane B mock server |
| Shell | PowerShell | WSL, `make up / down / test / test-int / dev / logs / scan` |

**One command runs everything.** `make up` (`docker compose up -d --build --wait`) starts `postgres`, `stable`, `candidate` and `router`, all healthy. Open `http://localhost:8014`. `http://localhost:9140` is the shop page as a real user sees it (cookie `uid` set on first visit).

## Design

### Processes

- **`cmd/app`** (two containers from one image, `stable` with `VARIANT=A`, `candidate` with `VARIANT=B`), port 8080 inside the network.
  - `GET /`: HTML shop page "Desk lamp" with a Buy button. A: blue button "Buy now". B: orange button "Get yours today".
  - `POST /buy`: `{"ok":true,"variant":"B"}`.
  - Every `/` and `/buy` sleeps `BASE_LATENCY_MS` (default 20) ± 10 ms uniform jitter, so p95 is stable (~29 ms) and a healthy candidate never trips the 1.5× rule on noise.
  - Fault switch: `POST /admin/faults {"errorRate":0.05,"extraLatencyMs":100}` stores both atomically; `GET /admin/faults` returns them. With faults set, `/` and `/buy` add the extra latency and return 500 with probability `errorRate`. Only the router calls it (not published to the host).
  - `GET /health` (no latency, no faults). `app healthcheck` subcommand for the scratch image's `HEALTHCHECK`.
- **`cmd/router`**: two listeners in one process.
  - **Traffic plane** `:8080` (host 9140): every path is proxied to `stable` or `candidate` with `httputil.ReverseProxy`, by the routing rules below. Response header `X-Variant: A|B`.
  - **Control plane** `:9000` (host 8014): `viz/` static files (bind-mounted read-only at `/viz`), `/api/*`, SSE.
  - Background: canary window loop (every `WINDOW_SECONDS`), load generator, A/A runner.

Variant naming: **A = stable, B = candidate** in every mode. The UI labels them "stable / candidate" on the canary and blue-green tabs and "A / B" on the A/B tab.

### Routing table

`{mode: "bluegreen"|"canary"|"ab", weight: 0..100, experimentId, split: "user"|"request"}`, held behind one mutex, read on every request.

Per request on the traffic plane:

1. `X-Force-Variant: A|B` → that variant. Forced requests record **nothing** (no window stats, no exposure, no conversion): test traffic must not pollute the analysis.
2. `bluegreen`: weight 100 → B, weight 0 → A (other weights are rejected at the API).
3. `canary`: `rand() < weight/100` → B. Per request.
4. `ab`: user id from cookie `uid`. Missing → the router makes one (`v-` + 12 random hex), sets `Set-Cookie: uid=...; Path=/; Max-Age=31536000; SameSite=Lax`.
   - `split=user`: `bucket = fnv32a(experimentId + ":" + uid) % 100`; `bucket < weight` → B.
   - `split=request` (walkthrough step 4 only): `rand() < weight/100` → B, ignoring the bucket.
   - `GET /` while the experiment is `running` → `store.RecordExposure(uid, experimentId, variant)`. New row → `tracker.AddExposure(variant)`.
   - `POST /buy` while `running` → `store.RecordConversion(uid, experimentId)`. It returns the variant of the user's **exposure row** and whether a row was inserted. Inserted → `tracker.AddConversion(thatVariant)`. A user with no exposure row records nothing (brief pitfall 2).
5. Every non-forced proxied request is timed at the router and fed to the window recorder (`variant, latency, status >= 500`). A backend that cannot be reached gives 502 and counts as an error.

### Modules (`server/internal/...`, module `canarylab`)

1. **`bucket`**: `Hash(experimentID, uid string) uint32` (FNV-1a 32 of `experimentID + ":" + uid`, `hash/fnv`), `Bucket(...) int` (`% 100`), `Assign(experimentID, uid string, weight int) (variant string, hash uint32, bucket int)`. Pure.
2. **`stats`**: pure.
   ```go
   type Result struct { NA, XA, NB, XB int; RateA, RateB, Lift, Z, P, CILow, CIHigh float64 }
   func ZTest(nA, xA, nB, xB int) Result      // pooled p̂ for z; two-sided p = erfc(|z|/√2); 95% CI on pB−pA with the unpooled SE
   func RequiredN(baseline, mde, alpha, power float64) int   // ceil(((zα/2·√(2p̄(1−p̄)) + zβ·√(p1(1−p1)+p2(1−p2)))² / mde²), p2 = baseline+mde, p̄ = (p1+p2)/2
   func Verdict(r Result, requiredN int) string              // "Not enough data" | "B wins" | "A wins" | "No difference"
   ```
   Quantiles from `math.Erfinv` (`z = √2·Erfinv(2q−1)`). Any zero denominator (n = 0, p̂ = 0 or 1) gives `Z 0, P 1`, never NaN.
3. **`window`**: the canary window recorder. `Record(variant string, latency time.Duration, isErr bool)`, `Close(at time.Time) Window` returns per-variant `{requests, errors, errorRate, p95Ms}` and resets. p95 is nearest-rank over the window's samples (sort; at 3,000 rps × 10 s that is 30,000 floats).
4. **`canary`**: the promotion rule as a pure function.
   ```go
   type Config struct { Ladder []int; HoldWindows, MinRequests int; ErrMargin, P95Factor float64 }  // [1 5 25 50 100], 3, 200, 0.01, 1.5
   type State struct { Status string; StepIndex, Held int }   // Status: idle | running | complete | rolled_back | aborted
   type Decision struct { Action string; Weight int; Message string }  // Action: none | wait | hold | promote | rollback
   func Evaluate(cfg Config, st State, w window.Window) (State, Decision)
   ```
   On each closed window while `running`:
   - candidate requests `< MinRequests` → `wait` (held not counted, no rollback: brief pitfall 3).
   - candidate errorRate `>` stable errorRate + `ErrMargin` → `rollback`, weight 0, status `rolled_back`, message `Rolled back: error rate 6.1% vs 0.4%`.
   - stable has requests and candidate p95 `>` `P95Factor` × stable p95 → `rollback`, message `Rolled back: p95 160 ms vs 29 ms`.
   - else `held++`; `held == HoldWindows` → `promote` to the next ladder step, `held = 0`, message `Promoted to 25%`. Reaching 100 sets status `complete`, message `Promoted to 100%: canary complete`.
   Not running → action `none`. Start: status `running`, step 0, weight 1. Abort: weight 0, status `aborted`.
5. **`abtest`**: the experiment tracker. In-memory counters for the current experiment, guarded by a mutex.
   - `Start(cfg{ID, Weight, PA, PB, Split})`: resets counters, `requiredN = RequiredN(PA, 0.02, 0.05, 0.8)` (3,841 for the defaults), status `running`.
   - `AddExposure(v)`, `AddConversion(v)`. A **look** happens every 100 new exposures (total), once both variants have at least 100 users.
   - At each look: `ZTest`. If no peek verdict yet and `p < 0.05` → latch the **peek verdict** (`B wins` / `A wins`): what someone who stops at the first significant look would report. If both `n >= requiredN` → set the **fixed verdict** with `Verdict`, status `done`, counters frozen (the router stops recording for a done experiment).
   - `SetPeeking(bool)`. Displayed verdict = peeking on: peek verdict, else fixed verdict, else `Not enough data`; peeking off: fixed verdict, else `Not enough data`. Each change of the displayed verdict publishes a `verdict` event.
   - **A/A runner** (`POST /api/ab/aa`): runs `runs` experiments back to back, each `pA = pB = p`, id `aa-<unix>-<k>`. When a run is `done` it counts a peek false winner if the run latched a peek verdict, and a fixed false winner if the fixed verdict is `A wins` or `B wins`. One run gives both counts, so walkthrough step 5's "peeking on" and "peeking off" numbers come from the same 20 runs.
6. **`store`**: the seam to Postgres.
   ```go
   type Store interface {
     RecordExposure(ctx, uid, experimentID, variant string) (inserted bool, err error)
     RecordConversion(ctx, uid, experimentID string) (variant string, inserted bool, err error)
   }
   ```
   Adapters: `store/memstore` (maps + mutex, same semantics) and `store/pgstore` (pgx v5 pool). Schema created at startup (`CREATE TABLE IF NOT EXISTS`):
   ```sql
   CREATE TABLE exposures (
     user_id text NOT NULL, experiment_id text NOT NULL,
     variant char(1) NOT NULL CHECK (variant IN ('A','B')), ts timestamptz NOT NULL DEFAULT now(),
     PRIMARY KEY (experiment_id, user_id));                 -- one exposure per user per experiment
   CREATE TABLE conversions (
     user_id text NOT NULL, experiment_id text NOT NULL, ts timestamptz NOT NULL DEFAULT now(),
     PRIMARY KEY (experiment_id, user_id),
     FOREIGN KEY (experiment_id, user_id) REFERENCES exposures (experiment_id, user_id));
   ```
   Exposure: `INSERT ... ON CONFLICT DO NOTHING`. Conversion: one statement that inserts only when an exposure exists and returns its variant:
   `WITH e AS (SELECT variant FROM exposures WHERE experiment_id=$1 AND user_id=$2), ins AS (INSERT INTO conversions (experiment_id, user_id) SELECT $1, $2 FROM e ON CONFLICT DO NOTHING RETURNING 1) SELECT e.variant FROM e, ins`.
7. **`loadgen`**: the simulated users, inside the router process.
   - `Set(rps, users)`. Users `u00001 … u<users>` (`u%05d`). Every 10 ms it starts `rps/100` visits (fraction carried over), at most 1,000 in flight; a visit that would exceed that is counted as `dropped`.
   - A visit picks a user uniformly at random (returning visitors), `GET http://127.0.0.1:8080/` with `Cookie: uid=<id>`, reads `X-Variant`. In `ab` mode it then converts when `draw(experimentID, uid) < p[variant]` with `POST /buy` and the same cookie.
   - `draw` = first 8 bytes of `sha256("convert:" + experimentID + ":" + uid)` / 2⁶⁴: deterministic per user and experiment (a returning user makes the same choice), and independent of the FNV bucket.
   - It goes through the real traffic listener over HTTP, so it exercises exactly the path a browser does.
8. **`events`**: SSE hub. Subscribers get a buffered channel (256); a full channel drops the event for that subscriber. `routed`, `exposure` and `conversion` are sampled to at most one every 40 ms each (25/s), so 3,000 rps does not flood the page. A `metrics` event (same JSON as `GET /api/metrics`) is published every second.
9. **`api`**: control-plane handlers; validation; reads snapshots, never blocks the traffic plane.

### Seams

| Seam | Real | Fake (tests) |
|---|---|---|
| `store.Store` | `pgstore` (pgx v5) | `memstore` |
| Backends | `stable:8080`, `candidate:8080` | `httptest.Server` with scripted status and latency |
| Random: `func() float64` | `math/rand/v2` | fixed sequence |
| Clock / window tick | `time.Ticker` in `cmd/router` | tests call `Close` and `Evaluate` directly |
| Candidate faults: `func(rate float64, extraMs int) error` | HTTP `POST candidate:8080/admin/faults` | records the call |

### Config (env, `.env.example`)

`WINDOW_SECONDS=10`, `HOLD_WINDOWS=3`, `MIN_CANARY_REQUESTS=200`, `BASE_LATENCY_MS=20`, `DATABASE_URL=postgres://app:app@postgres:5432/app` (inside compose), `STABLE_URL=http://stable:8080`, `CANDIDATE_URL=http://candidate:8080`. Bad values stop the router at startup with the variable's name.

## API contract (control plane, `http://localhost:8014`)

Errors are `400 {"error":"<message>","field":"<field or empty>"}`. Unknown JSON fields are ignored; a body that is not a JSON object is 400 with field `""`.

| Method | Path | Body | Result |
|---|---|---|---|
| GET | `/api/health` | | `{"status":"ok"}` (used by the router `healthcheck`) |
| POST | `/api/mode` | `{"mode":"bluegreen","weight":100}` | 200 routing table. `mode` is `bluegreen` or `canary` (A/B starts with `/api/ab/start`). `weight` integer 0–100; `bluegreen` takes 0 or 100 only. Stops a running canary (status `aborted`) and a running experiment (status `idle`, counts kept for display). |
| POST | `/api/canary/start` | none | 200 routing table: mode `canary`, weight 1, canary status `running`, step 0. Restarts if already running. |
| POST | `/api/canary/abort` | none | 200 routing table: weight 0, canary status `aborted`. |
| POST | `/api/ab/start` | `{"experimentId":"exp-1","weight":50,"pA":0.10,"pB":0.12,"split":"user","peeking":false}` | 200 `ab` block of `/api/metrics`. All fields optional: id defaults to `exp-<unix ms>`, weight 50 (1–99), pA 0.10 (above 0, at most 0.98: the sample-size formula needs pA + 2 points below 1), pB 0.12 (0–1), split `user`, peeking unchanged. An id already used in this process is 400 field `experimentId` (its rows are in Postgres). Sets mode `ab`. Stops the A/A runner if it is running. |
| POST | `/api/ab/split` | `{"split":"request"}` | 200 routing table. `user` or `request`. |
| POST | `/api/ab/peeking` | `{"on":true}` | 200 `ab` block. |
| POST | `/api/ab/aa` | `{"runs":20,"p":0.10,"weight":50}` | 200 `ab` block; starts the A/A runner (runs 1–100, defaults shown). Resets the tally. Does not start load. |
| POST | `/api/load` | `{"rps":3000,"users":20000}` | 200 `load` block. rps 0–5000 (`0` stops); users 100–99999 (default 20000, kept when omitted). |
| POST | `/api/faults` | `{"candidateErrorRate":0.05,"candidateExtraLatencyMs":100}` | 200 `faults` block. Rate 0–1, latency 0–5000; omitted fields keep their value. Forwarded to the candidate's `/admin/faults`; 502 `{"error":"candidate unreachable","field":""}` when that fails. |
| GET | `/api/metrics` | | the JSON below |
| GET | `/api/bucket?uid=u00042&visits=10` | | `{"uid":"u00042","experimentId":"exp-1","hash":1076386627,"bucket":27,"weight":50,"variant":"B","split":"user","visits":["B",...]}`. `visits` 0–20 (default 0): that many real `GET /` requests through the traffic plane with that cookie; each entry is the `X-Variant` seen. Without an experiment, `experimentId` is `""`, variant is from the bucket with weight 50. Missing uid is 400 field `uid`. |
| GET | `/api/events` | | SSE, below |

`GET /api/metrics`:

```json
{
  "routing": {"mode":"canary","weight":25,"experimentId":"exp-1","split":"user"},
  "load":    {"rps":3000,"users":20000,"sent":91234,"dropped":0},
  "faults":  {"candidateErrorRate":0.05,"candidateExtraLatencyMs":0},
  "canary":  {"status":"running","ladder":[1,5,25,50,100],"stepIndex":2,"held":1,"holdWindows":3,
              "minRequests":200,"windowSeconds":10,"errMargin":0.01,"p95Factor":1.5,
              "windows":[{"at":"2026-12-07T14:02:10Z","decision":"hold",
                          "stable":{"requests":22500,"errors":0,"errorRate":0,"p95Ms":29.4},
                          "candidate":{"requests":7480,"errors":0,"errorRate":0,"p95Ms":29.2}}]},
  "ab":      {"experimentId":"exp-1","status":"running","weight":50,"split":"user","pA":0.10,"pB":0.12,"peeking":false,
              "nA":1200,"xA":118,"nB":1190,"xB":141,"rateA":0.098,"rateB":0.118,"lift":0.020,
              "z":1.58,"p":0.114,"ciLow":-0.005,"ciHigh":0.045,"requiredN":3841,
              "verdict":"Not enough data","peekVerdict":"","fixedVerdict":"",
              "aa":{"running":false,"runsWanted":0,"runsDone":0,"peekFalseWinners":0,"fixedFalseWinners":0}},
  "storeErrors": 0
}
```

`canary.windows` holds the last 30 closed windows, oldest first. Windows close in every mode (so the charts show traffic); only `running` acts on them. `decision` is the window's `Decision.Action`.

SSE frames (`event: <type>\ndata: <json>\n\n`):

| Event | Data |
|---|---|
| `metrics` | same JSON as `GET /api/metrics`; one on connect, then every 1 s |
| `routed` | `{"variant":"B","status":200,"ms":21.4}` (sampled) |
| `window` | one entry of `canary.windows` |
| `promoted` | `{"weight":25,"message":"Promoted to 25%"}` |
| `rolled_back` | `{"weight":0,"message":"Rolled back: error rate 6.1% vs 0.4%"}` |
| `exposure` | `{"uid":"u00042","variant":"B"}` (sampled) |
| `conversion` | `{"uid":"u00042","variant":"B"}` (sampled) |
| `verdict` | `{"experimentId":"exp-1","verdict":"B wins"}` |
| `log` | `{"message":"[14:02:07] Canary started at 1%"}` (mode changes, starts, aborts, faults, A/A run results) |

`: keepalive` every 25 s. Headers `Content-Type: text/event-stream`, `Cache-Control: no-cache`.

## Visualiser (`viz/`, plain HTML/CSS/JS, no build step, served by the router)

Workspace rules: light background, dark text, one accent for "what just happened"; 14 px minimum text, key numbers 28 px+; state changes animate 300–600 ms, none under `prefers-reduced-motion`; one column under 600 px; live data from SSE only (reconnect after 3 s). Layout and wording ideas from the reference repo's `frontend/` (top bar, panel heads, route line with moving dot, event log); its dark palette is not used. Charts are hand-written SVG.

1. **Header**: title, **load control** (rps number, users number, Start load / Stop load, sent and dropped counters). Load is shared by all tabs.
2. **Mode tabs**: Blue-green · Canary · A/B test. Clicking a tab only shows its panel; buttons inside the panel change the mode.
3. **Traffic bar** (full width): stable vs candidate share from `routing.weight`, weight in large text; `routed` events stream dots through it, coloured by variant, red when status ≥ 500.
4. **Blue-green panel**: "All to stable" and "Flip to candidate" (`POST /api/mode` bluegreen 0 / 100).
5. **Canary panel**: ladder 1 / 5 / 25 / 50 / 100 % with the current step lit and held windows as 3 pips; two SVG charts (error rate, p95 ms) with stable and candidate lines over the last 30 windows and the rollback threshold drawn (stable + 1 pp; 1.5 × stable p95); status pill; buttons Start canary · Abort; fault switches "5% candidate errors" and "+100 ms candidate latency"; event log of `promoted`, `rolled_back`, `log` lines (newest first, 200 max).
6. **A/B panel**: the two button variants rendered side by side as the app draws them; per variant users / conversions / rate; lift chart (horizontal axis with zero line, CI bar and point for `lift`, colour shows whether the bar clears zero); progress bar `min(nA,nB)/requiredN` with the number "3,841 per variant"; verdict badge; controls pA, pB, weight, Peeking toggle, Split user / request toggle, Start test, Run A/A ×20 with the tally "Peeking: 6 of 20 false winners · Fixed N: 1 of 20".
7. **User inspector**: uid input → Inspect shows hash, bucket, weight and variant; "Visit 10 times" shows 10 chips, one per `X-Variant` seen.

Mock server: `tests/mock/server.mjs` (Node, no dependencies, port 5114): serves `viz/`, validates the POST bodies like the contract, and fakes the SSE stream (metrics every 1 s, routed dots, a canary that climbs on a 2 s window, an A/B experiment whose counts grow).

## Test cases (numbers from the brief)

Bucketing (`internal/bucket`):
1. Deterministic: `Hash("exp-1","u00001")` is 3643950714, bucket 14; `Hash("exp-1","u00042")` is 1076386627, bucket 27; 1,000 repeated calls give the same result.
2. Split within ±2 points over 100,000 ids (`u000001…u100000`, experiment `exp-1`): weight 50 → B share in [48 %, 52 %]; weight 10 → [8 %, 12 %].
3. Experiments reshuffle users: of the users in B for `exp-1` (weight 50), the share also in B for `exp-2` is in [45 %, 55 %].

Statistics (`internal/stats`):
4. Worked example: nA = nB = 1000, xA = 100, xB = 130 → z 2.1027, p 0.0355, CI [0.0021, 0.0579] (±0.0005).
5. `RequiredN(0.10, 0.02, 0.05, 0.8)` is 3841 (the brief's "about 3,800").
6. nA = 0, or xA = xB = 0, gives z 0, p 1, no NaN.
7. `Verdict`: min(n) below requiredN → `Not enough data`; at requiredN with p < 0.05 → `B wins` (z > 0) or `A wins` (z < 0); p ≥ 0.05 → `No difference`.

Window recorder (`internal/window`):
8. Latencies 1…100 ms → p95 95 ms; status ≥ 500 counts as an error; `Close` resets; an empty variant has requests 0, p95 0.

Canary rule (`internal/canary`):
9. Healthy candidate (both 0 % errors, p95 29 ms, 300 candidate requests a window): 12 windows promote 1 → 5 → 25 → 50 → 100, three windows per step; status `complete`; messages `Promoted to 5%` … `Promoted to 100%: canary complete`.
10. 199 candidate requests with 50 % errors → `wait`; held unchanged; no rollback.
11. At step 25 %: candidate 6.1 % errors vs stable 0.4 %, 500 candidate requests → `rollback`, weight 0, status `rolled_back`, message `Rolled back: error rate 6.1% vs 0.4%`. Candidate 1.4 % vs 0.4 % (exactly +1 pp) → `hold`.
12. p95 160 ms vs 29 ms → `rollback`, `Rolled back: p95 160 ms vs 29 ms`; 43 ms vs 29 ms (1.48×) → `hold`.
13. After abort or rollback, further windows give `none` and the weight stays 0.

A/B tracker (`internal/abtest`):
14. Looks happen every 100 exposures once both variants have 100; a peek verdict latches at the first look with p < 0.05 and stays when p later rises; the fixed verdict is set at the first look with both n ≥ requiredN; status `done`; later `Add*` calls change nothing.
15. Displayed verdict follows the peeking toggle; a change publishes one `verdict` event.
16. A/A tally: a run that latched a peek verdict and ended `No difference` adds 1 to `peekFalseWinners` and 0 to `fixedFalseWinners`.

Router (`internal/router`, two `httptest` backends, `memstore`, scripted random):
17. Canary weight 25, random sequence [0.1, 0.3, 0.2, 0.9] → B, A, B, A; `X-Variant` set on each response; window recorder saw 2 + 2.
18. `X-Force-Variant: B` in canary weight 0 → B; nothing recorded.
19. A/B split user: no cookie → `Set-Cookie: uid=v-…`; same `uid` 10 × `GET /` → same variant, one exposure; `POST /buy` → one conversion attributed to the exposure's variant; a second `POST /buy` adds nothing; `POST /buy` from a user who never visited adds nothing.
20. A/B split request with scripted random: one uid gets both A and B over 4 requests, still exactly one exposure.
21. Blue-green weight 100 → every request B.
22. Canary rollback end to end on fakes: candidate backend returns 500 on 5 % of requests (every 20th), stable none; weight 25; 4,000 requests; `Close` + `Evaluate` → `rollback` on that window (acceptance: within 2 windows of the threshold being crossed).

Store (`internal/store/pgstore`, real Postgres via testcontainers, `make test-int`):
23. Same contract tests run against `memstore` (fast) and `pgstore`: second exposure → `inserted=false`; conversion without exposure → `inserted=false`; second conversion → `inserted=false`; conversion returns the exposure's variant.
24. Postgres only: a raw duplicate `INSERT INTO exposures` fails with SQLSTATE 23505 (the unique constraint is in the schema, not only in `ON CONFLICT`), and a raw `INSERT INTO conversions` without an exposure fails with 23503.

Load generator (`internal/loadgen`):
25. `draw` is deterministic per (experiment, uid); over `u00001…u20000` the share with draw < 0.10 is in [9.5 %, 10.5 %].
26. Against an `httptest` traffic plane: rps 200 for 1 s → 180–220 visits; in `ab` mode with a backend always answering `X-Variant: B` and pB 1.0, every visit is followed by `POST /buy`.

API (`internal/api`, `httptest`):
27. 400 with the right `field`: mode `x`; weight 101, -1, 2.5; bluegreen weight 50; pA 1.5; weight 0 on `/api/ab/start`; rps 6000; users 50; candidateErrorRate 2; split `x`; reused experimentId; missing uid.
28. `GET /api/metrics` has every field in the contract; `GET /api/events` sends a `metrics` event first.
29. `GET /api/bucket?uid=u00042` with experiment `exp-1` weight 50 → hash 1076386627, bucket 27, variant B (27 < 50); `visits=10` in split user → ten identical entries.

End to end (headless Chromium against `make up`, scratch Playwright script, not committed, as in the sibling labs): the brief's walkthrough 1–5 at 1280 px and 390 px.

1. Load 3,000 rps → Start canary → the ladder climbs to 100 % on its own (~2.5 min) with the healthy candidate.
2. Restart canary → at the 25 % step turn on "5% candidate errors" → `Rolled back: error rate …` within 2 windows; weight 0.
3. A/B pA 10 %, pB 12 % → verdict `Not enough data` until both reach 3,841, then `B wins` with the CI bar right of zero. (One run; B can lose by chance about 20 % of the time at 80 % power: re-run once if so.)
4. Inspector: `u00042` → bucket 27, 10 visits all the same. Split request → 10 visits mixed; a new A/B run's lift shrinks.
5. Run A/A ×20 → tally shows peeking false winners well above 1 in 20 and fixed-N false winners near 1 in 20.

## Failure modes to inject

| Failure | My prediction | What actually happened |
|---|---|---|
| 5 % candidate errors at the 25 % step: how many windows until rollback, and what weight after? | | |
| +100 ms candidate latency at 1 %: what does the canary do at 3,000 rps? At 1,000 rps? | | |
| Split by request during an A/B test: does the measured lift grow, shrink or stay? Why? | | |
| A/A ×20 with peeking: how many false winners? Without peeking? | | |
| Stop the candidate container (`docker stop canary-ab-testing-lab-candidate-1`) during a canary: what happens? | | |

## Decisions made without asking

Auto mode: each of these was my recommendation, taken without a question round.

1. **Project name `canary-ab-testing-lab`**, matching the other `*-lab` repos.
2. **Go**, the brief's language.
3. **Claude writes all code**; Darshan learns from the walkthrough and the learning doc (same as the last four labs).
4. **Start fresh, not from brief 07**: 07 was never built. From `DarshanGupta17/blue-green-deployment` only the dashboard's layout ideas (top bar, panel heads, route line with a moving dot, event log) are reused; it is Python + nginx with a dark theme, so no code is copied.
5. **The router never touches Docker.** `stable` and `candidate` are two fixed compose services; the fault switch is an HTTP admin endpoint on the app. No Docker socket mount.
6. **Two listeners**: control plane + dashboard on host 8014 (API port), routed traffic on host 9140 (extra-services block). Keeps dashboard calls out of the canary windows and lets Darshan open the shop page as a real user.
7. **Postgres 18** (SETUP.md wins over the brief's 16), host port 5514.
8. **Default 20,000 simulated users, not the brief's 5,000.** At weight 50, 5,000 users give only 2,500 per variant, so the brief's required 3,841 per variant could never be reached. Users are drawn at random (returning visitors), so 20,000 reaches 3,841 each after about 9,600 visits.
9. **User ids `u00001…u20000`** (`u%05d`) instead of `u0001…u5000`.
10. **The router records exposures and conversions**, not the app: only the router knows the experiment id and the uid. Apps stay stateless.
11. **A conversion counts once per user per experiment** (`conversions` primary key) and only with an exposure row (foreign key), so `p = x/n` is a true proportion and brief pitfall 2 is enforced by the schema.
12. **Simulated users convert by a deterministic draw** (`sha256` of experiment + uid), so a returning user makes the same choice and the true rates stay exactly pA and pB.
13. **Base latency 20 ± 10 ms in the apps** so p95 is stable and the 1.5× p95 rule does not fire on sub-millisecond noise.
14. **Default load 3,000 rps.** At the 1 % step, 200 candidate requests in a 10 s window need 2,000 rps; 3,000 gives margin. Below that the canary waits, as the brief says.
15. **Forced requests (`X-Force-Variant`) record nothing**: no window stats, no exposure, no conversion.
16. **Looks every 100 exposures** for peeking (once both variants have 100 users). The false-winner rate under peeking depends on how often you look; this fixes it so runs are comparable.
17. **A fixed-horizon experiment ends at requiredN**: verdict frozen, recording stops. With peeking the first significant look latches the verdict, but the run still continues to requiredN so one A/A run yields both the peeking and the fixed-N outcome.
18. **"A wins" verdict added** next to the brief's three; an A/A false winner can go either way.
19. **Extra endpoints** the screen needs and the brief's table lacks: `/api/ab/split`, `/api/ab/peeking`, `/api/ab/aa`, `/api/bucket`, `/api/health`; SSE `metrics` and `log` events (live data without polling).
20. **requiredN uses pA as the baseline** with a fixed 2-point MDE, α 0.05, power 0.8.
21. **SSE sampling**: `routed`, `exposure`, `conversion` at most 25/s each.
22. **`make test` stays fast** (fakes only); Postgres tests run with `make test-int` (testcontainers, build tag `integration`). Both run before the push.
23. **Click flow verified with a scratch Playwright script**, not committed, as in the sibling labs.

## Who writes what this time

- Tests: Claude (test-first, numbers from the brief)
- Core (bucketing, statistics, canary rule, A/B tracker, router): Claude, every non-obvious line explained in the phase 3 walkthrough
- Visualiser: Claude
- Walkthrough answers, the predictions column, "Core rule in my own words": Darshan

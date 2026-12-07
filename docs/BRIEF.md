# 14 — Canary releases and A/B testing (after blue-green)

**Language:** Go (same stack as brief 07; build 07 first and extend it, or start fresh with the same nginx-free Go router). **Infra:** Docker Desktop for the two app versions; Postgres 16 for experiment events. **Detail source:** spec only. Statistics follow the standard two-proportion z-test.

## Three release strategies, one router

| Strategy | Who gets the new version | Decided by | Question it answers |
|---|---|---|---|
| Blue-green (brief 07) | everyone, at once | an operator flip | "Does it start and pass health checks?" |
| Canary | a rising % of **requests** (1 → 5 → 25 → 50 → 100) | error rate and latency vs the stable version | "Is it safe under real traffic?" |
| A/B test | a fixed % of **users**, sticky | a business metric (conversion) with significance | "Is it better?" |

## What you will understand when done

- Why canary splits by request but A/B must split by user (a user flipping between variants pollutes the result).
- How deterministic bucketing works: `bucket = hash(experimentId + userId) mod 100`, so the same user always gets the same variant with no stored assignment.
- Automated canary analysis: promote or roll back from metrics, not by eye.
- Why you must not stop an A/B test the moment it looks significant (peeking inflates false positives), and how sample size is fixed in advance.

## Architecture

- **Router** (Go, `net/http/httputil.ReverseProxy`) in front of two app containers, `stable` and `candidate`. It owns the routing table: `{mode: "bluegreen"|"canary"|"ab", weight: 0..100, experimentId}`.
- **App** (Go): `GET /` returns a page with a "Buy" button; variant B has a different button colour and text. `POST /buy` records a conversion. A fault switch on the candidate adds latency or a 5% error rate.
- **Load generator** (inside the router process, toggled from the UI): simulated users `u0001…u5000`; each visits, and converts with probability `pA` or `pB` (defaults 10% and 12%) so there is a known true answer.
- Events go to Postgres: `exposures(user_id, experiment_id, variant, ts)` and `conversions(user_id, experiment_id, ts)`.

## Routing rules

- **Canary:** per request, `rand < weight/100` → candidate. Response header `X-Variant`.
- **A/B:** user id from cookie `uid` (set on first visit). `bucket = fnv32a(experimentId + ":" + uid) % 100`; `bucket < weight` → B. Log one exposure per user per experiment (unique constraint).
- **Override:** header `X-Force-Variant: A|B` for testing.

## Canary analysis

Every 10 s window compute, per version: request count, error rate, p95 latency. Promotion schedule 1% → 5% → 25% → 50% → 100%, each step held for 3 windows. Roll back to 0% immediately if candidate error rate > stable + 1 percentage point, or p95 > 1.5 × stable p95, with at least 200 candidate requests in the window (below that, wait).

## A/B analysis

- Per variant: users exposed `n`, conversions `x`, rate `p = x/n`.
- Two-proportion z-test: pooled `p̂ = (xA+xB)/(nA+nB)`, `z = (pB − pA) / sqrt(p̂(1−p̂)(1/nA + 1/nB))`, two-sided p-value. 95% confidence interval for the lift `pB − pA`.
- Required sample size per variant for baseline 10%, minimum detectable effect 2 points, α 0.05, power 0.8 (about 3,800 per variant; compute it and show it). The verdict stays "Not enough data" until both variants reach it.
- "Peeking" toggle: if on, the UI shows a verdict the moment p < 0.05. Run the A/A test (pA = pB) with peeking on and count how often it wrongly declares a winner.

## Backend contract

| Method | Path | Body / result |
|---|---|---|
| POST | `/api/mode` | `{mode, weight}` |
| POST | `/api/canary/start` · `/abort` | starts the automated schedule / sets weight 0 |
| POST | `/api/ab/start` | `{experimentId, weight:50, pA, pB}` |
| POST | `/api/load` | `{rps, users}`; `{rps:0}` stops |
| POST | `/api/faults` | `{candidateErrorRate, candidateExtraLatencyMs}` |
| GET | `/api/metrics` | per-version windows for canary; `{nA,xA,nB,xB,z,p,ciLow,ciHigh,requiredN}` for A/B |
| GET | `/api/events` | SSE: `routed`, `window`, `promoted`, `rolled_back`, `exposure`, `conversion`, `verdict` |

## Screen

1. **Mode tabs:** Blue-green · Canary · A/B test.
2. **Traffic bar** (top, full width): stable vs candidate share, with the current weight in large text; dots stream through it coloured by variant.
3. **Canary tab:** step ladder 1/5/25/50/100% with the current step lit; two small-multiple charts (error rate, p95) with stable and candidate lines and the rollback threshold drawn; event log ("Promoted to 25%", "Rolled back: error rate 6.1% vs 0.4%"). Buttons: Start canary · Abort · fault switches.
4. **A/B tab:** the two button variants rendered side by side; per variant users / conversions / rate; a lift chart with its 95% CI bar crossing or clearing zero; a progress bar toward the required sample size; the verdict badge ("B wins", "No difference", "Not enough data"). Controls: pA, pB, weight, Peeking toggle, Start, Run A/A test.
5. **User inspector:** type a user id → shows the hash, bucket number and variant; reload 10 times → always the same.

## Walkthrough: check you understand it

1. Canary with a healthy candidate → it climbs the ladder to 100% on its own.
2. Turn on 5% candidate errors at the 25% step → predict what happens, then watch the automatic rollback.
3. A/B with pA 10%, pB 12% → the verdict stays "Not enough data" until about 3,800 users each, then B wins with a CI above zero.
4. Check user stickiness in the inspector, then switch the A/B router to per-request splitting and explain why the numbers get worse.
5. A/A test with peeking on, run 20 times → count the false winners (expect well above 1 in 20). Turn peeking off → about 1 in 20.

## Acceptance checks

- [ ] Unit tests: bucketing is deterministic and within ±2% of the target split over 100,000 ids; z-test and CI match a known worked example; the sample-size formula gives about 3,800 for the defaults.
- [ ] Canary test: an injected 5% error rate triggers rollback within 2 windows of the threshold being crossed with enough requests.
- [ ] One exposure per user per experiment, enforced by a unique constraint.
- [ ] Walkthrough steps 1–5 each behave as described.

## Pitfalls to look for

- Assigning variants with `rand` per request in A/B mode.
- Counting conversions from users never exposed to the experiment.
- Comparing canary metrics across windows with too few requests (noise triggers false rollbacks).

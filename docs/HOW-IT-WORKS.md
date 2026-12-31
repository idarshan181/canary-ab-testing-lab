# Canary and A/B testing lab: how it works

**Start here:** run `make up`, open http://localhost:8014, and keep this doc beside the page. The shop page that real users see is http://localhost:9140.

Read one section at a time. Some end with a **Checkpoint**: one question to answer before you move on.

Words in *italics* the first time are in the [Glossary](#glossary) at the bottom.

This doc explains the mechanism. It leaves the outcomes of the failure table in [PLAN.md](../PLAN.md#failure-modes-to-inject) for you to predict and then run. [HANDOFF.md](../HANDOFF.md) records measured results, so read it after you have filled in your predictions.

---

## 1. The whole thing in 30 seconds

You have a new version of an app. Giving it to everyone at once is a bet: if it is broken, everyone sees it break. If it is only different, you do not know whether it is better.

So a *router* sits in front of the old version (**stable**, called **A**) and the new one (**candidate**, called **B**) and decides who gets which:

- **Blue-green:** everyone moves at once, and can move back at once.
- **Canary:** a small share of requests goes to B. The router compares errors and latency, then raises the share or drops it to zero.
- **A/B test:** a fixed share of users goes to B and stays there. You count who buys and ask whether the difference is bigger than chance.

The router is the easy part. The hard parts are:

- **Who gets B.** Per request, or per user?
- **When to believe a number.** A few requests prove nothing, and looking at a test again and again finds differences that are not there.

> **In one line:** a canary asks "is it safe?", an A/B test asks "is it better?", and both need enough data before they answer.

---

## 2. What we built

### The pieces

| Piece | Where | Job |
|---|---|---|
| Visualiser | `viz/` | Traffic bar, canary ladder and charts, A/B verdict, user inspector, event log |
| Router, traffic plane | [`router.go`](../server/internal/router/router.go#L132), port 9140 | Picks A or B for each request and proxies it |
| Router, control plane | [`api.go`](../server/internal/api/api.go#L115), port 8014 | Page, API, live events, the canary window loop |
| Shop app | [`appserver.go`](../server/internal/appserver/appserver.go#L36) | Two containers from one image: a blue "Buy now" button and an orange "Get yours today" button |
| Bucketing | [`bucket.go`](../server/internal/bucket/bucket.go#L24) | Turns a user id into a number from 0 to 99 |
| Window recorder | [`window.go`](../server/internal/window/window.go#L37) | Requests, errors and latencies for the current window |
| Canary rule | [`canary.go`](../server/internal/canary/canary.go#L109) | A pure function: state and window in, decision out |
| A/B tracker | [`abtest.go`](../server/internal/abtest/abtest.go#L72) | Counts, looks and verdicts |
| Statistics | [`stats.go`](../server/internal/stats/stats.go#L32) | z-test, confidence interval, sample size |
| Load generator | [`loadgen.go`](../server/internal/loadgen/loadgen.go#L95) | Simulated users who visit and sometimes buy |
| Store | [`pgstore.go`](../server/internal/store/pgstore/pgstore.go#L45) | One exposure and one conversion per user per experiment, in Postgres |

### One request

```
browser / load generator
        |
        v
   router :8080  ---- picks A or B ---->  stable (A)   or   candidate (B)
        |                                        |
        |  <------------- response --------------+      header X-Variant: A|B
        |
        +--> window recorder   (status and latency of every routed request)
        +--> Postgres          (A/B only: exposure on GET /, conversion on POST /buy)
```

One exception: a request with the header `X-Force-Variant: A|B` goes where it asks and is [recorded nowhere](../server/internal/router/router.go#L132-L138), so your own test traffic cannot distort the numbers.

### Why the core looks the way it does

The canary rule has no clock, no network and no database. It takes the config, its state and one closed window, and returns a decision ([`Evaluate`](../server/internal/canary/canary.go#L109)). A test can feed it a made-up window and check the answer at once.

The outside world sits behind *seams*: the store is an interface with a Postgres version and an in-memory one ([store.go](../server/internal/store/store.go#L7)), and the router takes its random function as a setting, so a test can script it ([`Config`](../server/internal/router/router.go#L47)).

---

## 3. Three release strategies

| Strategy | Who gets the new version | Who decides | Question it answers |
|---|---|---|---|
| Blue-green | everyone, at once | you, with one click | "Does it start and serve?" |
| Canary | a rising share of **requests** | a rule, from errors and latency | "Is it safe under real traffic?" |
| A/B test | a fixed share of **users** | statistics, from a business number | "Is it better?" |

In the router, the three are three branches of one [`switch`](../server/internal/router/router.go#L140-L154):

| Mode | How it picks | Remembers the user? |
|---|---|---|
| `bluegreen` | weight 100 means B, weight 0 means A | no |
| `canary` | `random() < weight / 100` means B, for [each request](../server/internal/router/router.go#L171-L176) | no |
| `ab`, split by user | the user's bucket is below the weight means B | yes, without storing anything |
| `ab`, split by request | the same random draw as canary | no |

[Blue-green](https://martinfowler.com/bliki/BlueGreenDeployment.html) keeps two environments and moves the router between them, which also gives a fast way back. A [canary release](https://martinfowler.com/bliki/CanaryRelease.html) rolls the change out to a small part first. The same article advises against mixing canary and A/B testing: they share the plumbing but not the goal, and an A/B test can take days while you want a rollout to finish sooner.

> **In one line:** the same router does all three; what changes is who it picks and who judges the result.

**Checkpoint:** a new version returns correct pages, but its new button text puts buyers off. Which of the three can tell you, and which cannot?

---

## 4. Bucketing: the same user, the same variant

An A/B test compares people. If one person sees the blue button today and the orange one tomorrow, their purchase says nothing clean about either. So the choice must be *sticky*.

One way is to store "user 42 is in B" in a database and read it on every request. This lab does not. It **computes** the answer every time:

```
hash    = FNV-1a 32 of  experimentId + ":" + uid
bucket  = hash % 100            0 .. 99
variant = B if bucket < weight, else A
```

([`Hash`](../server/internal/bucket/bucket.go#L8-L12), [`bucketOf`](../server/internal/bucket/bucket.go#L15), [`Assign`](../server/internal/bucket/bucket.go#L24-L32))

The same input always gives the same output, so there is nothing to store and nothing to share between router copies. [FNV](https://www.rfc-editor.org/rfc/rfc9923.txt) is a fast hash that is **not** cryptographic. That is fine here: the job is to spread users evenly, not to keep a secret.

Real values from the lab's hash:

| Input | Hash | Bucket | At weight 25 | At weight 50 |
|---|---|---|---|---|
| `exp-1:u00001` | 3643950714 | 14 | B | B |
| `exp-1:u00042` | 1076386627 | 27 | A | B |
| `exp-2:u00042` | 1989481856 | 56 | A | A |

### Why the weight is a threshold

`bucket < weight` means B owns the buckets `0 .. weight-1`. Raise the weight from 5 to 25 and B owns 0..24. That **includes** 0..4, so everyone who was in B stays in B, and only new people join. A rule such as "bucket is in some random set of size weight" would reshuffle people at every step.

With `exp-1` and the lab's 20,000 user ids (computed with the same hash):

| Weight | Users in B |
|---|---|
| 1 | 214 |
| 5 | 995 |
| 25 | 5,005 |
| 50 | 10,033 |

The split is close to the weight, not exactly on it.

This property is about the bucket rule. In this lab the [canary does not use it](../server/internal/router/router.go#L144-L145): canary picks per request.

### Why the experiment id is in the hash

Without it, the same users would be in B for every experiment. Those users would collect every new feature's effects, and one test would leak into the next. With the id in the key, each experiment reshuffles: `u00042` is bucket 27 in `exp-1` and bucket 56 in `exp-2`.

### Where the user id comes from

The router reads the `uid` cookie. If there is none, or it does not match the allowed characters, it [makes one](../server/internal/router/router.go#L179-L190) (`v-` plus 12 hex digits) and sets it for a year. The cookie is the identity: clear it and you are a new user.

> **In one line:** hash the user into 100 buckets and give B the lowest ones; no table, and raising the weight only adds people.

**Checkpoint:** why would `hash(uid) % 100`, with no experiment id, spoil the second experiment you ever run?

---

## 5. The canary

### The ladder

```
1 %  ->  5 %  ->  25 %  ->  50 %  ->  100 %
```

Each step below 100 must pass **3 good windows**. A *window* is 10 s of traffic. Reaching 100 % [completes the canary](../server/internal/canary/canary.go#L132-L137) at once, so a healthy run is judged on 12 windows.

The defaults are in [`DefaultConfig`](../server/internal/canary/canary.go#L40-L42); window length, hold count and minimum traffic can be set through the [environment](../server/cmd/router/config.go#L36-L42).

### A window

The router records each routed request's variant, latency and whether the status was [500 or above](../server/internal/router/router.go#L160). Every 10 s the window is [closed](../server/internal/window/window.go#L51-L57): for each version it yields requests, errors, error rate and *p95 latency*, and a new empty window starts. The timer runs [in every mode](../server/internal/api/api.go#L136-L150), so the charts always show traffic. Only a running canary acts on a window.

**p95** is the latency that 95 % of requests are at or below. The lab sorts all samples of the window and takes the [nearest rank](../server/internal/window/window.go#L66). An average would hide a slow tail: if 6 requests in 100 take a second, the average rises a little and p95 jumps to a second.

The router measures latency itself, around the whole proxied call, so it sees what a user would see.

### The rule

[`Evaluate`](../server/internal/canary/canary.go#L109-L141) checks in this order:

```mermaid
flowchart TD
  A[closed window] --> B{candidate requests < 200?}
  B -- yes --> W[wait: change nothing]
  B -- no --> C{candidate error rate ><br/>stable + 1 point?}
  C -- yes --> R[roll back to 0 %]
  C -- no --> D{candidate p95 ><br/>1.5 x stable p95?}
  D -- yes --> R
  D -- no --> E[held + 1]
  E --> F{held = 3?}
  F -- no --> H[hold]
  F -- yes --> P[promote, held = 0]
```

| Decision | When | Effect |
|---|---|---|
| `wait` | fewer than [200 candidate requests](../server/internal/canary/canary.go#L116-L118) | weight and held count stay as they are |
| `rollback` | error rate [above stable + 0.01](../server/internal/canary/canary.go#L119-L122), or p95 [above 1.5 × stable p95](../server/internal/canary/canary.go#L123-L126) | weight 0, status `rolled_back` |
| `hold` | healthy, fewer than 3 held | weight stays |
| `promote` | third healthy window | next step; 100 means `complete` |

Details that matter:

- **The comparison is with stable, in the same window.** If the database is slow for everyone, both versions slow down, and the candidate is not blamed. A fixed limit such as "p95 under 100 ms" cannot do that.
- **Both limits are strict.** Exactly 1 point worse holds. A tiny [epsilon](../server/internal/canary/canary.go#L106) absorbs floating-point error in that comparison.
- **The p95 check needs stable traffic.** With no stable requests in the window it is skipped.
- **One bad window is enough to roll back; three good ones are needed to move up.** Fast down, slow up.
- **The minimum is on candidate requests.** A window can expect `rps × weight × 10 s` of them, so the low steps are the hardest to fill. Work out what your load gives before you start.
- **Rolled back is final.** A rolled-back canary ignores later windows until you start a new one.

### What moves the weight

Only a promotion or a rollback [changes the routing table](../server/internal/api/api.go#L167-L171). The start button sets 1 %. Abort sets 0 %.

> **In one line:** judge only with enough requests, compare against stable, leave at once on one bad window, climb only after three good ones.

**Checkpoint:** with 1 candidate request in 100 failing and stable at 0 errors, what happens? Why is the margin not zero?

---

## 6. The A/B test

### What is counted

| Event | Counted when | Code |
|---|---|---|
| *Exposure* | first `GET /` of a user in this experiment | [`recordAB`](../server/internal/router/router.go#L193-L224) |
| *Conversion* | first `POST /buy` of a user who has an exposure | [conversion statement](../server/internal/store/pgstore/pgstore.go#L57-L66) |

So `n` is people who saw a variant, `x` is those people who bought, and `x/n` is a true proportion. The schema enforces it: a [primary key](../server/internal/store/pgstore/pgstore.go#L19) allows one exposure per user, and a [foreign key](../server/internal/store/pgstore/pgstore.go#L22-L23) refuses a conversion without one. A conversion is credited to the variant in the **exposure row**.

The simulated users have a known truth: by default A converts at 10 % and B at 12 %. Whether a user buys is a [fixed draw](../server/internal/loadgen/loadgen.go#L174-L177) from a SHA-256 of experiment and user, so a returning user does not roll the dice again. Real life gives you no such answer key. That is why the lab is useful: you can see when the statistics get it wrong.

### The question

B shows 12 % and A shows 10 %. Is B better, or did B just get luckier people?

The *null hypothesis* says there is no difference. The **two-proportion z-test** asks how surprising the gap would be if that were true ([`ZTest`](../server/internal/stats/stats.go#L32-L58); the textbook version is in the [NIST handbook](https://www.itl.nist.gov/div898/handbook/prc/section3/prc33.htm)):

```
pooled = (xA + xB) / (nA + nB)
z      = (pB - pA) / sqrt( pooled * (1 - pooled) * (1/nA + 1/nB) )
p      = erfc( |z| / sqrt(2) )          two-sided
```

`p` is the chance of a gap at least this large if the two were really equal. The lab calls it significant when `p < 0.05`. It is **not** the chance that B is better.

The **95 % confidence interval** for the lift `pB - pA` uses the [unpooled](../server/internal/stats/stats.go#L46-L48) standard error, because an interval does not assume the two rates are equal:

```
lift ± 1.96 * sqrt( pA(1-pA)/nA + pB(1-pB)/nB )
```

If the whole interval is above zero, the data points to B. Its width shows how precisely you know the lift.

Worked example from the unit test: 100 of 1,000 against 130 of 1,000 gives z = 2.10, p = 0.036, interval 0.2 to 5.8 points.

### How many users

Decide the sample size **before** the test. [`RequiredN`](../server/internal/stats/stats.go#L63-L72) needs four inputs:

| Input | Lab value | Meaning |
|---|---|---|
| baseline | pA | the rate you expect from A |
| minimum detectable effect | [2 points](../server/internal/abtest/abtest.go#L22) | the smallest lift you care to find |
| α | 0.05 | accepted chance of a false winner when nothing differs |
| power | [0.8](../server/internal/abtest/abtest.go#L23) | chance of finding the effect if it is really that large |

```
p1 = baseline, p2 = baseline + mde, p̄ = (p1 + p2) / 2
n  = ceil( ( z(1-α/2)·sqrt(2·p̄(1-p̄)) + z(power)·sqrt(p1(1-p1) + p2(1-p2)) )² / mde² )
```

| Baseline | Needed per variant |
|---|---|
| 5 % | 2,213 |
| 10 % (default) | **3,841** |
| 50 % | 9,806 |

Halve the effect you want to find and you need roughly four times the users. Power 0.8 also means that even when B really is 2 points better, about 1 run in 5 says `No difference`.

pA sizes the test and pB does not: the experiment does not know the true B rate, which is the thing it is trying to learn.

### Fixed horizon

The test is read at one planned point, the *horizon*. Every [100 new users](../server/internal/abtest/abtest.go#L164-L166) the tracker takes a [*look*](../server/internal/abtest/abtest.go#L185-L199). At the first look where **both** variants have at least `requiredN` users, it sets the [fixed verdict](../server/internal/stats/stats.go#L75-L86), marks the experiment `done` and stops counting.

| Verdict | Meaning |
|---|---|
| Not enough data | the horizon is not reached |
| B wins / A wins | p < 0.05, with that side ahead |
| No difference | p ≥ 0.05. This is "not shown", not "proven equal" |

The load generator has 20,000 users and picks them at random, so users return. Reaching 3,841 per variant at weight 50 takes about 9,700 visits. With fewer than 7,682 users in the pool, a 50/50 test at the default rates could never finish.

> **In one line:** fix the sample size first, count people and not visits, and judge once.

**Checkpoint:** why does the test need 3,841 users in *each* variant, and what does weight 90 do to the time it takes?

---

## 7. Peeking, and why an A/A test finds winners

With *peeking* on, the lab does what an impatient person does: it takes the [first look](../server/internal/abtest/abtest.go#L188-L194) with `p < 0.05` and calls that the result. The tracker keeps that **peek verdict** apart from the fixed one, and the toggle chooses which the badge [shows](../server/internal/abtest/abtest.go#L109-L117).

**Why this is wrong.** `p < 0.05` has a 5 % false alarm rate for **one** look planned in advance. While data arrives, `p` wanders up and down. Each look is another chance for it to dip below 0.05 by luck, and stopping at the first dip keeps the lucky moment and throws away the rest. The more often you look, the higher the real false-winner rate. Evan Miller's [How Not To Run an A/B Test](https://www.evanmiller.org/how-not-to-run-an-ab-test.html) shows that testing after every observation can push a nominal 5 % to 26.1 %.

This lab looks every 100 users, so its own rate is not that number. Measure it.

**The A/A test** runs both sides with the same true rate. Every winner it declares is false by construction. That makes it a check on the whole pipeline: the split, the counting and the decision rule.

The [A/A runner](../server/internal/api/aa.go#L38-L80) runs 20 experiments one after another, each with a new id and `pA = pB`. Each run [counts twice](../server/internal/abtest/abtest.go#L219-L237): did a look ever declare a winner, and did the fixed verdict? Both answers come from the same data. It needs load running.

Twenty runs is a small sample. With a true 5 % rate you expect 1 false winner, but 0 or 3 would not be strange. Run it more than once before you read much into a count.

> **In one line:** a p-value is honest for the number of looks it assumed; look more and it promises more than it can.

**Checkpoint:** an A/A test at a fixed horizon reports a winner once in 20 runs. Is something broken?

---

## 8. Splitting by user or by request

| Question | Split by user | Split by request |
|---|---|---|
| What one person sees | one variant for the whole experiment | possibly both |
| What `n` counts | users, each in one group | users, grouped by the variant of their **first** exposure |
| What a purchase can be credited to | the only variant they saw | the first one they saw |
| Good for | A/B tests, anything with a user-level result | canaries, where each request is judged on its own |

A canary's measures (did this request fail, how long did it take) belong to the request, so splitting by request is right: it reaches the target share quickly, however uneven the users are. An A/B test's measure (did this person buy) belongs to the person.

The **Split by request** toggle changes only the [routing table](../server/internal/router/router.go#L146-L153). The exposure row still keeps the first variant ([`ON CONFLICT DO NOTHING`](../server/internal/store/pgstore/pgstore.go#L47)). Think through what that does to each group before you run it, and write your prediction in PLAN.md first.

> **In one line:** split by the same unit you measure.

---

## 9. Reading the page

| On screen | What it is |
|---|---|
| **rps / users** (header) | The load generator. Visits per second, and how many different users it picks from. |
| **sent / dropped** | Visits started, and visits skipped because too many were still running. |
| **Traffic bar** | The routing weight, with a sample of real requests as dots. Red dot: status 500 or above. |
| **Ladder and held windows** | The canary step, and how many good windows it has. |
| **Charts** | Error rate and p95 per window, stable and candidate, with the rollback threshold. |
| **5% candidate errors / +100 ms** | Fault switches, sent to the candidate app's [fault endpoint](../server/internal/appserver/appserver.go#L87). |
| **Lift chart** | `pB - pA` with its 95 % interval against zero. |
| **Progress bar** | The smaller of nA and nB against the required size. |
| **User inspector** | A uid's hash, bucket and variant, and ten real visits. |

The dots and the live exposure events are a [sample](../server/internal/events/events.go#L66-L79), at most one per type every 40 ms. The counts and the charts are not sampled.

A healthy candidate at the default 3,000 rps climbs to 100 % by itself, with p95 about 30 ms for both versions.

---

## 10. The options, and what each one trades

### The knobs in this lab

| Knob | Default | Lower | Higher |
|---|---|---|---|
| `WINDOW_SECONDS` | 10 | Faster decisions, fewer requests in each, noisier p95 | Steadier numbers, slower rollback |
| `HOLD_WINDOWS` | 3 | Faster rollout, less evidence per step | More evidence, and more time for slow faults such as a memory leak to show |
| `MIN_CANARY_REQUESTS` | 200 | Judges small samples, so chance can trigger or hide a rollback | Needs more traffic before anything moves |
| Error margin, p95 factor | 1 point, 1.5× | Catches smaller regressions, more false rollbacks | Tolerates more harm |
| MDE | 2 points | Finds smaller lifts, needs many more users | Fast, but misses modest improvements |
| Weight (A/B) | 50 | Protects more users from a bad B, but the small group takes longer to fill | Same in reverse. 50/50 finishes fastest. |

The first three are environment variables; a bad value [stops the router at startup](../server/cmd/router/config.go#L55-L65). The margin, factor and ladder are fixed in [code](../server/internal/canary/canary.go#L40-L42).

### Other ways to move traffic

| Approach | What it does | Good | Cost |
|---|---|---|---|
| **Own router** (this lab) | A proxy you wrote picks the version | You see every rule | You must run it, and it is in every request's path |
| **Load balancer weights**, such as [AWS ALB weighted target groups](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/rule-action-types.html) | The balancer splits by weight, with optional cookie stickiness | No extra hop or code | The decision rule lives elsewhere; splits are coarse about who |
| **Service mesh**, such as [Istio](https://istio.io/latest/docs/concepts/traffic-management/) | Sidecar proxies apply percentage splits between services | Works for internal calls too | A mesh to operate |
| **Hash in the web server**, such as nginx [`split_clients`](https://nginx.org/en/docs/http/ngx_http_split_clients_module.html) | Hashes a string into percentage ranges | Sticky with no storage, like this lab | No analysis |
| **[Feature flags](https://martinfowler.com/articles/feature-toggles.html)** | One deployed build; code asks who gets the feature | Turn off without a deploy, target cohorts | Flags pile up in the code; does not test the deploy itself |
| **Shadow traffic** ([mirroring](https://istio.io/latest/docs/tasks/traffic-management/mirroring/)) | A copy of live requests goes to the new version; its answers are discarded | No user is exposed to its answers | Cannot measure whether users like it; writes need care or they happen twice |

### Other ways to decide

| Approach | Idea | Trade-off |
|---|---|---|
| **Fixed horizon** (this lab) | Choose n, test once | Simple and honest; you must wait, even when the gap is obvious |
| **Sequential testing** ([always valid p-values](https://arxiv.org/abs/1512.04922)) | Statistics built for continuous monitoring | You may look and stop at any time; the method is harder, and for a given effect it can need more data than a well-sized fixed test (rule of thumb) |
| **Multi-armed bandit** | Shift traffic towards the side that is winning while the test runs | Fewer users get the worse side; the lift estimate is harder to trust (rule of thumb) |

---

## 11. Where you'd see this for real

- **Progressive delivery controllers.** [Argo Rollouts](https://argo-rollouts.readthedocs.io/en/stable/features/canary/) declares a ladder in Kubernetes as `setWeight` and `pause` steps, and can [run an analysis](https://argo-rollouts.readthedocs.io/en/stable/features/analysis/) that promotes or aborts from metrics.
- **SRE practice.** Google's [Canarying Releases](https://sre.google/workbook/canarying-releases/) calls the new part the canary and the rest the control, and compares their metrics.
- **Experiment platforms** add what this lab leaves out: many experiments at once, guardrail metrics and exposure logs.

### In a design interview

Say it in this order:

1. **The goal.** Safety (canary) or a product decision (A/B)?
2. **The unit of the split.** Request or user? Match what you measure.
3. **Stickiness.** Hash of experiment and user id; no lookup table.
4. **The canary rule.** Compare with the old version at the same moment, require a minimum sample, roll back fast, promote slowly.
5. **The A/B rule.** Baseline, minimum effect, α and power give n. Do not stop early unless the statistics allow it. Run an A/A test.

Then name the catch: **error rate and latency do not see a wrong answer with status 200.** A canary also needs business or correctness metrics.

---

## 12. Limits of this lab (good talking points)

- **Conversion lag at the horizon.** The experiment freezes the moment both variants reach `requiredN`. Users exposed just before that may buy after it, so they count in `n` and not in `x`. Measured rates run about 1–3 % low (relative), and the lift barely moves. Real systems wait out a conversion window before they read the result.
- **Mild contamination under split by request.** Only a user who returns can be shown both variants. With 20,000 users and about 9,700 visits in a run, only about one visit in five is from a returning user, so the contamination is mild. A smaller `users` value means more returning visits and a stronger effect.
- **The load generator has a cap of [1,000 visits in flight](../server/internal/loadgen/loadgen.go#L62-L64).** A visit over the cap is [not sent](../server/internal/loadgen/loadgen.go#L122-L125) and shows in `dropped`. Drops were seen at 5,000 rps and none at 3,000, so at high settings the real rate can be below the one you typed.
- **Simulated users.** They convert at exactly the rates you set, on the first visit. Real users differ by day, device and country, and some buy a week later.
- **One business metric, one experiment at a time.** No guardrail metrics, and no correction for testing several things.
- **Canary picks per request.** A person can see the old page and then the new one during a rollout.
- **Only status and latency judge the canary.** A candidate that returns a wrong page with status 200 passes.
- **State is in memory.** Routing table, canary progress and experiment counts are lost when the router restarts. The exposure and conversion rows stay in Postgres.
- **One router.** Two copies would each keep their own windows and counts. Bucketing would still agree; the judging would not.
- **A store failure loses the event.** The request is still served; the failed write is [counted](../server/internal/router/router.go#L227-L234) and not retried.

---

## 13. API cheat sheet

All on `http://localhost:8014`. The full contract is in [PLAN.md](../PLAN.md#api-contract-control-plane-httplocalhost8014).

| Method | Path | Notes |
|---|---|---|
| POST | `/api/load` | `{"rps":3000,"users":20000}`; rps 0 stops |
| POST | `/api/mode` | `{"mode":"bluegreen","weight":100}` |
| POST | `/api/canary/start`, `/api/canary/abort` | start the ladder / weight 0 |
| POST | `/api/faults` | `{"candidateErrorRate":0.05,"candidateExtraLatencyMs":100}` |
| POST | `/api/ab/start` | `{"weight":50,"pA":0.10,"pB":0.12,"split":"user"}` |
| POST | `/api/ab/split`, `/api/ab/peeking`, `/api/ab/aa` | split unit, peeking toggle, A/A runner |
| GET | `/api/bucket?uid=u00042&visits=10` | hash, bucket, variant, real visits |
| GET | `/api/metrics`, `/api/events` | snapshot / live stream |

```bash
curl -si localhost:9140/ | grep -iE 'x-variant|set-cookie'
curl -s 'localhost:8014/api/bucket?uid=u00042'
curl -s localhost:8014/api/metrics
```

### Make commands

| Command | Does |
|---|---|
| `make up` | Build and start postgres, stable, candidate and router; wait until healthy |
| `make down` | Stop and wipe the data |
| `make test` | Fast tests on fakes |
| `make test-int` | Postgres tests with testcontainers |
| `make logs` | Follow the router |
| `make scan` | gitleaks |

---

## 14. Check yourself

Answer without looking. Then check against the code and the running page.

1. What question does each of blue-green, canary and A/B answer?
2. How does the lab keep a user on one variant without storing the choice?
3. Why does raising the weight never move a user out of B, under one experiment id?
4. Name the three outcomes a judged window can lead to, and the fourth for a window that is not judged.
5. Why compare p95 with stable's p95 and not with a fixed number?
6. What do α and power each protect you from?
7. Why is a p-value from the fifth look not the same as one from a single planned look?
8. What can an A/A test catch that unit tests cannot?

Then:

- Answer the questions in [WALKTHROUGH.md](../WALKTHROUGH.md).
- Write your predictions in the PLAN.md "Failure modes to inject" table **before** you run each one.
- Then write "Core rule in my own words" in PLAN.md.

---

## Glossary

### Releasing

- **Router**: the proxy that decides which version serves a request.
- **Stable / candidate**: the old and new versions. Here also A and B.
- **Weight**: the percentage sent to the candidate.
- **Blue-green**: two environments, one live; switch all traffic at once.
- **Canary release**: send a small share to the new version first, then raise it.
- **Rollback**: send the traffic back to the old version.
- **Shadow traffic**: a copy of real requests whose answers are thrown away.
- **Feature flag**: a switch in the code that decides who sees a feature.

### The canary rule

- **Window**: the requests of one 10 s slice.
- **Held window**: a good window counted at the current step.
- **Error rate**: failed requests divided by all requests.
- **p95 latency**: 95 % of requests are at or below this time.

### Statistics

- **Exposure**: a user saw a variant.
- **Conversion**: that user did the thing you want.
- **Lift**: `pB - pA`, in percentage points.
- **Null hypothesis**: the assumption that there is no difference.
- **p-value**: how often chance alone would give a gap this large.
- **α (alpha)**: the accepted false-winner rate, 0.05.
- **Power**: the chance of detecting a real effect of the chosen size.
- **Minimum detectable effect (MDE)**: the smallest lift the test is sized to find.
- **Confidence interval**: the range of lifts that fit the data.
- **Fixed horizon**: the sample size is set in advance and the test is judged there.
- **Peeking**: judging early and repeatedly.
- **A/A test**: both sides identical; any winner is false.

### Code and design

- **Bucket**: a user's number from 0 to 99.
- **Sticky**: the same user keeps the same variant.
- **Pure function**: the result depends only on the inputs.
- **Seam**: an interface where a real dependency can be swapped for a fake.
- **SSE (Server-Sent Events)**: one long HTTP response on which the server pushes events.

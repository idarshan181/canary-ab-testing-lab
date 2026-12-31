# Canary and A/B testing lab

Brief 14 from my System Design Build Plan. Language: go.

## Run

    make up        # build and start postgres, stable, candidate and router, all healthy
    make test      # fast tests on in-memory fakes (no Docker needed)
    make test-int  # Postgres tests with testcontainers (needs Docker)
    make down      # stop and wipe local data

- Dashboard and control API: http://localhost:8014
- The shop as a real user sees it (routed traffic, sets the `uid` cookie): http://localhost:9140

## What this shows

A router in front of two versions of a small shop app (A = stable, B = candidate). A canary sends a rising share of requests to B (1, 5, 25, 50, 100 percent) and rolls back on its own when B's error rate or p95 latency is worse than stable's. An A/B test splits users, not requests, with `hash(experimentId:uid) mod 100`, so a user keeps the same variant with no stored assignment. A z-test, a confidence interval and a required sample size show when a difference is real, and the A/A runner shows how often peeking at the results early declares a winner when there is no difference. Break it with the fault switches (5% candidate errors, +100 ms latency), by splitting per request instead of per user, and by turning peeking on.

[docs/HOW-IT-WORKS.md](docs/HOW-IT-WORKS.md): how blue-green, canary and A/B testing work, this lab's code map, the statistics, and an interview cheat sheet.

## What I learned by breaking it

(Fill in after step 5 of the walkthrough.)

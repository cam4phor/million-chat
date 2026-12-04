# Stage 5 · Initial Zoom Out Review
Target: docs/design.md

## A. Zoom-out reviewer (egm-zoom-out) — Verdict: REVISE. 0 blockers, 6 major, 7 nits.
M1. River chosen but the design hand-rolls the queue (own jobs table, index, retry, reschedule). Use River's table and APIs (transactional enqueue, snooze, retries, per-queue pools); keep only action kinds, rate buckets, error→Outcome mapping. Kind() conflates River job kind and queue.
M2. raw_events used as a second hand-rolled queue (T2 claims with SKIP LOCKED; no state column). T1 should insert the event and enqueue a `route` River job in the same transaction; raw_events stays an append-only audit/dedup log.
M3. Unique dedup_key is impossible on a day-partitioned table (unique must include partition key); adding the day breaks dedup across midnight. 14-day retention ≈ 56 GB > 50 GB target. Use a small unpartitioned dedup table pruned after ~48 h; shrink/drop raw payloads after routing; state retention for runs/run_steps/jobs.
M4. Capacity target merges two deployments: 1,000 creators/1M is the hosted edition (split roles); self-host is a few accounts. Size each separately.
M5. limits.yaml doc-scraper is speculative; usage headers exclude messaging, so "override downward" does not cover the binding limits. Keep limits.yaml static with quotes; drop scraper; manual check in release checklist.
M6. "Rewrite, not a port" not weighed: add "evolve the Python prototype" to alternatives; list what carries over (Meta call shapes, tap-opens-24h behaviour).
Nits: N1 run state duplicated in 4 places (Throttled/Retrying are job facts); N2 snapshot step configs into the run instead of versioned workflow_steps; N3 workspaces speculative, Google OAuth adds self-host friction; N4 defer OpenTelemetry; N5 80/h unsourced, sampling optional; N6 follow-gate contradiction; N7 roles and Action interface are fine.
Meets the standard: Postgres-only; match by media id; write-then-200; one jobs table; linear 4 steps; clear non-goals.

## B. Inventive catalyst (egm-inventive-catalyst, REVIEW) — 3 major, 2 nits

1. MAJOR · Shared per-step queues vs per-account isolation (§8.3 L184, §8.6 L223, L88). A viral account floods the private_reply queue; workers claim, find bucket empty, reschedule: head-of-line blocking, churn, vacuum pressure, bunching. Fix: keep backlog as runs (Queued); a per-account dispatcher creates a job only when the account has a token (≤ burst rows per account); optional pre-reserved slots give exact run_at and the creator's ETA; round-robin across accounts. Cost: dispatcher loop + watchdog; re-slot on throttle; more scheduling code than stock River.
2. MAJOR · Static 200/h gives up 3.75× throughput (§8.6 L218, L297, L319). Fix: adaptive pacing per account (raise slowly, cut sharply on 2534001/4/17/613; remember ceiling), floor ~50/h, cap 750/h, creator-set max. Cost: probing risks account enforcement (opt-in for hosted); less predictable ETA.
3. MAJOR · 5xx retries 2/4/8 min then Fail (L235, L203): a 15+ min Meta outage fails every run in flight. Fix: circuit breaker per account and global; runs return to Queued without spending attempts; retry budget by expires_at, not count. Cost: tuning; flapping.
4. NIT (Major once outside actions ship) · No in-doubt state; one at-least-once policy for all actions (L173, L189–194). Fix: commit run_steps.state = sending with idempotency key (run_id+position+version) before the call; Action declares Delivery() AtLeastOnce | AtMostOnce | Reconcile. Cost: one extra commit per step.
5. NIT · Ingest durability depends on Postgres (L169). Fix: local fsync'd spool file when Postgres is slow/down, drained later (dedup_key makes it safe); group commit / micro-batch inserts at peak.

Also: disk budget does not add up (≈56 GB raw_events vs ≥ 50 GB target).

# Stage 8 · Intermediate Zoom Out (egm-zoom-out) — Verdict: REVISE
All six Stage 5 majors stand; none contradicted by Stages 6–7.

## A. Use the lighter fix
1. Public reply best-effort: no token → skip, ledger "skipped (rate)"; 80/h marked as our choice. No sampler.
2. Isolation: add rate_buckets.next_slot; reserve a slot at enqueue and set River ScheduledAt; snooze on throttle. FIFO per account and creator ETA fall out. No dispatcher loop.
3. Duplicate link: reword weak point 2 to "narrowed to one Meta call; accepted"; add open question whether Meta rejects a second private reply. Defer Delivery() enum.
4. Follow gate: drop N; ask once, then send. Define the follow-check API and limit_kind.
5. Tests use a second account; Test run = filtered ledger view.
6. Watchdog = Compose restart: unless-stopped + /healthz; restart target < 30 s.
7. Remove Throttled/Retrying from run states.
8. Disk: small dedup table pruned at ~48 h; shrink raw payloads after routing; then state the total.
9. Security: 1–2 risk rows (signature check, /api session auth incl. self-host admin login), not a threat model.
10. Broker argument: cross-system transaction only; target ≈ 700 jobs/s; benchmark during implementation.

## B. Apply as written
Structural M1–M3 and nits 1–8; Comprehension 5 (one versioned record: trigger + steps as jsonb; draft = newest unpublished version), 6 (Waiting expires 24 h after entering), 9 (five rows only), 11–15, 17, 19, 20; Style 1, 3, 4, 7, 10–12, nits 13–24.

## C. Stage 5 cross-check
M1 backed up (adopt River). M2 stands. M3 backed up. M4 stands: keep 1M/one-pod as stress target plus a smaller self-host profile. M5 stronger. M6 stronger; tap-opens-24h is a prototype observation pending OQ1. N3 limited to workspaces table. Catalyst: B1 → slot reservation; B2 adaptive pacing not supported, keep static 200/h; B3 only expires_at-based retry budget, defer breaker; B4 defer; B5 YAGNI.

## D. Altitude
~50 edits. Keep §3 as the source table, §8.7 at row level, no pseudocode.

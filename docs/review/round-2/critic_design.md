# Round 2 · Stage 7 · Design critic (egm-design) — needs revision: 0 blockers, 16 major, 10 nits
M1 Timeout/5xx retry can resend a link with no crash; L104 false. Treat as "unknown outcome"; no retry of non-idempotent sends or ledger "delivery uncertain".
M2 River's own retry/rescue bypasses slot reservation; run stuck Running; taps dropped after ~30 s. Specify MaxAttempts, rescue, error handler.
M3 Rules 3 and 5 need direct UPDATE/DDL on river_job (no API for bulk reschedule). Own the schedule in our table and hand due jobs to River, or pin version + risk.
M4 Hot-row lock on rate_buckets per account; T2 serialised at fsync rate (slow on Docker Desktop Mac); rule-3 UPDATE over 31k–117k rows holds the lock. Reserve outside main tx; bucket-level offset; load-test one-account peak on Mac.
M5 App-wide throttle (code 4) behaviour undefined; release bunches all accounts.
M6 The throttled (running) job's own fate undefined.
M7 Retry slot formula ignores backoff.
M8 Give-back leaves holes; pause keeps slots; recompute races without lock. Re-pack.
M9 Isolation fails at worker pools: one account at 100/s × 0.3–2 s fills send_link pool. Per-account concurrency caps.
M10 Ingest shares DB pool with 150–500 workers; reserve a pool + statement timeout.
M11 Ledger can't store repeat / no-workflow / own comments; add comments (ledger_events) table keyed by comment_id.
M12 Retention (14 d runs) breaks one-run-per-commenter; keep a lifetime marker or say "per 14 days".
M13 Comment from.id vs messaging sender.id may differ (IGSID); add to §12; fallback link contact on first postback.
M14 Spam/policy blocks (e.g. 368) fall to Fail(run); should pause account + alert.
M15 Capacity model ≠ hosted topology; hosted single Meta app = shared unsubscribe blast radius.
M16 Postgres churn/vacuum/WAL unbudgeted; partition webhook_dedup; autovacuum for river_job.
Nits: N1 test once per account (reset); N2 expires_at after tap; N3 Waiting runs on pause/unpublish; N4 stale taps vs current_step; N5 deletion status URL, raw_events scan, backups; N6 subscribed_apps, refresh job, auto re-subscribe; N7 code 32, code 4 on messaging; N8 Rust clause; N9 KMS, CSRF, reconnect from other workspace; N10 last fixes not re-checked.

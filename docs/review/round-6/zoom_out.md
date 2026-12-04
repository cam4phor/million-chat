# Round 6 · Zoom out — pass with changes: 0 blockers, 3 major, 5 nits
M1 River leader only *inserts* periodic jobs; any replica works them; tick-skip needs unique jobs (not used). Don't rely on leader-only execution: SKIP LOCKED in dispatcher, conditional updates in sweeper make concurrent ticks safe. (Verify against River docs.)
M2 Pause: Held vs Queued; dispatcher doesn't filter workflow status → release/refuse loop. T4a → Held; pause moves Queued↔Held only.
M3 tap_pending_step: replace with route job returning retryable error when run is Dispatched/Calling; River retries after T4b commits. Removes column, outcome special case, advance row.
Nits: picker HMAC unnecessary (webhook already signed; check account, sender, age, active); comments.run_id vs runs.comment_id duplicate; runs.channel derivable; altitude (ingest timeouts, deadline() name); §3.1 reference rows → evidence file; §10 trim review-history rows.

Verified (riverqueue.com/docs/periodic-jobs, unique-jobs, leader-election, 4 Dec 2026): "Periodic job insertion is performed by the cluster's leader"; any worker client runs them. No documented no-overlap option for periodic jobs; unique jobs "execute at least once". → M1 confirmed.

# Round 5 · Zoom out — approve with changes: 0 blockers, 3 major, 4 nits
M1 Settle Q2, Q3, Q6 on the owner's reels before the build (like Q1, L97); build one branch. Q3 = same id removes merge rule, half the contacts keys, risk row.
M2 Send API: in-flight cap (min 20) limits to ~10–60/s, so 100/s bucket never binds. One throttle per resource: cap as mechanism, 100/s ceiling only, or size cap ≥ 100/s × p99 latency.
M3 advance/tap_pending matrix (4 events × 4 state groups + flag): fold tap_pending into the Queued transition at T4b if possible, else add a state diagram.
Nits: 4 don't document --role split until measured. 5 altitude: Go interface, cookie/CSRF, Postgres settings, plain-words note → impl plan / Docker guide. 6 limits.yaml: runtime numbers only; quotes/URLs stay in docs. 7 contacts retention → 14 days.
Not flagged: hosted replicas, HMAC picker, message_dedup, dead_letters, 4 buckets, §10 rejections.

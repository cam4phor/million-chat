# Stage 7 · Critic Review
Target: docs/design.md · standard: feature-spec-standard

## A. Design critic (egm-design) — 3 blockers, 12 major, 8 nits
### Blockers
1. Shared jobs table + "reschedule to next token" breaks account isolation (L88, 161, 171, 184, 218, 223): a viral backlog sits at the head of the shared index; all rescheduled jobs fall due at the same next token → O(backlog) UPDATE storm. Fix: reserve a slot run_at per account at enqueue, or claim only from accounts with tokens, round-robin. Load-test 1M backlog for one account with 999 others active.
2. Dedup on day-partitioned raw_events cannot be unique across days (L150, 156, 169); retries crossing midnight duplicate; postbacks have no second guard → second link DM. Fix: unpartitioned webhook_dedup(dedup_key pk, seen_at) pruned after > 36 h, or hash partitioning; unique (run_id, position) on jobs.
3. Disk budget: 4 GB/day × 14 d ≈ 56 GB > 50 GB, before jobs/runs/WAL; no retention for runs/run_steps/jobs (L89, 91, 102, 104).
### Major
4. Error mapping too broad (L227–235): plain code 100 must Fail, key on subcode 2534001; code 4 is app-level (hosted needs app-wide throttle); some code-10 subcodes are per-message; no default row. Build (code, subcode) → scope {app, account, limit_kind, run} table with default Fail/run.
5. FIFO with backlog > 7 d makes every DM ~6.5 days late; justify with freshness numbers or hybrid; "chosen by the owner" needs a link.
6. Mac host is a single point of failure (sleep, OS update, Docker restart, Wi-Fi; cloudflared quick-tunnel URL changes). Named tunnel, no sleep, external uptime probe, re-subscribe runbook.
7. Write-path and capacity figures unbacked; ~8–12 row writes per comment; load-test 700 events/s on target Docker; list subscribed webhook fields.
8. raw_events claim semantics missing (no state/routed_at column, no partial index).
9. Postback can race the greeting commit (run still Running). Define: requeue with delay or lock the run.
10. Button payload trusted: check (run.contact.igsid, run.ig_account_id) == (sender.id, entry.id) or HMAC-sign payload.
11. Repeat commenters get several runs/greetings; add one run per (workflow, contact) or cooldown.
12. 1,000 creators day 1 depends on App Review; state it in the goal or rescope.
13. comment_reply 80/h unsourced.
14. No security subsection: /api workspace scoping (IDOR), token key source/rotation, signed_request verification on deauth/delete.
15. River vs custom jobs schema conflict: adopt River's schema (run_id in args; snooze/unique jobs) or drop River.
### Nits
16. 6.5-day reachability ≈ 117k / 31.2k. 17. RAM vs compose limits ≈ 4 GB with monitoring. 18. Replay semantics for already-sent steps. 19. Follow-gate fallback contradiction; follow-check API and limit_kind missing. 20. In-flight runs when a workflow is paused/unpublished. 21. Index runs(state, expires_at). 22. Dedup key format for postbacks/other fields. 23. Migrations vs restart in seconds.

## B. Structural reviewer (egm-structural)
Verdict: Pass with revisions. 0 blockers, 3 major, 9 nits.

## Major
1. Line 46: "(see 9.9)" points nowhere; limits file is §9.4.
2. §3 sources (lines 50–62) are not full URLs; "…" and "same"; line 62 lacks /docs/. Use full https:// links.
3. Line 287: "Chosen by the owner" attributes a rejection without a link (Alternatives Rule). "Reaches the same number" is not a rejection reason.

## Nits
1. Unnumbered H3s at lines 25, 36 (make 2.1, 2.2).
2. Heading names differ from standard terms (Problem Statement, Goals & Non-Goals, Risks & Mitigations).
3. Lines 208–210 merge into one paragraph; use a list.
4. Line 122 code fence has no language tag.
5. Line 281: "Chosen: Go." inside the "Rejected because" column.
6. Line 63: "200 DMs per hour" row has no quote or source; split out as a design choice.
7. §8.7: "100 / 2534001" vs commas; code vs subcode columns unclear.
8. §9.1: several routes per cell; "…/publish" elided.
9. Inconsistent rules: follow-gate fallback (line 73 "send or stop" vs line 321 "send the link"); branch placement (line 73 any step vs line 267 step 4).

Coverage note: §11 lacks security risks (webhook signature spoofing, /api auth).

## C. Style reviewer (egm-style)
0 blockers, 12 major, 14 nits.

## Major
1. L99–106: CPU rows sum to 0.6–1.5 vCPU, total says ≤ 1.2. Say "estimated to fit; not measured".
2. L102 vs L89: raw_events 4 GB/day × 14 days ≈ 56 GB > 50 GB disk target. Give steady-state disk total.
3. L52: "the prototype relies on it in practice" overstates; tap-opens-24h is unverified.
4. L63: "safe default pace" unprovable; say "conservative default", unverified vendor figure.
5. L79, L220: comment_reply 80/h has no source; mark as our choice.
6. L79: "when the backlog is large" has no threshold.
7. L90, L298: restart target not measurable; give a number (e.g. < 30 s).
8. L173/L303: "rare" unquantified; API enforcement of one-private-reply assumed, not observed.
9. L282: "SKIP LOCKED handles thousands of jobs/s" unbenchmarked on target pod; narrow broker critique to cross-system transaction.
10. L288: "top competitor complaint" unsourced.
11. L289: "harder for non-technical" subjective; name the use cases 4 steps cover.
12. L297: 2534001 below 750/h unevidenced; cite prototype log or call it suspected.

## Nits
13. L7 "few dozen comments" unmeasured. 14. L46 "All values from Meta" vs row 63. 15. L112 reachable counts use 7 d, system expires at 6.5 d (≈117k / 31.2k). 16. L116 "many accounts" → ≥56/≥209. 17. L85 "≈4 events per comment" estimate. 18. L130 fsync claim unsourced. 19. L281 subjective; ~40 MB unsourced. 20. L285 "Fine for one node". 21. L286 "1–10 ms" estimate. 22. L287 "fairer" subjective. 23. L296 "conservative 100/s" → lower of two documented values. 24. L300 "daily" cap is our choice. 25. L267 vs L73 branch placement. 26. L321 vs L73 follow-gate fallback.

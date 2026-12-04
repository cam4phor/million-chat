# Consolidated Goldfish review: million-chat v2 design

Target: docs/design.md (unchanged during review)
Mode: feature spec, uninterrupted (Stages 5–8). Stage 9 not run: the doc has no implementation-plan section.
Reviewers: zoom-out, inventive catalyst, comprehension, design critic, structural, style, intermediate zoom-out. Failed reviewers: none.
Verdict: **REVISE**. 3 blockers, 14 majors, many nits. The architecture direction (Go, Postgres-only, write-then-200, match by media id, linear 4 steps) was not challenged.

Fix column uses the lighter option chosen in Stage 8 where reviewers disagreed.

## 🔴 Blockers

| # | Issue | Fix |
|---|---|---|
| B1 | Shared per-step queues + "reschedule to next token" break per-account isolation; viral backlog blocks others and causes an O(backlog) update storm (L88, 161, 171, 184, 223). | Add `rate_buckets.next_slot`. At enqueue reserve the account's next slot and set River `ScheduledAt`; snooze on throttle. Gives per-account FIFO and the creator ETA. |
| B2 | Unique `dedup_key` impossible on a day-partitioned table; retries across midnight duplicate; postbacks have no second guard (L150, 156, 169). | Unpartitioned `webhook_dedup(dedup_key pk, seen_at)` pruned at ~48 h; unique (run_id, position) for step jobs. |
| B3 | Disk: raw_events ≈ 56 GB at 14 days > 50 GB target; no retention for runs/run_steps/jobs (L89, 91, 102). | Drop or shrink raw payload after routing; set retention for every table; restate disk total. |

## 🟡 Majors

| # | Issue | Fix |
|---|---|---|
| M1 | River chosen but the design hand-rolls its own jobs table, retries, reschedule (L151, 184, 281, 318). | Adopt River's schema and APIs; run_id in job args; keep only action kinds, buckets, error mapping. Decide kind vs queue per step. |
| M2 | raw_events also used as a second queue with no state column (L150, 170). | T1 inserts the event and enqueues a `route` River job in the same transaction. |
| M3 | Error mapping too broad: plain code 100 throttles the account; code 4 is app-level; per-message code-10 cases pause accounts; no default (L227–235). | Key on (code, subcode); scopes app / account / limit_kind / run; default = Fail, run scope. Keep it to a short table. |
| M4 | Capacity merges two deployments (L31–33, 85, 269–275). | Keep 1M/one-pod as the stress target; add a small self-host profile; size hosted separately. |
| M5 | limits.yaml doc-scraper is speculative; usage headers do not cover messaging limits (L46, 261–263). | Static limits.yaml with quotes and full URLs; manual check in release checklist. |
| M6 | "Rewrite, not a port" not weighed (L14–21, §10). | Add "evolve the Python prototype" to alternatives with deciding reasons; list what carries over. |
| M7 | Duplicate link: "must fix" (L17) vs "accepted" (L173, 303). | Reword to "narrowed to one Meta call; accepted"; open question: does Meta reject a second private reply? |
| M8 | Follow gate: no API or limit_kind; N retries vs "send anyway" (L73, 321). | Ask once, then send. Name the API call and limit_kind. |
| M9 | Drafts vs live versions undefined; trigger on unversioned row (L74, 145–146, 247). | One versioned record holding trigger + steps; draft = newest unpublished version. |
| M10 | Postback can arrive before the greeting commit; tap on a non-Waiting run undefined (L170–178). | Lock the run row; if not yet Waiting, requeue the route job with a short delay. |
| M11 | Button payload trusted (L178). | Check (run.contact.igsid, run.ig_account_id) = (sender.id, entry.id) before acting. |
| M12 | Repeat commenters get several greetings (L147–158). | One run per (workflow, contact) per reel, unique constraint. |
| M13 | Security gaps: /api workspace scoping, token key source, signed_request on deauth/delete, self-host auth (L91, 144, 241–249). | Two risk rows plus one short security paragraph. |
| M14 | Mac host + tunnel single points of failure vs Meta's 1 h unsubscribe (L90, 123, 130–133, 298). | Named tunnel with fixed hostname; disable sleep; Compose restart + /healthz; external uptime probe; re-subscribe runbook; restart target < 30 s. |

## 🟢 Nits (grouped)

- **Numbers:** CPU rows sum to 0.6–1.5 vCPU (L99–106); reachable at 6.5 d ≈ 117k / 31.2k (L112); RAM vs compose limits ≈ 4 GB with monitoring; "≈ 4 events per comment" undefined; "1–10 ms", "thousands of jobs/s", fsync claim unbacked → label estimates, benchmark during implementation.
- **Sources and wording:** "(see 9.9)" → §9.4 (L46); full https URLs in §3; 80/h and 200/h marked as our choices; "safe" → "conservative"; "relies on it in practice" → "assumed, unverified"; "top competitor complaint" needs a source; "Chosen by the owner" → link the decisions log.
- **Undefined rules:** Waiting expiry when no message was sent (→ 24 h after entering Waiting); why 6.5 days; throttle backoff reset; replay of already-sent steps; in-flight runs when a workflow is paused; dedup key for postbacks; migrations vs fast restart; index on runs(state, expires_at).
- **Simplify:** drop Throttled/Retrying run states (job facts); public reply best-effort (skip and log when no token, no sampler); defer OpenTelemetry; tests use a second account and the Test run screen is a ledger filter; retry budget by expires_at, not count.
- **Structure:** number H3s 2.1/2.2; tag code fences; one route per row in §9.1; split lines 208–210 into a list; align branch placement wording (L73 vs L267).

## Not adopted (with reason)

| Proposal | Reason |
|---|---|
| Per-account dispatcher loop (catalyst B1) | Slot reservation in River does the same with one column. |
| Adaptive pacing up to 750/h (catalyst B2) | Anti-spam behaviour is unevidenced; static 200/h stays the owner's choice. |
| Global circuit breaker (catalyst B3) | Deferred; expires_at-based retry budget covers short outages. |
| In-doubt state and Delivery() enum (catalyst B4) | Deferred until the first outside action ships. |
| Local spool file for ingest (catalyst B5) | Second durability path; 503 + Meta retries suffice. |

## Traceability

| Item | Raised by |
|---|---|
| B1 | catalyst 1 · critic B1 · comprehension 4 · stage 8 A2 |
| B2 | zoom-out M3 · critic B2 |
| B3 | style 2 · zoom-out M3 · critic B3 · catalyst note |
| M1 | zoom-out M1 · critic 15 · comprehension 10 |
| M2 | zoom-out M2 · critic 8 |
| M3 | critic 4 · comprehension 9 · structural nit 7 |
| M4 | zoom-out M4 · style 1 |
| M5 | zoom-out M5 |
| M6 | zoom-out M6 · stage 8 C |
| M7 | comprehension 1 · style 8 · catalyst 4 |
| M8 | comprehension 8 · structural nit 9 · style 26 · critic 19 · zoom-out N6 |
| M9 | comprehension 5 · zoom-out N2 |
| M10 | critic 9 |
| M11 | critic 10 |
| M12 | critic 11 |
| M13 | critic 14 · structural note · stage 8 A9 |
| M14 | critic 6 · style 7 · comprehension 18 |

Stage reports: zoom_out_report.md · comprehension_report.md · critic_report.md · intermediate_zoom_out_report.md (same folder).

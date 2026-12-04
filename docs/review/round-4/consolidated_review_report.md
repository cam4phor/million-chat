# Consolidated Goldfish review, round 4: million-chat v2 design (draft 4)

Target: docs/design.md (unchanged during review)
Reviewers: zoom-out, inventive catalyst, comprehension, design critic, structural, style, stage-8 zoom-out. Failed: none.
Verdict: **REVISE**. 1 blocker (tap token rotated after the button is sent). Three rule sets replace ~6 patches. No §13 decision reopened.

## R1. One send-permission rule, checked at the call (closes critic B1, M1, M2, M5, M7)
- `contacts.window_until` = person's own message + 23 h (DM always; tap only if tap_opens_window). Our greetings and direct-mode taps never set it.
- Step deadline computed: greeting = comment + 6.5 d; Send API step = contacts.window_until. Drop runs.expires_at.
- T4a checks once: deadline in the future, workflow active, contact exists, no pause. Fail → Expired (or requeue if paused); Meta never called. Dispatcher and sweeper use the same expression.
- tap_token created in T4a, carried in the payload, unchanged in T4b; nulled when the run leaves Waiting.
- Greeting marked Uncertain is not replayable until Q2 is answered.

## R2. One "next step" rule (closes critic M3, M6; zoom-out 2; comprehension 2)
On entering Queued: if the next step is the greeting and the window is open → send its content over the Send API (no button), continue as if tapped; direct mode keeps the link inside. Else the step's own bucket. T4a re-applies if the window closed. Public reply independent, best-effort.
advance shrinks to 4 rows: Waiting/Queued → next-step rule; Dispatched/Calling → tap_pending; link sent/Uncertain/Done/expired by unpublish → no change; Failed before link or no run → new attempt / create run (origin dm).

## R3. Contact identity (critic M4, N6)
Upserts everywhere. Tap or picker tap whose igsid belongs to a DM-only contact → merge into the comment contact (move runs; same workflow keeps the further one, other logged "merged"; later window_until wins; delete DM-only row). If Q3 = same ids, collapse to one column.

## Other fixes
4 Dispatcher: rely on River leader for periodic jobs; one query over buckets with due runs (partial index); tx per releasing bucket; skip overlapping tick.
5 Drop `app` row and code-4 escalation; keep usage-header alert.
6 One DM path: count matching active reels; 1 → advance, many → picker.
7 Replace workflow_versions with draft_steps/live_steps; Replay uses the run's copy.
8 Step-worker count config with default; fair share = max(1, workers ÷ accounts with backlog).
9 "fast lane" → "Send API path".
10 Follow check without room → follow-ask branch, not skip.
11 Wording: "estimated to fit"; prototype refusal count or TBD, drop vendor ref; "week 1 of the build"; §10 FIFO row points to §13.
12 runs.comment_id; no River unique jobs; pickers table → HMAC-signed payload (account, igsid, workflow_id, issued_at), checked for account, sender, < 24 h.
13 Optional: answer Q1 with the owner's test before building; build one delivery mode.
Nits: structural and style lists in stage5-7_summaries.md.

## Not adopted
| Proposal | Reason |
|---|---|
| Cache follow status (catalyst 1b) | Goes stale; item 10 keeps intent |
| Conversations API reconcile (catalyst 2) | Unconfirmed behaviour, 2/s; ~1,000 manual replays/day acceptable |
| Dispatcher sharding (catalyst 3b) | No measured bottleneck; partial index only |
| "Beyond reach" state (catalyst 4) | Derived count from place ÷ rate is enough |
| expires_at with margin per run (critic M1 fix) | Replaced by contact-level window |

Stage reports: stage5-7_summaries.md · critic_design.md (same folder).

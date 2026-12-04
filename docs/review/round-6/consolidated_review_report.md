# Consolidated Goldfish review, round 6: million-chat v2 design (draft 6)

Target: docs/design.md (unchanged during review)
Reviewers: zoom-out, inventive catalyst, comprehension, design critic, structural, style, stage-8 zoom-out. Failed: none.
Verdict: **REVISE**. 2 blockers (retried greeting breaks its button; comments during a pause lost). Five root rules fix both blockers and most majors, and remove more machinery than they add.

## Five roots
| # | Rule | Fixes | Verdict |
|---|---|---|---|
| 1 | **A tap proves delivery.** A tap whose run_id and step match the run, from its account and contact, records that step as sent and moves the run on, whatever its state (Queued, Dispatched, Calling, Waiting, Failed-uncertain). From Calling, advance bumps attempt so the late T4b does nothing. Drop tap_token and tap_pending_step. | critic B1, M4, M5, M12 (limits damage); zoom-out M3 | adopt |
| 2 | **Pause is one state.** enqueue(run) sets Held if the workflow is paused, else Queued; used by T2, T4a, T4b, advance. Route matches active or paused workflows. Pause/resume flips Queued↔Held under a workflow lock. Sweeper expires Held past deadline. | critic B2, M3; comprehension M1; zoom-out M2; structural M1; style M4 | adopt |
| 3 | **Retry only where Meta deduplicates.** Private reply: Retry. Every Send API message incl. window-open greeting: Uncertain. Match code -1 + message text until the subcode is known; a miss fails safely and a tap repairs it. | critic M6, M12; comprehension M2; style M2, M5 | adopt |
| 4 | **Periodic jobs run on any replica** (River leader only inserts them, verified). Each periodic job takes pg_try_advisory_xact_lock(kind) and exits if held. | zoom-out M1 | adopt lighter |
| 5 | **Honest outage recovery.** Backfill from last good subscription check − 1 h; store comments.commented_at for the 6.5-day deadline (backfilled comments join the back of the line). App-level unsubscribe and lost taps → §12 and §11 only. | critic M7, M8, M10, M11 | adopt lighter |

## Other decisions
| Item | Verdict |
|---|---|
| Repeat comment after Failed/Expired (before link, not unpublish) → reuse run, point at new comment_id, re-enter first step (critic M9) | adopt lighter |
| Ramp on saturated clean hours: clean_full_hours counter replaces clean_since (catalyst M1) | adopt lighter |
| Route-job retry instead of tap_pending_step (zoom-out M3) | reject: root 1 does more with less |
| Reconcile uncertain sends via Conversations API / echoes (catalyst M2) | reject: <0.1%, Replay, root 1 covers follow asks |
| Targeted tap backfill; smaller window margin (catalyst N3) | reject: 2/s API, heuristic, unmeasured loss |

## Trims
Drop picker HMAC; drop comments.run_id (keep runs.comment_id); derive runs.channel; §3.1 reference rows → evidence file; drop review-history rows in §10.

## Style and structure
Held as the single name; "start low" vs 200/h > 110/h observed; "person ids", "observed 10 of 10"; Send API Uncertain "by analogy"; glossary as §1.1 incl. reel picker, follow gate, rate bucket, step workers; H4 instead of bold pseudo-headings; §12 split resolved/open; ManyChat URLs or drop; one link style; define dispatcher lag; "one app container"; self-host fallback explained or marked open.

## Process change (owner asked "why so much back and forth")
Add a scenarios section (every timeline found in rounds 3–6, each with expected result). Check every fix against it before review; round 7 reviews §8 against the scenarios only.

Stage reports: zoom_out.md · catalyst.md · comprehension_report.md · critic_design.md · critic_structural.md · critic_style.md (same folder).

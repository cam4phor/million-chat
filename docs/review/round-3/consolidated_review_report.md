# Consolidated Goldfish review, round 3: million-chat v2 design (draft v3)

Target: docs/design.md (unchanged during review)
Reviewers: zoom-out, inventive catalyst, comprehension, design critic, structural, style, stage-8 zoom-out. Failed: none.
Verdict: **NOT READY**. 2 blockers (both in parts added in v3), ~14 majors after dedup. One structural change set (P1) closes most of them. No owner decision in §13 is reopened.

## P1. One authority for a step: the `runs` row (closes ~18 findings)
River stays; step jobs become a wake-up signal. Every change is a conditional UPDATE on (state, attempt).
1. New state **Calling**: before the Meta call commit `Dispatched → Calling` (+ call_started_at) and check pause in the same tx; 0 rows → job does nothing. HTTP deadline ~30 s.
2. T4 writes conditional on `state='Calling' AND attempt`; Waiting vs Queued decided in that UPDATE from tap_pending (no lost tap).
3. Sweeper split: Dispatched too long → attempt+1, back to Queued in place (nothing sent). Calling > 2 min → Uncertain (sends) / Retry (reads).
4. Taps and fallback DMs share `advance(run, event)` with one per-state table; sets expires_at = event + 24 h; tap_token rotates on each Wait.
5. One pause representation: `rate_buckets.paused_until` (account-wide row); one backoff function; T4 may write via GREATEST.
6. One dispatcher: pg_try_advisory_lock per tick; one tx per bucket; next_slot advanced by the count actually dispatched.
Closes: design B1, M3–M7, M13, M14, nits 15, 18; zoom-out 1, 2, 4; catalyst 1; comprehension 3, 5, 6, nit 7.

## P2. Blocker: comment id ≠ DM id
Stage 8: make the DM keyword unique per account (checked at publish) so a DM picks one workflow without needing the comment link; unlinked DMs become standalone fallback runs deduped per (workflow, igsid). Reject username lookup (spends profile_read budget). Delete "works either way".
Owner choice needed: unique keyword per account vs a picker reply (see chat).

## P3. Remaining majors (lighter fix)
1 Code 4: throttle account first; app-wide only if X-App-Usage > 80% or k accounts in a window.
2 Isolation: global in-flight cap = worker count; per account min(20, fair share); reword promise to "never blocks another's dispatch".
3 delivery_mode: one global value in limits.yaml.
4 Hosted: N replicas of --role=all; drop role split.
5 Route retry → own comment not "repeat".
6 Follow check best-effort: no profile_read room → send the link.
7 Codes 1/2 on sends → Uncertain; uncertain volume in load-test criteria.
8 Per-entry webhook handling + dead-letter row; still 200.
9 Style wording (estimates, disk, probing, refusal counts, "under 1 h", features).
10 §10 newest-first: trade-off before §13 pointer.

## Nits
Formula/SQL to prose with burst cap 1; snapshot steps on the run; note two dedup tables; ops detail to the Docker guide; links per thread; §3.1 quote column; §5.2 "same"; table intro; goals list; 7 vs 6.5 days; `position` naming; backups; autovacuum settings TBD.

## Not adopted
| Proposal | Reason |
|---|---|
| Echo reconciliation (catalyst 2) | Unconfirmed on Instagram; adds volume; P1 already narrows Uncertain to calls actually in flight |
| Username lookup for DM ids | Spends profile_read budget at fallback rates |
| Drop workflow versions entirely | Snapshot on run covers in-flight; versions kept for publish/draft |
| Build only one delivery mode | Owner chose to test in first deploy; global switch is cheap |

Stage reports: same folder.

# Consolidated Goldfish review, round 5: million-chat v2 design (draft 5)

Target: docs/design.md (unchanged during review)
Reviewers: zoom-out, inventive catalyst, comprehension, design critic, structural, style, stage-8 zoom-out. Failed: none.
Verdict: **REVISE**. 1 blocker (Waiting runs expire before any tap). One per-step table closes it and 5+ majors. Structural pass with nits.

## P1. Per-step model (closes critic B1, M2, M3, M4, M8; comprehension M1, M2, M4; zoom-out M3)
| Step | Channel | Deadline | Waits for tap | No free slot / deadline passed |
|---|---|---|---|---|
| greeting, private reply | private_reply | comment + 6.5 d | button mode yes; direct no | wait in line; then Expire |
| greeting, open window | send_api | window_until | same | reroute to private_reply if comment + 6.5 d ahead, else Expire |
| public reply | comment_reply | due + 60 s | no | Skip |
| follow check | profile_read | due + 5 s | no | substitute follow ask |
| follow ask | send_api | window_until | yes | Expire |
| link | send_api | window_until | no | Expire |
| Waiting (any) | — | button sent + 7 d | — | Expire |
- One `deadline(step, run, contact)` and one `on_deadline` (expire, skip, reroute, substitute), read by dispatcher, T4a, sweeper.
- "No free slot" decided on entering Queued (bucket next_slot > now + grace → skip/substitute immediately).
- Wait leaves the Outcome table: the engine sends a run to Waiting if the step waits for a tap. Direct mode = greeting does not wait.
- advance(run, event): event.step (payload, or run.step for DM/picker if that step waits). 1) event.step ≠ run.step or step doesn't wait → no change. 2) Waiting → Queued for step + 1. 3) Dispatched/Calling on that step → tap_pending = step; T4b uses it only if equal; every T4b clears it. 4) Failed/Expired before link or no run → new attempt at link; else no change.

## Other majors (lighter fix)
2 Settle Q3 (ids) and Q2 (second private reply) on the owner's reels before the build; Q6 cannot be forced, stays Uncertain.
3 Contacts race (only if Q3 = different): T2 takes pg_advisory_xact_lock(account, sender); merge that meets a Calling run stops and retries; open-window needs igsid + window on one row.
4 Drop is_echo messages in T1.
5 Dispatcher handover: lock rate_buckets row FOR UPDATE SKIP LOCKED per bucket tx.
6 Remove the 20 in-flight cap; keep max(1, workers ÷ accounts with backlog). 100/s is the ceiling. Update §5.2.
7 Hourly leader job checks subscribed_apps and resubscribes; one-off comment backfill after resubscribe from each reel's last received_at via T1. No taps/DMs backfill.
8 100/2534001 → Throttle, place kept; assume refused = not delivered. Ramp cut and account pause pointed to from the Outcome table.
Style majors: load test limited to §5.1; "uncertain sends" not "replays"; replace "fairly" with the rule; one term each (pace, greeting); define window and tap early.

## Nits
profile_read 200/h as a limits.yaml value set from Q4 (no second ramp); 750/h column "after ~11 clean days"; picker validity ≤ 23 h, check workflow active; direct-mode uncertain greeting = link uncertain; unpause after token refresh (code 190); `mc replay-dead-letters` for comments; dispatcher index excludes paused/due-later; structural and style nits in their files; altitude, limits.yaml runtime-only, contacts retention 14 d (zoom_out.md).

## Not adopted
| Proposal | Reason |
|---|---|
| Bounded ramp for profile_read (catalyst M2) | New machinery dependent on Q4; follow ask keeps intent |
| Continuous comment polling | One-off backfill after resubscribe covers outages |
| Backfill taps/DMs | Conversations API 2/s |

Stage reports: zoom_out.md · catalyst.md · comprehension_report.md · critic_design.md · critic_structural.md · critic_style.md (same folder).

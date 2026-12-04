# Round 6 · Design critic — REVISE: 2 blockers, 10 major, 4 nits
B1 Retried greeting writes a new tap_token; if the first attempt was delivered (code 1 then "already has a reply"), the person's button carries the old token → every tap rejected, run expires, no link. Keep tap_token across attempts of one step.
B2 Comments during a pause: §8.2 stores them as no_workflow (no active workflow), no run; backfill covers active only → lost. Paused workflows must still create runs (Held).
M3 Runs reach Queued during a pause (T4a, advance, T4b next step); dispatcher doesn't filter workflow status → release/bounce loop burns next_slot and in-flight share. All writes go to Held.
M4 Tap with a valid token on a requeued greeting matches advance row 1 → greeting re-sent as DM. A valid tap proves delivery → next step.
M5 Tap during an uncertain follow ask lost; row 4 repeats follow check/ask. A valid tap on an uncertain step resolves it as sent.
M6 Window-open greeting (Send API) must be Uncertain, not Retry.
M7 Backfill "since last received_at" skips the gap once live webhooks resume. Use the time the drop was detected / last good check.
M8 Backfilled comments: store Meta's comment timestamp; use it for deadline and line order.
M9 Repeat comment after a Failed/Expired run is only logged; reuse advance row 4 for new comments.
M10 Unsubscribe is app-level; per-account subscribed_apps check may not detect or undo it → §12 + risk.
M11 Taps/DMs lost in an outage leave runs Waiting 7 days → risk + ledger/Replay.
M12 "already has a reply" subcode unknown → falls to Fail; allow temporary text match or say how it degrades.
Nits: free-slot check unlocked; Held runs and the sweeper; DM-keyword run vs comment route insert race; in-flight share across buckets during handover.

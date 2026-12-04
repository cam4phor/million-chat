# Round 5 · Design critic — REVISE: 1 blocker, 9 major, 4 nits
B1 Waiting runs expire within a minute: deadline for Waiting = window_until, null before any tap. Same gap for follow check and public reply. Define deadline per state/step; Waiting after greeting = button validity (e.g. comment + 7 d).
M2 T4a "deadline passed → Expired" vs "window closed → next-step rule": open-window greeting should fall back to private reply within 7 d. Pick one, apply in T4a, dispatcher, sweeper.
M3 tap_pending never cleared on Next → later Wait (follow ask) skipped. Clear in every T4b outcome or bind to a step.
M4 DM keyword on a run Queued/Dispatched for the link skips the link. advance must only pass a step that is waiting for a tap (compare run.step).
M5 Open-window greeting needs igsid + window on the same contact; first-time commenter who DMed earlier sits on a separate DM contact. Require both; note Q3 dependency.
M6 Route jobs race per person (tap + DM in one batch): unique igsid violation, duplicate contacts; merge moves runs mid-call → sent message without ledger row. Lock contacts in fixed order, skip mid-call runs, retry on unique violation.
M7 Message echoes (is_echo) not filtered → our own or creator's messages set the window or trigger DM keyword. Drop echoes in T1/T2.
M8 Best-effort public reply / follow check can't happen with pull dispatch; slow buckets block later steps. Skip rule: not released within N s of due → skip.
M9 Run outcome on greeting refusal unstated; assumption "refusal = not delivered".
M10 Leader handover → two dispatchers; FOR UPDATE on rate_buckets row per bucket tx.
Nits: picker validity 24 h vs 23 h window, nonce, workflow active check; dispatcher rescans paused/expired/due-later rows; direct-mode uncertain greeting = link uncertain; unpause after code 190.

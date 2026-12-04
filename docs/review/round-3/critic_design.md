# Round 3 · Stage 7 · Design critic — NOT READY: 2 blockers, 12 major, 5 nits
B1 Stale step job sends after sweeper marked uncertain (clock starts at dispatch); late T4 can overwrite Failed. Fix: check state+attempt under lock before calling; conditional T4 writes; started_at; HTTP deadline << 5 min.
B2 DM fallback fails when comment ids ≠ DM ids (fallback users never tapped). Fix: link ids (e.g. username lookup) or make goal 6 depend on Q3.
M3 tap_pending race with T4 commit → lost tap. FOR UPDATE / CAS; define clearing.
M4 Taps not tied to a step (one token, no position) → double-tap / old button accepted. Position in payload or rotate token per step.
M5 Concurrent dispatchers possible (periodic job ≠ mutex) → doubled pace. Lock bucket row / advisory lock; tx per bucket; advance next_slot by actual count.
M6 "Only dispatcher writes rate_buckets" vs T4 throttles; two paused_until columns.
M7 In-flight sends continue after refusal; re-check pause before calling.
M8 Route retry marks comment "repeat" of itself; JobCompleteTx or own-run no-op.
M9 Isolation: 1,000 × 20 in flight ≫ workers; global budget with fair shares; code 4 app-wide.
M10 Follow checks at 200/h vs greetings up to 750/h → backlog, expiries. Tie paces.
M11 Codes 1/2 "nothing sent" unbacked; uncertain rate × 1M = manual replays not estimated.
M12 One bad entry 503s whole batch → unsubscribe risk. Per-entry handling + dead letter.
M13 DM fallback transitions per state (Expired, Dispatched, Done, Failed) undefined.
M14 Expiry uses contacts.last_user_msg_at but sweeper reads runs.expires_at only.
Nits: 15 unpublish/reset while Dispatched. 16 dispatcher filter expires_at > now. 17 backlog keeps old version. 18 sweeper treats reads as sends. 19 n = 2 after idle.

# Round 4 · Stage 7 · Design critic — NOT READY: 1 blocker, 8 major, 7 nits
B1 tap_token rotated in T4b after the button was sent → every tap fails. Generate/store in T4a with the payload; invalidate on leaving Waiting.
M1 Sends after the 24 h window / 6.5-day cutoff: T4a doesn't check expires_at; margin not applied where the send happens. T4a refuses past expires_at; store expires_at with margin.
M2 Direct mode: taps must not extend expires_at; only real messages do.
M3 Direct mode + open window: skipped greeting carries the link → becomes a Send API message with the greeting content.
M4 Contact merge undefined (DM-only contact vs comment contact) → unique igsid violation, lost tap, duplicate runs. Merge rule in the tap tx.
M5 Pause/unpublish/deletion don't stop Dispatched runs; T4a should check workflow status and contact existence.
M6 advance revives runs expired by unpublish; Uncertain link must count as sent; missing row "Queued after greeting".
M7 Greeting replay after Uncertain may violate one-message rule (Q2); replay expires_at 6.5 d, enforced in T4a.
M8 Advisory lock scope vs per-bucket tx and PgBouncer; River periodic jobs run on leader — rely on that; tick cost 4,000 tx/s, no overrun rule.
Nits: worker count / fair share ≥ 1; runs.comment_id for retried route; DM extends Queued send_api runs too; picker tap checks (account, sender, age); unique jobs on (run_id, attempt) vs re-dispatch after Throttle; contact upsert race; public reply order when greeting skipped.

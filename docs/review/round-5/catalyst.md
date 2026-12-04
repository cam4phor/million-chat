# Round 5 · Inventive catalyst — 2 major, 1 nit
M1 Comments Meta never delivers (outage, unsubscribe) are lost; recovery is manual. (a) leader job checks subscribed_apps per account and resubscribes; (b) comment backfill via Graph list-comments since last received_at through T1 (idempotent on comment_id). Taps/DMs not backfillable (Conversations API 2/s).
M2 profile_read fixed 200/h vs greetings up to 750/h → gate mostly stops checking. Bounded ramp for profile_read, cut on throttle codes, capped by usage header; depends on Q4.
N3 dead_letters never re-ingested → `mc replay-dead-letters` (comments, or messaging < 48 h).

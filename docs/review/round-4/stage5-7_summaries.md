# Round 4 · stages 5–7 (design critic pending)
## Structural — pass, 1 major
M: L413 newest-first attributes rejection to owner without link → drop attribution. Nits: ManyChat URLs; sweeper single-run mechanism missing (L155); L409 ref → §7; L24 goals before defined; §9.9 placement; §3.2 under "Platform constraints"; §12 heading qualifier; diagram alignment; §3.1 notes column.
## Style — 0 blockers, 4 major
M1 "fast lane" undefined. M2 "designed to fit" vs "estimated". M3 200/h start rests on unquantified logs; drop vendor ref. M4 "week 1" of what. Nits: "viral" undefined; "pod" vs host; duplicate estimate caveat; "repeat fans"; double negative L332; L405 sentence; L419 name code 368; "actually"; goal 3 wording; L114 sum; tie "never block" to load test.
## Comprehension — 0 blockers, 4 major
1 Replay reads run copy or live version? 2 Open-window rule vs public reply and direct mode. 3 step-worker count and fair share undefined. 4 "fast lane" undefined. Nits: "straight on if tap_pending"; read vs send call list; follow gate → steps/run_steps; sweeper single-run; app row rate; igsid/mid; fallback follow gate in direct mode; Meta process links.
## Catalyst — 2 major, 2 nits
1 Follow gate skipped under load defeats intent → take follow-ask branch (no read) and cache positive follow status. 2 Uncertain reconcile via Conversations API (2/s) for ~1,000/day; depends on private replies visible there. 3 dispatcher work per tick: partial index on backlog buckets; shard later. 4 mark "beyond reach" runs early; drive fallback prompt from that count.
## Zoom out — approve with changes, 4 major
1 Drop `app` row and code-4 escalation (messaging limits per account); keep usage alert. 2 Skip-greeting rule written twice (routing + advance) with different expires_at → one rule. 3 DM routing step 1 redundant → one path (matching reels: 1 → direct, many → picker). 4 Versions table redundant with run snapshot → draft/live columns. Nits: pickers → signed payload; §3.1 unused limits as reference; code-level SQL; build one delivery mode first; self-host Q5 fallback.

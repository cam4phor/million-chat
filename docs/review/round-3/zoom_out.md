# Round 3 · Stage 5 · Zoom out — pass with major revisions: 0 blockers, 5 major, 4 nits
1 MAJOR Two queues hold step work (runs.Dispatched + river_job); River only a worker pool; job can wait > 5 min, be marked uncertain, then still send (double send). Pick one owner: workers claim Dispatched runs from `runs` with SKIP LOCKED (River for route + periodic), or the reverse.
2 MAJOR DM fallback is a second post-greeting path. Treat a matching DM as a tap: same transition, greeting steps Skip; settles Done/Expired cases.
3 MAJOR delivery_mode per account is speculative; it is a Meta behaviour. One global setting in limits.yaml, or build the proven mode only.
4 MAJOR Pause/backoff state in 3 places + two doubling ladders. One pause representation; one backoff function with per-class values.
5 MAJOR Role split unneeded: 2 replicas of --role=all give same availability; one deployment shape.
Nits: 6 versions → snapshot steps on run. 7 SQL/formula detail in §8.6. 8 two dedup tables: note reason. 9 ops detail (memory caps, caffeinate) to Docker guide.
Not raised: owner scope decisions.

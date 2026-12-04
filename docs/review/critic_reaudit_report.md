# Stage 7 re-audit · design critic (egm-design) — Verdict: REVISE
Fixed: B2, B3, M1, M2, M4–M7, M9–M12, M14. Partly: B1, M3, M8, M13.
New: N1 BLOCKER reserved slots never released (next_slot ~208 days ahead for 1M at 200/h). N2 MAJOR throttle/retry/pause bunch or bypass pacing. N3 MAJOR no store for app-wide throttle (code 4). N4 MAJOR replay vs uniqueness and 7-day rule. N5 MAJOR follow-gate branch does not fit position model. N6 MAJOR self-host tunnel exposes /api, login, /metrics.
Nits: codes 1/2 should retry; "5xx" is HTTP status; tap on ended run should drop at once; contacts retention; < 30 s restart vs Postgres recovery.

## Resolution (applied to design.md, not re-checked: re-audit cap of 1 reached)
N1 → §8.6 rules 2 and 6 (no slot past expires_at; give slots back). N2 → rules 3–5 (throttle shifts the whole schedule; retry takes a new slot; resume re-slots in order). N3 → rate_buckets scope = account or app; rule 7. N4 → replay = new attempt, unique (run_id, position, sub, attempt); private reply blocked after 7 days. N5 → branch counts as one step with sub-steps a/b. N6 → tunnel routes only /webhook and /meta/*; UI, /api, /metrics on localhost; login throttling. Nits → codes 1, 2 retry; HTTP 5xx row; ended-run taps dropped; contacts 30-day retention; restart target scoped to app container.

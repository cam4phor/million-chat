# Consolidated Goldfish review, round 2: million-chat v2 design

Target: docs/design.md (v2 + re-audit fixes, unchanged during review)
Reviewers: zoom-out, inventive catalyst, comprehension, design critic, structural, style, stage-8 zoom-out. Failed: none.
Verdict: **REVISE**. 0 document blockers (round 1: 3). ~70 raw findings collapse to 1 sequencing blocker, 3 owner decisions, 7 majors, grouped nits.

## Owner decisions (decide first)
| # | Decision | Stage-8 recommendation |
|---|---|---|
| S1 | v1 scope: self-host only (one edition) vs both editions | Self-host v1; keep workspace_id seam; capacity tables to appendix; measurable goal 6 (N comments/s for one reel on a Mac) |
| S2 | DM-keyword trigger ("DM me LINK") to lift viral reach above 3–12% | Defer; one sentence in §10/§11; trigger stays jsonb; revisit if Q1 fails |
| S3 | Slow pace ramp toward 750/h | Reject for v1; delete "ramp new accounts slowly" |

## Blocker (sequencing)
| B1 | Q1 (does a tap open the 24 h window?) and comment from.id vs messaging sender.id are unverified; Wait/postback/branch machinery depends on them | Test on the owner's reels before the LLD of Wait/postback. If Q1 fails: link in the greeting, and Wait, sub-steps, snooze, late taps, IGSID check all go |

## Majors
| # | Issue (sources) | Lighter fix |
|---|---|---|
| M1 | Enqueue-time slot reservation: 7 rules, writes river_job directly, hot-row lock, retry/backoff, give-back holes, app-wide bunching (ZO 2, Cat 3, D-M3–M8, Style M8) | Pull at dispatch: runs wait in `runs` (account, state, created_at); one global periodic River job feeds each unpaused bucket FIFO with SKIP LOCKED; throttle/pause = `paused_until`; retry = `not_before`; ETA estimate |
| M2 | Worker-pool isolation (D-M9) | Drop per-account send_api bucket: follow-ups ≤ greetings ≤ 750/h, so 100/s is unreachable; keep 100/s as error throttle only |
| M3 | Ledger has no place for repeat/unmatched comments; 3 inserts per webhook; dedup churn (ZO 5, D-M11, D-M16, Comp 1) | One `comments` table keyed by comment_id (payload 3 days, outcome, run_id) replaces webhook_dedup for comments and raw_events; postback dedup by current_step check |
| M4 | Timeout/5xx retry can resend a link (D-M1, Style M7) | Non-idempotent send on 5xx/timeout → Fail "delivery uncertain", no auto retry; Replay available; reword durability line |
| M5 | River's own retry/rescue bypasses pacing (D-M2) | Step jobs MaxAttempts=1; Outcome owns retries; sweeper clears stuck runs |
| M6 | Config gaps (D-M10, D-M14, D-M12) | Reserved ingest DB pool + statement timeout; code 368 → pause account + alert; "one run per commenter per 14 days" |
| M7 | Reader clarity (Comp 2–4) | "Trigger + actions 1–3" everywhere; one worked example; drop visible Running state |

## Nits (grouped)
- Fix: §9.6 → §9.7; "Meta's 200/h" → "our 200/h"; introduce server.py; "today" → "in v1"; "public-reply token" → slot; review IDs out of body (link report once); 36 h retry row in §3.1; profile_read in §3.2; link creatorflow, riverqueue, ManyChat threads; "plus auth and OAuth routes"; Python premise → single static binary; altitude details to LLD.
- Defer: Grafana profile, key rotation. Keep Replay.
- Smaller critic nits carried to LLD: test reset for second account, expires_at after tap, pause/unpublish of Waiting runs, deletion status URL, subscribed_apps on connect, token refresh job, code 32, CSRF, reconnect from another workspace.

## Not adopted
| Proposal | Reason |
|---|---|
| Spool file fallback (Cat 4) | Meta retries for an hour; 503 covers a Postgres outage |
| Per-account worker caps (D-M9) | M2 makes them unnecessary |
| Partition webhook_dedup (D-M16) | M3 removes the table |
| General branch mechanism (ZO nit 3) | Follow gate is one action with internal state |
| Conversations API reconcile (Cat 6) | 2/s cannot keep up with a backlog |
| Freshness-limited FIFO (Cat 3) | FIFO decided in §13 |

Stage reports: zoom_out.md · catalyst.md · comprehension_report.md · critic_design.md · critic_structural.md · critic_style.md (same folder).

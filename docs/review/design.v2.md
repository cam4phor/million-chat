# million-chat v2: design

Status: draft v2, revised after the Goldfish review of 4 Dec 2026 (see `review/consolidated_review_report.md`) · no code yet

## 1. Problem statement

Creators post Instagram reels and ask viewers to comment a keyword ("comment LINK"). Each commenter should then get a DM with what was promised (a link, a file, a booking page). Answering by hand stops working once comments arrive faster than a person can reply.

The prototype (`reels/million-chat`, commit `3eeef61`) does this for one reel of one account. It is Python on one Mac:

- `webhook_receiver.py` checks the HMAC and appends each webhook to `events.jsonl`.
- `hook_worker.py` reads the file and sends greetings (a private reply with a button), public replies, and links after a follow check.

Weak points of the prototype, and what v2 does about each:

| # | Weak point | v2 |
|---|---|---|
| 1 | The receiver answers 200 before it writes the event (`webhook_receiver.py:65–72`). | Fixed: write, then 200 (§8.1). |
| 2 | A link can be sent twice if the worker crashes after sending but before saving (`hook_worker.py:301`). | Narrowed to one Meta call; accepted (§8.1). |
| 3 | Rate limits are recognised from error text (`hook_worker.py:69`). | Fixed: error code and subcode (§8.7). |
| 4 | One reel, one account, hard-coded in launchd arguments. | Fixed: any reel, any connected account (§4.1). |

Weak points 1–3 are small patches to the prototype. Goals 1–8 below are what require a rewrite (§10).

## 2. Goals and non-goals

### 2.1 Goals

1. Comment-to-DM automation for **any reel of any connected Instagram professional account**.
2. **Two reels never mix**, including two reels of the same account that use the same keyword.
3. One sign-in can own **1–n Instagram accounts**.
4. A workflow has **up to 4 steps**: step 1 is the trigger; steps 2–4 are **generic actions** (today: public reply, private reply with button, follow check, send link; later: calendar link, payment link, outside webhooks).
5. **Stress target:** 1,000,000 comments in one day across up to 1,000 accounts, on **one pod with 2 vCPU and 4 GB RAM**. Serving 1,000 creators requires the hosted edition and Meta App Review (§9.6); self-host does not.
6. **Self-host profile:** a few accounts on a Mac in Docker, absorbing one viral reel.
7. Open source with a Docker guide, plus a paid hosted edition.
8. Creators can see what happened to every comment (the comment ledger).

### 2.2 Non-goals (v1)

- Following other accounts. The Instagram API has no follow endpoint; unofficial automation breaks Instagram's terms.
- Sending money to commenters (regulated). Payment *links* are in scope later.
- Platforms other than Instagram.
- AI-written replies.
- A drag-and-drop canvas builder.
- Distributed tracing (OpenTelemetry); the ledger and logs cover v1.

## 3. Platform constraints

### 3.1 Meta's published limits

Read on 4 Dec 2026. Each row is copied into `limits.yaml` (§9.4).

| Limit | Exact wording | Source |
|---|---|---|
| Private replies | "750 calls per hour per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Private reply rules | "Only one message can be sent to the commenter"; "within 7 days of the comment" | https://developers.facebook.com/docs/instagram-platform/private-replies |
| Follow-ups | "only … if the recipient responds, and must be sent within 24 hours of the response" | https://developers.facebook.com/docs/instagram-platform/private-replies |
| Send API (text, links) | "100 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Send API (other page) | "300 calls per second per Instagram Professional account" | https://developers.facebook.com/documentation/business-messaging/messenger-platform/overview/rate-limiting |
| Send API (audio, video) | "10 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Conversations API | "2 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| App budget | "Calls within one hour = 200 * Number of Users" (app access token calls; not messaging) | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Instagram calls budget | "Calls within 24 hours = 4800 * Number of Impressions"; "excluding messaging" | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Usage headers | `total_time`: "The length of time the request takes to process" (our calls to Graph API) | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Webhook response | "200 OK HTTPS response within 5 or less seconds" | https://developers.facebook.com/docs/messenger-platform/webhooks |
| Webhook failure | "continues to fail for 1 hour … your app will be unsubscribed" | https://developers.facebook.com/docs/messenger-platform/webhooks |
| Webhook delivery | batches "with a maximum of 1000 updates"; "Your server should handle deduplication" | https://developers.facebook.com/docs/graph-api/webhooks/getting-started |
| Inbox volume | "more than 72,000 messages, new messages are not displayed" (no time window given) | https://developers.facebook.com/documentation/business-messaging/messenger-platform/overview/rate-limiting |

Conflicts we resolve: Send API 100 vs 300 per second → we use the lower value, 100. Webhook retries for 36 h (generic page) vs unsubscribe after 1 h of failures (messaging page) → we design for the 1 h rule.

Consequence: **delivery speed is set per Instagram account by Meta, not by our hardware.** Quiet accounts cannot lend capacity to a viral one.

### 3.2 Our own choices (not Meta limits)

| Setting | Value | Why |
|---|---|---|
| Private-reply pace | 200/h per account, configurable up to 750/h | A pacing figure used by vendors (for example creatorflow.so); not in Meta's docs. Chosen as a conservative default (§13). |
| Public-reply pace | 80/h per account | Our anti-spam pace; no Meta figure exists. |
| Inbox volume guard | alert at 60,000 messages per account per day | Meta gives no window for its 72,000 figure; "per day" is our choice. |

## 4. Requirements

### 4.1 Functional

1. **Accounts.** Hosted: Google sign-in creates a user and a workspace (the billing unit). Self-host: one admin login set at install. A workspace connects 1–n Instagram professional accounts (Instagram Login). Each account has its own token, limits and pause state.
2. **Reel picker.** A thumbnail grid of the account's reels with date, caption excerpt and media-id suffix. One workflow per reel.
3. **Workflow.** Trigger: a comment on *this* reel, with keywords (whole word, case-insensitive) or any comment. Then up to 3 action steps. A step may contain one branch, and the branch counts as one step. Today only the follow gate branches. Its sub-steps are recorded as a and b: follows → (a) send link; otherwise → (a) ask once to follow, Wait, then (b) send the link on the next tap whatever the answer. The follow gate is optional.
4. **Versions.** A workflow has numbered versions. The draft is the newest unpublished version. Publishing makes it live; runs already started finish on their own version.
5. **Repeat commenters.** One run per commenter per workflow. Further comments from the same person are recorded in the ledger as "repeat" and get no greeting.
6. **Testing.** The creator tests on their own reels, commenting from a second Instagram account (the account's own comments are ignored, §8.2). The Test run screen is the ledger filtered to that commenter, with the keyword shown.
7. **Ledger.** For each comment: received → matched → queued (with ETA) → each step sent, skipped or failed (Meta error in plain words) → done or expired. **Replay** re-runs only failed or expired steps as a new attempt (attempt + 1) at a new slot, and moves the run back to Queued. It never re-sends a step marked sent. A private reply cannot be replayed after comment time + 7 days (Meta's limit); the button is disabled.
8. **Queue view.** Backlog per reel, expected wait, pace used, token expiry, webhook status.
9. **Backlog order.** First in, first out per account (§13).
10. **Public replies are best-effort.** If the account has no public-reply token when the step runs, the step is skipped and logged "skipped (rate)"; the run continues.
11. **Pause and unpublish.** Pausing a workflow stops new runs and holds queued steps until resumed. Unpublishing cancels queued steps; their runs end as Expired.

### 4.2 Non-functional

| Need | Target |
|---|---|
| Volume (stress) | 1M comments/day; peak 40% in 2 h with 3× bursts ≈ 170 comments/s. Subscribed fields: `comments` and `messaging_postbacks` only, so ≈ 1–2 webhook events per comment (estimate) ≈ 350 events/s at peak. |
| Webhook answer | 200 within 5 s, after the event is durable; target p99 < 100 ms (to be measured) |
| Durability | No accepted webhook is lost. No step is lost. A step may repeat only if the process dies between Meta's answer and our commit. |
| Isolation | One account's errors, pauses or backlog never delay another account's due steps. |
| Pod | 2 vCPU, 4 GB RAM, 50 GB disk |
| Restart | App container serving again within 30 s (Postgres crash recovery can take longer); alert within 2 min of failed webhooks, long before Meta's 1 h cut-off |
| Security | §9.5 |
| Retention | dedup keys 48 h; raw events 3 days; completed jobs 1 day; runs and ledger 14 days; contacts with no run for 30 days (configurable) |

## 5. Capacity

All figures are estimates to be confirmed by a load test on the target Docker setup during implementation.

### 5.1 Our side, stress target

| Part | CPU at peak | RAM | Disk (steady state) |
|---|---|---|---|
| Ingest: HMAC (~1 µs/KB) + JSON + 3 inserts | 0.1–0.3 vCPU | 30–80 MB | — |
| Route and step workers, ~150–500 HTTPS calls in flight (≈ 200 calls/s × 0.3–2 s latency) | 0.1–0.3 | 50–150 MB | — |
| Postgres 17 (shared_buffers 1 GB), ~8–12 row writes per comment | 0.3–0.8 | 1.2–1.8 GB | runs + ledger ≈ 1 GB/day × 14 = 14 GB |
| raw_events (~1.5M × ~1 KB per day) | low | — | ≈ 1.5 GB/day × 3 = 4.5 GB |
| webhook_dedup, River jobs, WAL, indexes | — | — | ≈ 5 GB |
| OS + page cache | — | ~1 GB | — |
| **Total** | **0.5–1.4 of 2 vCPU** | **2.3–3 GB of 4** (+0.4 GB if monitoring is on) | **≈ 24 GB of 50** |

Verdict: **estimated to fit; not measured.**

### 5.2 Meta's side

Greetings expire at 6.5 days (§8.5), so reach is computed over 156 h.

| Case | At 750/h (Meta cap) | At 200/h (default) |
|---|---|---|
| 1 account gets all 1M | ≈ 117k reachable (12%) | ≈ 31.2k reachable (3%) |
| 1,000 accounts × 1,000 each | all sent in 1.3 h | all sent in 5 h |
| Accounts needed to send 1M in 24 h | ≥ 56 | ≥ 209 |

Verdict: the 1M target holds only when comments are spread over **at least 56 accounts (at 750/h) or 209 (at 200/h)**. A single viral account queues for days, is served first in, first out, and its unsent greetings expire. The creator sees the backlog and wait time.

### 5.3 Self-host profile

A few accounts, one viral reel at a time. Peak load is the comment rate of that reel; Meta's 200/h per account sets the sending rate. Same containers as §6, Postgres `shared_buffers` 256 MB.

## 6. Proposed architecture

One Go binary (`mc`) with roles, one Postgres, in Docker Compose.

```text
Commenter → Meta webhooks → cloudflared (named tunnel) → [ingest] → Postgres ← [route workers]
                                                                       ↑  ↓
                                              Builder UI → [web]     [step workers] → Graph API → Commenter
```

| Container | Image and settings |
|---|---|
| postgres | postgres:17 on a named volume; `restart: unless-stopped`; healthcheck; mem 2 GB |
| app | `mc --role=all`; `restart: unless-stopped`; healthcheck on `/healthz`; mem 512 MB |
| migrate | `mc migrate`, one-shot, runs before app starts |
| cloudflared | **named** tunnel with a fixed hostname (a quick tunnel changes URL on restart). Routes only `/webhook` and `/meta/*` to the internet. |
| prometheus, grafana | optional compose profile, ~400 MB |

On a Mac host: disable sleep (`caffeinate` or system setting), and add an outside uptime probe on `/healthz` that alerts within 2 minutes. A runbook covers re-subscribing the webhook if Meta unsubscribes the app.

Hosted edition: roles run separately; ≥ 2 ingest replicas behind a load balancer; managed Postgres with a standby.

## 7. Data model

The job queue is **River** (riverqueue.com), a Go library that stores jobs in its own Postgres table (`river_job`) and provides transactional insert, per-queue worker pools, scheduled jobs, snooze, retries and unique jobs. We do not define our own jobs table.

| Table | Key columns | Purpose |
|---|---|---|
| users | id, google_sub (uk, nullable), email (uk), password_hash (self-host admin) | sign-in |
| workspaces | id, owner_id → users | billing unit (hosted) |
| ig_accounts | id, workspace_id, ig_user_id (uk), token_enc, token_expires_at, status | one row per connected account |
| workflows | id, ig_account_id, media_id, live_version_id, status (active, paused, unpublished) | one row per reel; **unique (ig_account_id, media_id)** |
| workflow_versions | id, workflow_id, version, trigger (jsonb), steps (jsonb, 1–3 actions), published_at | draft = newest row with published_at null |
| contacts | id, ig_account_id, igsid, username, last_user_msg_at; unique (ig_account_id, igsid) | a commenter per account |
| runs | id, workflow_id, workflow_version_id, contact_id, comment_id, state, current_step, context (jsonb), expires_at, waiting_since | **unique (workflow_id, contact_id)**; unique comment_id; index (state, expires_at) |
| run_steps | run_id, position, sub (a, b, …), attempt, state (sent, skipped, failed), meta_error_code, meta_error_subcode, done_at | the ledger; unique (run_id, position, sub, attempt) |
| webhook_dedup | dedup_key (pk), seen_at | not partitioned; rows older than 48 h deleted hourly |
| raw_events | id, ig_user_id, field, payload, received_at | partitioned by day; dropped after 3 days |
| rate_buckets | (scope, limit_kind) pk, interval, next_slot, paused_until, backoff | scope = account id or `app` |
| river_job | River's own schema | job args carry run_id and position |

Dedup keys: comments `c:{entry.id}:{comment_id}`; postbacks `p:{entry.id}:{message.mid}`.

## 8. Processing

### 8.1 Transactions

| Tx | Where | Steps (one commit) |
|---|---|---|
| T1 | ingest, per webhook | verify `X-Hub-Signature-256`; for each change: `INSERT INTO webhook_dedup … ON CONFLICT DO NOTHING`; if new, insert into raw_events and enqueue a `route` job (River insert in the same transaction); commit; answer 200. Duplicates get 200 and nothing else. Postgres error → 503. |
| T2 | `route` job | comment → §8.2 rules, insert run (`ON CONFLICT (workflow_id, contact_id) DO NOTHING` → ledger "repeat"), enqueue the first step job at a reserved slot (§8.6). Postback → §8.2 checks, lock the run row, enqueue the next step. |
| T3 | step job | run the action (calls Meta); write run_steps; apply the Outcome (§8.4): enqueue the next step at a reserved slot, or set the run Waiting, Done or Failed. |

Only the Meta call in T3 is outside the database. If the process dies after Meta answers and before commit, that one step can repeat. Meta allows one private reply per comment, so a repeated greeting is expected to be rejected (unverified, §12); a repeated link DM is possible and accepted. Step jobs are unique per (run_id, position, sub, attempt), so a duplicate postback cannot enqueue a step twice.

### 8.2 Routing rules

- A comment is matched **only** by `entry.id` (the account) and `media.id` (the reel). Never by caption, never by "latest reel".
- Comments by the account itself are ignored.
- A comment on a reel with no active workflow is kept in raw_events and not routed further.
- A postback payload carries `run_id`, `position` and `sub`. Before acting, the router checks that the run's account is `entry.id` and the run's contact is the sender. A mismatch is logged and dropped.
- If the run is Running (the step that sent the button has not committed), the route job snoozes 5 s, up to 6 times, then logs and drops the tap. A tap on a Done, Failed or Expired run is dropped at once.

### 8.3 Queues

Each action is a River **job kind** (`private_reply`, `send_link`, …). Each kind runs in a River queue of the same name with its own worker count, so a burst at one step waits in that queue. A step job finishes by inserting the next step's job in the same transaction. Adding an action type adds a job kind, not infrastructure.

### 8.4 Action contract (sketch)

```go
type Action interface {
    Kind() string                       // River job kind and queue name
    Limit() LimitKind                   // which rate bucket it spends
    Validate(cfg json.RawMessage) error // checked before publish
    Run(ctx context.Context, r *Run, cfg json.RawMessage) Outcome
}
```

| Outcome | Effect |
|---|---|
| Next | write run_steps sent; enqueue next position at a reserved slot |
| Wait | write run_steps sent; run → Waiting |
| Done | run → Done |
| Skip | write run_steps skipped; continue as Next |
| Throttle(d) | shift the bucket's schedule by d (§8.6, rule 3); run stays Queued |
| Retry(d) | re-enqueue at a new slot no earlier than now + backoff (2, 4, 8 … min, capped at 30 min), until the run's expires_at; run stays Queued |
| Fail(code) | write run_steps failed; run → Failed |

### 8.5 Run states

- Main path: Matched → Queued → Running → Waiting → Done.
- A multi-step run returns from Running to Queued for each next step, and from Waiting to Queued on a tap.
- End states: Done, Failed, Expired.
- Expired: the first step not sent by `comment_time + 6.5 days` (half a day of margin for queue lag before Meta's 7-day limit); or Waiting for more than 24 h after `max(waiting_since, contact.last_user_msg_at)`.
- A sweeper job runs every minute using the index on runs (state, expires_at).

### 8.6 Rate limiting and per-account order

One `rate_buckets` row per (scope, limit_kind) holds `interval` (3600 s ÷ rate), `next_slot` and `paused_until`. Scope is an account id, or `app` for limits that cover the whole app (§8.7). Step jobs carry `account_id` in their args, with an index on it for scheduled jobs.

1. **Reserve at enqueue.** One atomic `UPDATE … SET next_slot = greatest(next_slot, now()) + interval RETURNING` reserves a slot, and the job is scheduled at that time. A viral account's jobs sit in the future and never block another account's due jobs. One account's jobs run in slot order (first in, first out). The slot time is the creator's ETA.
2. **No slot past expiry.** If the reserved slot is later than the run's `expires_at`, the reservation is rolled back in the same transaction and the run ends as Expired ("over capacity"). `next_slot` therefore never runs further ahead than the 6.5-day window.
3. **Throttle shifts, not bunches.** A throttle of d sets `paused_until` and adds d to `next_slot` and to the scheduled time of every scheduled job of that bucket, in one UPDATE. Spacing and order stay the same; throttles are minutes apart, so the cost of one UPDATE over the backlog is acceptable. Backoff doubles on each throttle and resets after the first successful call.
4. **Retry takes a new slot** at the back of that account's line, so retries never exceed the rate.
5. **Pause and resume.** Pausing a workflow moves its scheduled jobs out of the schedule (River snooze far ahead). Resuming re-slots them from now in their original order.
6. **Give slots back.** When jobs are cancelled (unpublish, data deletion) or runs expire, `next_slot` is recomputed as max(now, latest remaining scheduled time) for that bucket.
7. Every step job also checks the `app` row before calling Meta.

| limit_kind | Rate | Used by |
|---|---|---|
| private_reply | 200/h default (≤ 750/h) | greeting |
| send_api | 100/s | link, follow ask |
| comment_reply | 80/h, best-effort | public reply |
| profile_read | 200/h (our choice; Meta limit for this call unverified) | follow check: User Profile API field `is_user_follow_business` |

### 8.7 Errors

The outcome comes from `error.code` and `error_subcode`. Message text is only logged.

| Code | Subcode | Outcome | Scope |
|---|---|---|---|
| 4 | any | Throttle 90 s, doubling to 600 s | app (all accounts) |
| 17, 613, 80002 | any | Throttle 90 s, doubling to 600 s | account, that limit_kind |
| 100 | 2534001 | Throttle 15 min, doubling to 60 min | account, private_reply |
| 190 | any | Fail; pause account; alert | account |
| 200 | any | Fail; alert | account |
| 1, 2 | any | Retry (§8.4) | run |
| HTTP 5xx or timeout (no Graph error) | — | Retry (§8.4) | run |
| any other | any | Fail | run |

## 9. Interfaces and operations

### 9.1 HTTP routes

| Route | Role | Does |
|---|---|---|
| `GET /webhook` | ingest | Meta subscription check (hub.challenge) |
| `POST /webhook` | ingest | T1 |
| `POST /meta/deauth` | web | Meta deauthorize callback (§9.5) |
| `POST /meta/delete` | web | Meta data-deletion callback (§9.5) |
| `GET /api/accounts/{id}/reels` | web | reel grid |
| `PUT /api/workflows/{id}` | web | save the draft version |
| `POST /api/workflows/{id}/publish` | web | validate every step; make the draft live |
| `POST /api/workflows/{id}/pause` | web | pause or resume |
| `GET /api/runs?workflow={id}` | web | ledger |
| `POST /api/runs/{id}/replay` | web | re-run failed or expired steps |
| `GET /api/queues` | web | backlog and ETA per account |
| `GET /metrics` | all | Prometheus |
| `GET /healthz` | all | liveness for Compose and the uptime probe |

### 9.2 Packages

`cmd/mc`, `internal/{ingest,router,engine,actions/*,meta,ratelimit,store,web,observe}`.

### 9.3 Observability

- Creator: ledger, queue view, account health.
- Operator: Prometheus metrics, JSON logs with comment id and run id.
- Alerts: webhook 5xx for 2 min; uptime probe failing; oldest due job > 1 h late; token expiring in 7 days; Instagram calls budget usage header > 80%; inbox guard (§3.2).

### 9.4 Limits file

`limits.yaml` holds every value in §3 with its quote, URL and check date. It is checked by hand before each release (release checklist). Messaging limits have no usage header; the error codes in §8.7 are the runtime signal.

### 9.5 Security

- **Webhooks:** every POST is verified with `X-Hub-Signature-256` and the app secret before anything is stored.
- **Exposure (self-host):** the UI, `/api` and `/metrics` listen on localhost only; remote access goes through Cloudflare Access or a VPN. The admin login allows 5 failed tries per 15 minutes per IP.
- **API access:** every `/api` route requires a session. Every query is scoped to the session's workspace; ids from another workspace return 404.
- **Tokens:** encrypted with AES-GCM using a 32-byte key from the `MC_TOKEN_KEY` environment variable; never logged. `mc rotate-key` re-encrypts all tokens with a new key.
- **Meta callbacks:** `/meta/deauth` and `/meta/delete` verify Meta's `signed_request` with the app secret. Deauthorize pauses the account and deletes its token. Data deletion removes that person's contacts, runs, ledger rows and raw events, and cancels their queued jobs.

### 9.6 Builder UI

Screens: Reels grid · Workflow editor (reel pinned in the header, steps numbered 1–4, the branch shown inside the step that has it, phone preview) · Review & publish · Ledger (with the Test run filter) · Settings.

### 9.7 Editions

| | Open source | Hosted (paid) |
|---|---|---|
| Runs | Docker Compose, `--role=all` | split roles, ≥ 2 ingest, managed Postgres + standby |
| Sign-in | one admin login | Google |
| Meta app | the creator's own app; standard access with themselves in an app role (unconfirmed, §12) | one app with Advanced Access through App Review and Business Verification |
| Price | free | flat, not per contact |

### 9.8 Upgrades

Migrations are expand-then-contract (add columns and tables first; remove old ones in a later release) and avoid long table locks. `migrate` runs before the new app starts; ingest keeps answering during the switch.

### 9.9 What carries over from the prototype

- The Meta call shapes in `server.py`: private reply with a postback button, DM with a button, the follow check, and the usage-header logging.
- The backoff values (90 s → 600 s; 15 → 60 min on 2534001).
- Observed, not verified: a button tap appears to let the follow-up DMs through (§12, question 1).

## 10. Alternatives considered

| Option | Rejected because |
|---|---|
| Evolve the Python prototype | Fixes 1–3 are small, but goals 1–8 (many accounts, UI, ledger, versions, per-account scheduling) rewrite most of it anyway. Go gives one static binary for self-hosters and River's transactional job queue; Python would need Celery or RQ plus Redis for the same. |
| Rust | The workload waits on the network and on Meta, so Rust's lower memory (estimate: tens of MB) does not change the pod size. No Postgres job queue in Rust matches River. |
| Redis or Kafka for queues | Handing a step from Postgres to a second system cannot be one transaction, so a step can be lost or repeated between them. Adds 300 MB–1 GB RAM (estimate). Needed job rate ≈ 700 jobs/s at peak; to be benchmarked on Postgres during implementation. |
| A table per step queue | Schema migration for every new action; hand-off spans tables. |
| SQLite (WAL) | Works for a single writer process; the hosted edition runs several processes, so two storage backends would follow. |
| Answer 200 before writing | Loses events on a crash (prototype weak point 1). |
| Newest-first backlog | Serves the freshest comments, but those nearest the 7-day limit expire unsent. First in, first out serves them first; the decision is recorded in §13. |
| Matching by caption or "latest reel" | Wrong-post firing is a common competitor complaint (for example community.manychat.com threads 6503 and 3542). |
| Node canvas builder | The goal-4 use cases (reply, greet, follow gate, link; later calendar or payment link) fit 4 linear steps. |
| Pooling limits across accounts | Meta's messaging limits are per account (§3.1). |
| Per-account dispatcher loop | Slot reservation in §8.6 gives the same isolation with one column and no extra process. |
| Adaptive pacing up to 750/h | Meta's anti-spam behaviour is not documented; probing risks the creator's account. Static 200/h stays (§13). |

## 11. Risks and mitigations

| Risk | Mitigation |
|---|---|
| Meta's numbers change or contradict | `limits.yaml` with quotes and URLs, checked each release; lower value where pages disagree |
| Refusals (code 100 / 2534001) below 750/h, seen in the prototype | 200/h default; per-account throttle; ramp new accounts slowly |
| Host down for ~1 h → Meta unsubscribes the app | write-then-200; Compose restart and healthcheck; restart < 30 s; named tunnel; no sleep; uptime probe alerting in 2 min; re-subscribe runbook; hosted: 2+ ingest replicas |
| Viral account backlog longer than 7 days | per-account slots; first in, first out; expiry at 6.5 days; creator sees backlog and ETA |
| 72k-message inbox cap | inbox guard alert (§3.2) |
| Tap may not open the 24 h window | test on the owner's reels before launch; if it does not, put the link in the greeting |
| Token expiry (60-day tokens) | refresh job; alert 7 days ahead; pause account on 190 |
| Repeated link after a crash | accepted; recorded in the ledger |
| Cross-workspace data access | session-scoped queries; 404 on foreign ids (§9.5) |
| Forged webhooks or callbacks | signature and signed_request checks (§9.5) |
| Personal data | retention limits (§4.2); deletion callback (§9.5); encrypted tokens |
| App Review delays the hosted edition | start App Review early; self-host works without it |
| Capacity estimates wrong | load test at the stress target on the target Docker setup before launch |

## 12. Open questions

1. Does a button tap (postback) count as "the recipient responds" for the 24-hour window? Test on the owner's reels.
2. Does Meta reject a second private reply to the same comment, or deliver it?
3. Which Meta limit applies to the follow check (`is_user_follow_business`)?
4. Can a self-hoster connect their own account with standard access only?
5. Hosted pricing tiers.
6. Which outside action comes first: calendar link or payment link?

## 13. Decisions log

| Date | Decision |
|---|---|
| 4 Dec 2026 | Go; Postgres 17; River for jobs |
| 4 Dec 2026 | Default private-reply pace 200/h per account |
| 4 Dec 2026 | Backlog first in, first out |
| 4 Dec 2026 | Follow gate optional; ask once, then send the link (review fix M8) |
| 4 Dec 2026 | Send API planned at 100/s |
| 4 Dec 2026 | Steps are generic actions; max 4 per workflow |
| 4 Dec 2026 | Tests run on the owner's own reels, commenting from a second account |
| 4 Dec 2026 | Goldfish review applied: blockers B1–B3, majors M1–M14 |
| 4 Dec 2026 | Re-audit fixes applied: slot expiry and give-back, throttle shift, app-wide bucket, replay attempts, branch sub-steps, self-host exposure. Re-audit cap reached; not re-checked. |

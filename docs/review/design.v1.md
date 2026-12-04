# million-chat v2: design

Status: draft for review · 4 Dec 2026 · no code yet

## 1. Problem

Creators post Instagram reels and ask viewers to comment a keyword ("comment LINK"). Each commenter should then get a DM with what was promised (a link, a file, a booking page). Doing this by hand does not scale past a few dozen comments.

The prototype (`reels/million-chat`, commit `3eeef61`) does this for one reel of one account. It is Python on one Mac:

- `webhook_receiver.py` checks the HMAC and appends each webhook to `events.jsonl`.
- `hook_worker.py` reads the file and sends greetings (private reply + button), public replies, and links after a follow check.

Known weak points of the prototype that v2 must fix:

1. The receiver answers 200 before it writes the event, so an event can be lost (`webhook_receiver.py:65–72`).
2. A link can be sent twice if the worker crashes after sending but before saving (`hook_worker.py:301`).
3. Rate limits are recognised from error text, not codes (`hook_worker.py:69`).
4. One reel, one account, hard-coded in launchd arguments.

v2 is a rewrite, not a port.

## 2. Goals and non-goals

### Goals

1. Comment-to-DM automation for **any reel of any connected Instagram professional account**.
2. **Two reels never mix**, including two reels of the same account that use the same keyword.
3. One Google sign-in can own **1–n Instagram accounts**.
4. A workflow has **up to 4 steps**. Step 1 is a trigger. Steps 2–4 are **generic actions** (today: public reply, private reply with button, follow check, send link; later: calendar link, payment link, outside webhooks).
5. Handle **1,000,000 comments on day 1** across **up to 1,000 creators**.
6. Run on **one pod with 2 vCPU and 4 GB RAM** in Docker on a Mac. Production later.
7. Open source with a Docker guide for self-hosting, plus a paid hosted edition.
8. Creators can see what happened to every comment (the comment ledger).

### Non-goals (v1)

- Following other accounts. The Instagram API has no follow endpoint; unofficial automation breaks Instagram's terms.
- Sending money to commenters (regulated). Payment *links* are in scope later.
- Platforms other than Instagram.
- AI-written replies.
- A drag-and-drop canvas builder.

## 3. Platform constraints (Meta)

All values read from Meta developer docs on 4 Dec 2026. Every value lives in `limits.yaml` with its quote, URL and check date (see 9.9).

| Limit | Exact wording | Source | Note |
|---|---|---|---|
| Private replies | "750 calls per hour per Instagram professional account" | developers.facebook.com/docs/instagram-platform/overview | Per account. Not pooled. |
| Private reply rules | "Only one message can be sent to the commenter"; "within 7 days of the comment" | …/docs/instagram-platform/private-replies | |
| Follow-ups | "only … if the recipient responds, and must be sent within 24 hours of the response" | same | Whether a button tap counts as a response is **not stated**; the prototype relies on it in practice. |
| Send API (text, links) | "100 calls per second per Instagram professional account" | …/docs/instagram-platform/overview | Messenger rate-limiting page says 300. **We use 100.** |
| Send API (audio, video) | "10 calls per second" | same | |
| Conversations API | "2 calls per second per Instagram professional account" | same | |
| App budget | "Calls within one hour = 200 * Number of Users" | …/docs/graph-api/overview/rate-limiting | App-token Graph calls only. Pooled across the app. **Not** used by messaging. |
| Instagram calls budget | "Calls within 24 hours = 4800 * Number of Impressions"; "excluding messaging" | same | Comment replies and profile reads use this. |
| Usage headers | `call_count`, `total_cputime`, `total_time` ("the length of time the request takes to process") | same | Measure our calls to Graph API. Webhook responses are not counted. |
| Webhook response | "200 OK HTTPS response within 5 or less seconds" | …/docs/messenger-platform/webhooks | |
| Webhook failure | "continues to fail for 1 hour … your app will be unsubscribed" | same | The generic webhooks page says retries for 36 h. **Design for the 1 h rule.** |
| Webhook delivery | at-least-once; batches up to 1,000; "Your server should handle deduplication" | …/docs/graph-api/webhooks/getting-started | No ordering guarantee. |
| Inbox volume | "more than 72,000 messages, new messages are not displayed" | …/messenger-platform/overview/rate-limiting | No time window given. |
| "200 DMs per hour" | not in any Meta page | vendors only | Used as our **safe default pace**, by choice. |

Consequence: **delivery speed is set per Instagram account by Meta, not by our hardware.** Quiet accounts cannot lend capacity to a viral one.

## 4. Requirements

### 4.1 Functional

1. **Accounts.** Google sign-in creates a user and a workspace. A workspace connects 1–n Instagram professional accounts (Instagram Login). Each account has its own token, limits and pause state.
2. **Reel picker.** A thumbnail grid of the account's reels with date, caption excerpt and media-id suffix. One live workflow per reel.
3. **Workflow.** Trigger (comment on *this* reel; keywords, whole-word, case-insensitive, or any comment) plus up to 3 action steps. Branches only inside a step (for example follow gate: follows → link; otherwise → ask, up to N retries, then send or stop). The follow gate is optional.
4. **Versions.** Editing a live workflow creates a new version. Runs in flight finish on the version they started.
5. **Test.** The creator tests on their own reels. A test-run screen shows the keyword and a live event log.
6. **Ledger.** For each comment: received → matched → queued (with ETA) → each step sent or failed (Meta error code in plain words) → done or expired. Replay within the 7-day window.
7. **Queue view.** Backlog per reel, expected wait, pace used, token expiry, webhook status.
8. **Backlog order.** First in, first out.
9. **Public replies** are sampled when the backlog is large (80/h cannot keep up with a viral reel).

### 4.2 Non-functional

| Need | Target |
|---|---|
| Volume | 1M comments/day; peak 40% in 2 h with 3× bursts ≈ 170 comments/s ≈ 700 webhook events/s (≈ 4 events per comment) |
| Webhook answer | 200 within 5 s, after the event is durable; p99 < 100 ms |
| Durability | No accepted webhook is lost. No step is lost. A step may repeat only if the process dies between Meta's answer and our commit. |
| Isolation | One account's errors, pauses or backlog never delay another account. |
| Pod | 2 vCPU, 4 GB RAM, ≥ 50 GB disk |
| Restart | Back to serving in seconds; never down near 1 h (Meta unsubscribes) |
| Privacy | Tokens encrypted at rest; raw events kept 14 days; Meta deauthorize and data-deletion callbacks honoured |

## 5. Capacity

### 5.1 Our side (estimates)

| Part | CPU at peak | RAM | Disk/day |
|---|---|---|---|
| Ingest: HMAC (~1 µs/KB) + JSON + insert | 0.2–0.4 vCPU at 700 req/s | 30–80 MB | — |
| Router + senders, ~150–500 HTTPS calls in flight | 0.1–0.3 | 50–150 MB | — |
| Postgres 17 (shared_buffers 1 GB) | 0.3–0.8 | 1.2–1.8 GB | jobs/runs ~1 GB; WAL recycled |
| raw_events (~4M × ~1 KB) | low | — | ~4 GB raw, kept 14 days |
| OS + page cache | — | ~1 GB | — |
| **Total** | **≤ 1.2 of 2 vCPU** | **2.5–3 GB of 4** | **~5 GB/day before retention** |

Verdict: **compute fits on one pod.**

### 5.2 Meta's side

| Case | At 750/h (Meta cap) | At 200/h (our default) |
|---|---|---|
| 1 account gets all 1M | 1,333 h; only 126k (13%) reachable within 7 days | 5,000 h; 33.6k reachable |
| 1,000 accounts × 1,000 each | 1.3 h | 5 h |
| Accounts needed to clear 1M in 24 h | ≥ 56 | ≥ 209 |

Verdict: **"1M on day 1" holds only when spread across many accounts.** For a single viral account the system queues for days, serves FIFO, and expires greetings at 6.5 days. The creator sees the backlog and wait time.

## 6. Proposed architecture

One Go binary (`mc`) with roles, one Postgres, in Docker Compose.

```
Commenter → Meta webhooks → cloudflared → [ingest] → Postgres ← [router]
                                                         ↑   ↓
                                   Builder UI → [web]   [sender] → Graph API → Commenter
```

| Container | Image | Limits |
|---|---|---|
| postgres | postgres:17, named volume (bind mounts on Docker Desktop make fsync slow) | mem 2 GB |
| app | `mc --role=all` | mem 512 MB |
| migrate | `mc migrate` (one-shot) | — |
| cloudflared | public HTTPS URL for `/webhook` | — |
| grafana, prometheus | optional compose profile | ~400 MB |

Self-host runs `--role=all`. The hosted edition runs roles separately: ≥ 2 ingest replicas behind a load balancer, router and senders as needed, managed Postgres with a standby.

## 7. Data model

| Table | Key columns | Purpose |
|---|---|---|
| users | id, google_sub (uk), email (uk) | sign-in |
| workspaces | id, owner_id → users | billing unit |
| ig_accounts | id, workspace_id, ig_user_id (uk), token_enc, token_expires_at, status | one row per connected Instagram account |
| workflows | id, ig_account_id, media_id, status, version, trigger (jsonb) | one rule per reel |
| workflow_steps | workflow_id, version, position (1–4), action, config (jsonb) | steps of one version |
| contacts | id, ig_account_id, igsid, username, follow_asks, last_user_msg_at | a commenter per account; drives the 24 h window |
| runs | id, workflow_id, workflow_version, contact_id, comment_id (uk), state, current_step, context (jsonb), expires_at | one commenter moving through a workflow |
| run_steps | run_id, position, state, attempts, meta_error_code, done_at | the ledger |
| raw_events | id, dedup_key (uk), ig_user_id, payload, received_at | partitioned by day |
| jobs | id, queue, state, run_at, attempts, run_id, args | one table; `queue` names the step's queue (River) |
| rate_buckets | (ig_account_id, limit_kind) pk, tokens, refilled_at, paused_until | one counter per account and Meta limit |

Safety constraints:

1. `raw_events.dedup_key` unique. Key = entry id + field + comment id or message mid.
2. `workflows (ig_account_id, media_id)` unique **where status = 'live'**. One live rule per reel.
3. `runs.comment_id` unique. One run, so one greeting, per comment.
4. `rate_buckets (ig_account_id, limit_kind)` primary key.

Index: `jobs (queue, state, run_at)`.

## 8. Processing

### 8.1 Three kinds of transaction

| Tx | Role | Steps (one commit) |
|---|---|---|
| T1 | ingest | verify `X-Hub-Signature-256`; insert raw_event `ON CONFLICT (dedup_key) DO NOTHING`; commit; answer 200. Postgres down → 503. |
| T2 | router | claim event (`FOR UPDATE SKIP LOCKED`); comment → find live workflow by (account, media_id), match keywords, insert run, enqueue step 2; postback → read ids from payload, load run, enqueue next step; mark event done. |
| T3 | sender | claim job from its queue; take a token from the account bucket (else reschedule to next token); call Meta; write run_steps; apply outcome (enqueue next job or set run state). |

Only the Meta call in T3 is outside the database. If the process dies after Meta answers and before commit, that step can repeat. Meta's one-private-reply rule blocks a second greeting; a repeated link DM is possible but rare and accepted.

### 8.2 Routing rules

- A comment is matched **only** by (ig_account_id from `entry.id`, `media.id` from the payload). Never by caption, never by "latest reel".
- A button payload carries `run_id`, `workflow_id`, `media_id`. A tap finds its run by id.
- Comments by the account itself are ignored.
- A comment on a reel with no live workflow is stored and dropped from routing.

### 8.3 Queues

There is one `jobs` table. Each step's queue is the set of rows with its `queue` value (`private_reply`, `send_link`, …). Each queue has its own worker count and depth metric. A worker finishes its job and enqueues the next step's job in the same transaction. Adding a step type adds a queue name, not infrastructure.

### 8.4 Action contract (sketch)

```go
type Action interface {
    Kind() string                      // queue name, e.g. "send_link"
    Limit() LimitKind                  // which Meta limit it spends
    Validate(cfg json.RawMessage) error // checked before go-live
    Run(ctx context.Context, r *Run, cfg json.RawMessage) Outcome
}
```

| Outcome | Run goes to |
|---|---|
| Next | Queued at the next position |
| Wait | Waiting (tap or outside event) |
| Done | Done |
| Throttle(d) | Throttled → Queued; pauses the account bucket |
| Retry(d) | Retrying → Queued (2, 4, 8 min) |
| Fail(code) | Failed |

### 8.5 Run states

Main path: Matched → Queued → Running → Waiting → Done.
Side: Throttled, Retrying (both return to Queued), Failed, Expired.
Expired: greeting not sent by `comment_time + 6.5 days`, or Waiting longer than 24 h after the commenter's last message. A sweeper runs every minute.

### 8.6 Rate limiting

Token bucket per (account, limit_kind), refilled and taken in one atomic `UPDATE … RETURNING`.

| limit_kind | Rate | Burst |
|---|---|---|
| private_reply | 200/h default (configurable, cap 750/h) | 10 |
| send_api | 100/s | 20 |
| comment_reply | 80/h | 1 |
| graph_read | slow down when usage header > 80% | — |

An empty bucket reschedules the job to the next token time; workers never spin.

### 8.7 Errors

Outcome is chosen from `error.code` / `error_subcode`; message text is only logged.

| Code | Outcome | Scope |
|---|---|---|
| 4, 17, 613, 80002 | Throttle 90 s, doubling to 600 s | account bucket |
| 100 / 2534001 | Throttle 15 min, doubling to 60 min | account greetings |
| 190 | Fail, pause account, alert | account |
| 10, 200 | Fail, alert | account |
| 5xx, timeout | Retry 2, 4, 8 min, then Fail | run |

## 9. Interfaces and operations

### 9.1 HTTP

| Route | Role | Does |
|---|---|---|
| GET /webhook | ingest | subscription check |
| POST /webhook | ingest | T1 |
| POST /meta/deauth, /meta/delete | web | Meta callbacks |
| GET /api/accounts/{id}/reels | web | reel grid |
| PUT /api/workflows/{id}, POST …/publish | web | save draft; validate; go live as new version |
| GET /api/runs?workflow= | web | ledger |
| GET /api/queues, /metrics, /healthz | web, all | depth, Prometheus, liveness |

### 9.2 Packages

`cmd/mc`, `internal/{ingest,router,engine,actions/*,meta,ratelimit,store,web,observe}`.

### 9.3 Observability

- Creator: ledger, queue view, account health.
- Operator: Prometheus metrics, JSON logs, OpenTelemetry traces keyed by comment id.
- Alerts: webhook 5xx for 2 min; oldest job > 1 h; token expiring in 7 days; usage header > 80%.

### 9.4 Limits file

`limits.yaml`: each limit with value, exact quote, URL, check date. A monthly job fetches the Meta pages, diffs the quoted sentences, and opens an issue on change. At runtime, usage headers override the file downward.

### 9.5 Builder UI

Screens: Reels grid · Workflow editor (reel pinned in header, 4 numbered steps, branch shown inside step 4, phone preview) · Review & go live · Test run · Activity/ledger · Settings.

### 9.6 Editions

| | Open source | Hosted (paid) |
|---|---|---|
| Runs | Docker Compose, `--role=all` | split roles, ≥ 2 ingest, managed Postgres + standby |
| Meta app | creator's own app; standard access with themselves in an app role (unconfirmed) | one app through App Review (advanced access) and Business Verification |
| Price | free | flat, not per contact |

## 10. Alternatives considered

| Option | Rejected because |
|---|---|
| Rust instead of Go | Workload waits on network and Meta. Rust saves ~40 MB RSS of a 4 GB budget. Go is easier for open-source contributors and has River (Postgres job queue). Chosen: Go. |
| Redis or Kafka for queues | +300 MB–1 GB RAM per broker (estimate); a second store that can lose or repeat jobs; hand-off across two systems is not one transaction. Postgres `SKIP LOCKED` handles thousands of jobs/s. |
| A broker per step | Same as above, multiplied by steps. Per-step queues as job kinds give the same buffering and per-step worker pools. |
| A table per queue | Schema migration for every new step; the hand-off spans tables. Partition the jobs table by queue later if one queue gets hot. |
| SQLite (WAL) | Fine for one node, but the hosted edition needs several processes writing; two storage backends would follow. |
| Answer 200 before writing | Loses events on crash (prototype bug). A write takes 1–10 ms against a 5 s budget. |
| Newest-first backlog | Reaches the same number of people; FIFO is fairer and serves comments nearest their 7-day expiry first. Chosen by the owner. |
| Matching by caption or "latest reel" | Wrong-post firing is the top competitor complaint. Match by media id only. |
| Node canvas builder | Harder for non-technical creators; 4 linear steps cover the use cases. |
| Pooling limits across creators | Not possible: Meta's messaging limits are per account. |

## 11. Risks and mitigations

| Risk | Mitigation |
|---|---|
| Meta's numbers change or contradict | `limits.yaml` with monthly diff; usage headers at runtime; conservative 100/s and 200/h |
| Undocumented anti-spam (2534001) below 750/h | default 200/h; ramp new accounts slowly; back off per account |
| Pod down ~1 h → Meta unsubscribes | write-then-200; seconds-long restarts; watchdog; alert on 2 min of 5xx; hosted: 2+ ingest replicas |
| Viral account backlog > 7 days | FIFO + expiry; creator sees backlog and ETA; sample public replies |
| 72k-message inbox cap | per-account daily cap in config; alert near it |
| Tap may not open the 24 h window | verify on the owner's own reels before launch; if not, the link goes in the first private reply |
| Token expiry (60-day long-lived tokens) | refresh job; alert 7 days ahead; pause account on 190 |
| Duplicate link after crash | accepted; rare; logged in ledger |
| Personal data in raw_events | 14-day retention; deletion callbacks; encrypted tokens |
| App Review blocks the hosted edition | start App Review early; self-host path works without it |

## 12. Open questions

1. Does a postback (button tap) count as "the recipient responds" for the 24-hour window? Test on the owner's reels.
2. Can a self-hoster connect their own account with standard access only?
3. Hosted pricing tiers.
4. Which outside action comes first: calendar link or payment link?

## 13. Decisions log

| Date | Decision |
|---|---|
| 4 Dec 2026 | Go; Postgres 17; one jobs table with a queue column; River |
| 4 Dec 2026 | Default private-reply pace 200/h per account |
| 4 Dec 2026 | Backlog FIFO |
| 4 Dec 2026 | Follow gate optional; if the check keeps failing, send the link |
| 4 Dec 2026 | Send API planned at 100/s |
| 4 Dec 2026 | Steps are generic actions; max 4 per workflow |
| 4 Dec 2026 | Tests run on the owner's own reels |

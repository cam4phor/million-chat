# million-chat v2: design

Status: draft v3, 4 Dec 2026 · no code yet · review history: [review/round-2/consolidated_review_report.md](review/round-2/consolidated_review_report.md)

## 1. Problem statement

Creators post Instagram reels and ask viewers to comment a keyword ("comment LINK"). Each commenter should then get a DM with what was promised (a link, a file, a booking page). Answering by hand stops working once comments arrive faster than a person can reply.

The prototype (`reels/million-chat`, commit `3eeef61`) does this for one reel of one account. It is Python on one Mac, in three files:

- `webhook_receiver.py` checks the HMAC and appends each webhook to `events.jsonl`.
- `hook_worker.py` reads the file and sends greetings (a private reply with a button), public replies, and links after a follow check.
- `server.py` holds the Meta API calls both of them use.

Weak points of the prototype, and what v2 does about each:

| # | Weak point | v2 |
|---|---|---|
| 1 | The receiver answers 200 before it writes the event (`webhook_receiver.py:65–72`). | Write, then 200 (§8.1). |
| 2 | A link can be sent twice if the worker crashes after sending but before saving (`hook_worker.py:301`). | A send with an unknown result is never retried automatically; it is shown as "delivery uncertain" (§8.7). |
| 3 | Rate limits are recognised from error text (`hook_worker.py:69`). | Error code and subcode (§8.7). |
| 4 | One reel, one account, hard-coded in launchd arguments. | Any reel, any connected account (§4.1). |

Weak points 1–3 could be patched in place. Goals 1, 3, 4, 5 and 8 (many accounts, a builder UI, a ledger, per-account pacing at a million comments a day) need a new structure (§10).

## 2. Goals and non-goals

### 2.1 Goals

1. Comment-to-DM automation for **any reel of any connected Instagram professional account**.
2. **Two reels never mix**, including two reels of the same account that use the same keyword.
3. One sign-in can own 1–n Instagram accounts.
4. A workflow is a **trigger plus up to 3 actions**. Actions are generic. Planned for the first release: public reply, private reply with button, follow gate, send link. Later: calendar link, payment link, outside webhooks.
5. **Scale:** 1,000,000 comments in one day across up to 1,000 accounts. The whole system must also fit on **one pod with 2 vCPU and 4 GB RAM** (§5).
6. **Reach for one viral account:** serve as many commenters as Meta allows, by raising the greeting pace safely (§8.6) and by offering a DM fallback (§8.2).
7. Two editions from day one: open source with a Docker guide, and a paid hosted edition (§9.7).
8. Creators can see what happened to every comment (the ledger).

### 2.2 Non-goals for the first release

- Following other accounts. The Instagram API has no follow endpoint; unofficial automation breaks Instagram's terms.
- Sending money to commenters (regulated). Payment *links* are in scope later.
- Platforms other than Instagram.
- AI-written replies.
- A drag-and-drop canvas builder.
- Distributed tracing (OpenTelemetry). The ledger and logs cover the first release.

## 3. Platform constraints

### 3.1 Meta's published limits

Read on 4 Dec 2026. Each row is copied into `limits.yaml` (§9.4).

| Limit | Exact wording | Source |
|---|---|---|
| Private replies | "750 calls per hour per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Private reply rules | "Only one message can be sent to the commenter"; "within 7 days of the comment" | https://developers.facebook.com/docs/instagram-platform/private-replies |
| Follow-ups | "only … if the recipient responds, and must be sent within 24 hours of the response" | https://developers.facebook.com/docs/instagram-platform/private-replies |
| Send API (text, links), Instagram page | "100 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Send API, Messenger rate-limit page | "300 calls per second per Instagram Professional account" | https://developers.facebook.com/documentation/business-messaging/messenger-platform/overview/rate-limiting |
| Send API (audio, video) | "10 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Conversations API | "2 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| App budget | "Calls within one hour = 200 * Number of Users" (app access token calls; not messaging) | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Instagram calls budget | "Calls within 24 hours = 4800 * Number of Impressions"; "excluding messaging" | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Usage headers | `X-App-Usage` / `X-Business-Use-Case-Usage` with `call_count`, `total_cputime`, `total_time` (our calls to Graph API) | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Webhook response | "200 OK HTTPS response within 5 or less seconds" | https://developers.facebook.com/docs/messenger-platform/webhooks |
| Webhook failure (messaging) | "continues to fail for 1 hour … your app will be unsubscribed" | https://developers.facebook.com/docs/messenger-platform/webhooks |
| Webhook retries (generic) | failed deliveries are retried for up to 36 hours | https://developers.facebook.com/docs/graph-api/webhooks/getting-started |
| Webhook delivery | batches "with a maximum of 1000 updates"; "Your server should handle deduplication" | https://developers.facebook.com/docs/graph-api/webhooks/getting-started |
| Inbox volume | "more than 72,000 messages, new messages are not displayed" (no time window given) | https://developers.facebook.com/documentation/business-messaging/messenger-platform/overview/rate-limiting |

Where pages disagree we use the stricter value: Send API 100/s, not 300/s; the 1 h unsubscribe rule, not the 36 h retries.

Consequence: **delivery speed is set per Instagram account by Meta, not by our hardware.** Quiet accounts cannot lend capacity to a viral one.

### 3.2 Our own choices (not Meta limits)

| Setting | Value | Why |
|---|---|---|
| Greeting pace, start | 200/h per account | The prototype saw refusals (code 100, subcode 2534001) below 750/h. 200/h is also a figure vendors use (for example https://creatorflow.so). |
| Greeting pace, ramp | +50/h per clean day, up to the account's ceiling (default 750/h); halve and hold 24 h on a refusal (§8.6) | Reach more commenters without guessing Meta's spam threshold |
| Public-reply pace | 80/h per account | Our anti-spam pace; none found in Meta's docs (read 4 Dec 2026) |
| Follow-check pace | 200/h per account | Meta's limit for this call is not documented (§12) |
| Sends in flight per account | 20 | Keeps one viral account from filling the shared workers (§8.6) |
| Inbox volume guard | alert at 60,000 messages per account per day | Meta gives no window for its 72,000 figure |

## 4. Requirements

### 4.1 Functional

1. **Accounts.** Hosted: Google sign-in creates a user and a workspace (the billing unit). Self-host: one admin login set at install. A workspace connects 1–n Instagram professional accounts through Instagram Login. On connect we subscribe the account to webhooks (`subscribed_apps`). An account belongs to one workspace; connecting it from another workspace requires disconnecting it first.
2. **Reel picker.** A thumbnail grid of the account's reels with date, caption excerpt and media-id suffix. One workflow per reel.
3. **Workflow.** Trigger: a comment on *this* reel, with keywords (whole word, case-insensitive) or any comment. Then actions 1–3. Optional **DM keyword** (for example "LINK") for the fallback in item 12.
4. **Delivery modes.** Set per account from the first-deploy test (§12, question 1):
   - **Button mode:** the greeting has a button; a tap allows follow-up DMs; the follow gate and the link come after the tap.
   - **Direct mode:** the link is inside the greeting; no follow gate. Used if a tap does not allow follow-ups.
5. **Follow gate** (button mode, optional). One action: if the commenter follows → send the link. If not → ask once to follow; on the next tap, send the link whatever the answer.
6. **Versions.** A workflow has numbered versions. The draft is the newest unpublished version. Publishing makes it live; runs already started finish on their own version.
7. **Repeat commenters.** One run per commenter per workflow within 14 days. Further comments are shown in the ledger as "repeat".
8. **Testing.** The creator tests on their own reels from a second Instagram account (the account's own comments are ignored). The Test run screen is the ledger filtered to that commenter. A "reset test commenter" button deletes that commenter's run so the test can be repeated.
9. **Ledger.** Every comment, including repeats and comments on reels with no workflow: received → matched → queued (position and estimated wait) → each action sent, skipped, failed or delivery uncertain (Meta error in plain words, §8.7) → done or expired. **Replay** re-runs failed, uncertain or expired actions as a new attempt; it never re-sends an action marked sent. A greeting cannot be replayed after comment time + 7 days.
10. **Queue view.** Per account: backlog, estimated wait, current greeting pace and ceiling, sends in the last hour, token expiry, webhook status.
11. **Backlog order.** First in, first out per account (§13).
12. **DM fallback.** When a reel's backlog is longer than Meta's 7-day window, the queue view tells the creator and suggests pinning a comment such as "Didn't get the link? DM me LINK". A DM with the workflow's DM keyword is answered on the Send API inside the 24 h window the DM opens (§8.2).
13. **Public replies are best-effort.** If the public-reply pace has no room when the action is due, the action is skipped and logged "skipped (pace)"; the run continues.
14. **Pause and unpublish.** Pausing a workflow holds its queued runs; they keep their place in line. Unpublishing expires its queued and waiting runs.

### 4.2 Non-functional

| Need | Target |
|---|---|
| Volume | 1M comments/day; peak 40% in 2 h with 3× bursts ≈ 170 comments/s. Webhook fields: `comments`, `messaging_postbacks`, `messages`. Estimate ≈ 400 events/s at peak including taps and fallback DMs. |
| Webhook answer | 200 within 5 s, after the event is durable; target p99 < 100 ms (to be measured). Ingest has its own reserved database connections and a 2 s statement timeout. |
| Durability | No accepted webhook is lost. No queued run is lost. Taps can be dropped by the checks in §8.2; runs can expire (§8.5). |
| Delivery | A send is never repeated automatically when its result is unknown (§8.7). |
| Isolation | One account's errors, pauses or backlog never delay another account's due actions (§8.6). |
| Pod | 2 vCPU, 4 GB RAM, 50 GB disk for the whole system (§5.1) |
| Availability | App container serving again within 30 s of a crash (Postgres recovery can take longer). Alert within 2 min of failing webhooks; Meta unsubscribes after 1 h. |
| Security | §9.5 |
| Retention | comment payloads 3 days; comments, runs and ledger 14 days; messaging dedup keys 48 h; finished jobs 1 day; contacts 30 days after their last run (all configurable) |

## 5. Capacity

All figures are estimates. A load test at 1M comments/day on one 2 vCPU / 4 GB pod (Docker on Linux and Docker Desktop on Mac) confirms them before launch. Its pass criteria include webhook p99, dispatcher lag, autovacuum keeping up and WAL volume.

### 5.1 Our side, one pod

| Part | CPU at peak | RAM | Disk (steady state) |
|---|---|---|---|
| Ingest: HMAC + JSON + 1–2 inserts per event | 0.1–0.3 vCPU | 30–80 MB | — |
| Dispatcher + step workers. Meta calls ≈ 200/s (greetings across active accounts + taps + fallback DMs); × 0.3–2 s latency ≈ 60–400 in flight | 0.1–0.3 | 50–150 MB | — |
| Postgres 17 (shared_buffers 1 GB), ~6–10 row writes per comment, autovacuum tuned for `runs` and `river_job` | 0.3–0.8 | 1.2–1.8 GB | comments + runs + ledger ≈ 1.5 GB/day × 14 ≈ 21 GB |
| WAL, River jobs, indexes, dedup | — | — | ≈ 5 GB (to be measured) |
| OS + page cache | — | ~1 GB | — |
| **Total** | **0.5–1.4 of 2 vCPU** | **2.3–3 GB of 4** (+0.4 GB with monitoring) | **≈ 26 GB of 50** |

### 5.2 Meta's side

Greetings must be sent within 7 days; we stop at 6.5 days (156 h) to leave margin.

| Case | At 200/h (start) | At 750/h (ramp ceiling) |
|---|---|---|
| 1 account gets all 1M, greetings only | ≈ 31.2k reached (3%) | ≈ 117k reached (12%) |
| Same, plus DM fallback | + every commenter who DMs the keyword, ≈ 10–60 sends/s with 20 in flight | same |
| 1,000 accounts × 1,000 each | all sent in 5 h | all sent in 1.3 h |
| Accounts needed to greet 1M in 24 h | ≥ 209 | ≥ 56 |

The DM fallback is the only path past ≈ 117k for one account. Its reach depends on how many commenters DM, which we cannot predict. The 72,000-message inbox display limit applies (§3.2 guard).

### 5.3 Editions on top of the same numbers

- **Self-host:** one pod, `--role=all`, the creator's own accounts. Postgres `shared_buffers` 256 MB is enough for a few accounts.
- **Hosted:** the same binary with roles split for availability, not capacity: ≥ 2 ingest replicas, managed Postgres with a standby. The 1M/day load fits the one-pod budget above; the extra replicas cover crashes and deploys.

## 6. Proposed architecture

One Go binary (`mc`) with roles, one Postgres, in Docker Compose. Roles: `ingest` (webhooks), `worker` (route jobs, dispatcher, step jobs), `web` (UI and API), or `all`.

```text
Commenter → Meta webhooks → cloudflared → [ingest] → Postgres ← [worker: route → dispatcher → steps] → Graph API → Commenter
                                                         ↑
                                       Creator → [web: builder, ledger, queue view]
```

| Container | Image and settings |
|---|---|
| postgres | postgres:17 on a named volume; `restart: unless-stopped`; healthcheck; mem 2 GB |
| app | `mc --role=all`; `restart: unless-stopped`; healthcheck on `/healthz`; mem 512 MB |
| migrate | `mc migrate`, one-shot, runs before app starts |
| cloudflared | named tunnel with a fixed hostname. Exposes only `/webhook` and `/meta/*` to the internet. |
| prometheus, grafana | optional compose profile, ~400 MB |

On a Mac host: disable sleep (`caffeinate`), and add an outside uptime probe on `/healthz` that alerts within 2 minutes. If Meta unsubscribes the app, `mc resubscribe` re-subscribes every connected account.

Hosted: separate `ingest`, `worker` and `web` deployments; ≥ 2 ingest replicas behind a load balancer; managed Postgres with a standby; secrets from the platform's secret manager.

## 7. Data model

The job queue is **River** (https://riverqueue.com), a Go library that keeps jobs in its own Postgres table (`river_job`). We use its public API only: transactional insert, queues, periodic jobs. We do not write to `river_job` directly.

| Table | Key columns | Purpose |
|---|---|---|
| users | id, google_sub (uk, nullable), email (uk), password_hash (self-host admin) | sign-in |
| workspaces | id, owner_id → users | billing unit (hosted) |
| ig_accounts | id, workspace_id, ig_user_id (uk), token_enc, token_expires_at, delivery_mode (button, direct), status, paused_until | one row per connected account |
| workflows | id, ig_account_id, media_id, live_version_id, status (active, paused, unpublished) | one row per reel; **unique (ig_account_id, media_id)** |
| workflow_versions | id, workflow_id, version, trigger (jsonb: keywords, dm_keyword), steps (jsonb, 1–3 actions), published_at | draft = newest row with published_at null |
| contacts | id, ig_account_id, comment_user_id, igsid (nullable), username, last_user_msg_at | a commenter per account; unique (ig_account_id, comment_user_id) |
| comments | comment_id (pk), ig_account_id, media_id, contact_id, text, payload (nulled after 3 days), received_at, outcome (matched, repeat, no_workflow, own, no_keyword), run_id | every comment; the ledger's first row |
| runs | id, workflow_id, workflow_version_id, ig_account_id, contact_id, state, position, limit_kind, created_at, due_at, expires_at, waiting_since, tap_token, tap_pending, attempt | the queue of work; unique (workflow_id, contact_id); index (ig_account_id, limit_kind, state, created_at) |
| run_steps | run_id, position, attempt, state (sent, skipped, failed, uncertain), meta_error_code, meta_error_subcode, done_at | the ledger's action rows; unique (run_id, position, attempt) |
| message_dedup | mid (pk), seen_at | taps and DMs only; deleted after 48 h |
| rate_buckets | (scope, limit_kind) pk, rate, ceiling, next_slot, paused_until, backoff, clean_since | scope = account id or `app` |
| river_job | River's own schema | args carry run_id and attempt |

## 8. Processing

### 8.1 Transactions

| Tx | Where | Steps (one commit each) |
|---|---|---|
| T1 | ingest, per webhook | Verify `X-Hub-Signature-256`. Comment: insert into `comments` (`ON CONFLICT DO NOTHING` is the dedup). Tap or DM: insert into `message_dedup`. If new, enqueue a `route` job in the same transaction. Commit, then 200. Duplicates get 200. Postgres error → 503. |
| T2 | `route` job | Comment: apply §8.2, set `comments.outcome`, insert a run in state Queued (`ON CONFLICT (workflow_id, contact_id)` → outcome repeat). Tap or DM: §8.2 checks, then update the run. |
| T3 | dispatcher, every second | Move due runs from Queued to Dispatched within each bucket's pace and insert their step jobs (§8.6). |
| T4 | step job | Call Meta; write `run_steps`; apply the Outcome (§8.4). If `tap_pending` is set when the step finishes, the run goes straight to Queued for the next action. |

Only the Meta call in T4 is outside the database. If the process dies after Meta answers and before commit, the step's result is unknown; the sweeper marks it "delivery uncertain" (§8.5) and nothing is re-sent automatically.

### 8.2 Routing rules

- A comment is matched **only** by `entry.id` (the account) and `media.id` (the reel). Never by caption, never by "latest reel".
- Comments by the account itself are ignored (outcome `own`).
- A comment on a reel with no active workflow is stored with outcome `no_workflow`.
- **Taps.** The button payload carries `run_id` and a random 128-bit `tap_token` stored on the run. The router accepts a tap only if the token matches and the run's account is `entry.id`. The first accepted tap stores `sender.id` as the contact's `igsid`. This works whether or not Meta uses the same id for comments and DMs (§12, question 3). Then:
  - run Waiting → Queued for the next action;
  - run Dispatched (the button step has not committed) → set `tap_pending`;
  - any other state, or a tap for an earlier position → logged and dropped.
- **DM fallback.** A DM to the account updates `contacts.last_user_msg_at`. If its text matches a DM keyword, the router looks up that contact's most recent comment on this account whose workflow is active and uses that keyword. Found → that run skips its greeting and public reply and is queued for its link action on the `send_api` bucket. Not found → logged "no matching comment"; nothing is sent. A keyword alone never selects a reel.

### 8.3 Queues

Each action is a River **job kind** (`private_reply`, `send_link`, …) in a River queue of the same name with its own worker count. Waiting work lives in `runs`, not in River: River only holds jobs the dispatcher has released, so its queues stay short. Adding an action type adds a job kind, not infrastructure.

### 8.4 Action contract (sketch)

```go
type Action interface {
    Kind() string                                          // River job kind and queue name
    Limit() LimitKind                                      // which rate bucket it spends
    Validate(cfg json.RawMessage, mode DeliveryMode) error // checked before publish
    Run(ctx context.Context, r *Run, cfg json.RawMessage) Outcome
}
```

Step jobs run with River `MaxAttempts = 1`; the Outcome decides every retry.

| Outcome | Effect on the run |
|---|---|
| Next | step sent; run → Queued for the next position |
| Wait | step sent; run → Waiting (button mode) |
| Done | run → Done |
| Skip | step skipped; continue as Next |
| Throttle(d) | set the bucket's `paused_until = now + d`; run → Queued with its original place in line |
| Retry | run → Queued with `due_at = now + backoff` (2, 4, 8 … min, capped at 30 min) and its original place in line. Only used when Meta answered with an error, so nothing was sent. |
| Uncertain | step uncertain; run → Failed; the creator may Replay |
| Fail(code) | step failed; run → Failed |

### 8.5 Run states

- Queued → Dispatched → Waiting → Queued → Dispatched → … → Done.
- End states: Done, Failed, Expired.
- Expired:
  - a greeting not sent by comment time + 6.5 days;
  - Waiting for more than 24 h after `max(waiting_since, contact.last_user_msg_at)`;
  - the workflow is unpublished.
- After a tap or DM, `expires_at` becomes tap time + 24 h for the follow-up actions.
- A sweeper runs every minute:
  - expires runs past `expires_at`;
  - marks runs Dispatched for more than 5 minutes as "delivery uncertain" (the worker died mid-call).

### 8.6 Pacing, fairness and per-account order

Runs wait in `runs` (state Queued) in comment order. The **dispatcher** is one River periodic job that runs every second on one worker. On each tick:

1. It skips buckets whose `paused_until` (account or `app`) is in the future, and runs of paused workflows.
2. For each bucket with due runs, it first raises `next_slot` to at least now − one interval, so unused time is never banked into a burst. The number allowed is n = ⌊(now − next_slot) ÷ interval⌋ + 1, where interval = 3600 s ÷ rate.
3. It caps each account at 20 sends in flight (Dispatched runs), so one account cannot fill the shared workers.
4. It selects the next n runs of that account and limit_kind (`state = Queued AND due_at <= now ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT n`), sets them Dispatched, inserts their step jobs, and advances `next_slot` by n intervals.
5. Accounts are visited round-robin, so no account waits behind another.

Effects:
- Isolation and first in, first out per account come from the per-bucket selection.
- Throttle and pause are one `paused_until` write. There is no rescheduling of a backlog.
- The waiting time shown to the creator is an estimate: position in line × interval.
- Only the dispatcher writes `rate_buckets`, so ingest and routing never wait on its rows.

**Greeting ramp** (`private_reply` bucket only):
- Start at 200/h.
- After 24 h with no refusal (`clean_since`), raise by 50/h, up to `ceiling` (a creator setting, default 750/h, never above 750/h).
- On code 100 / subcode 2534001: halve the rate (minimum 100/h), set `paused_until = now + 15 min` (doubling to 60 min on repeats), and hold the rate for 24 h.
- The queue view shows the current rate, the ceiling and the last refusal.

| limit_kind | Rate | Used by |
|---|---|---|
| private_reply | 200/h start, ramp to ceiling ≤ 750/h | greeting |
| send_api | 100/s per account, and 20 in flight | link, follow ask, DM fallback |
| comment_reply | 80/h, best-effort | public reply |
| profile_read | 200/h | follow check: User Profile API field `is_user_follow_business` |

### 8.7 Errors

The outcome comes from `error.code` and `error_subcode`. Message text is only logged. The plain-words text for each code sits next to this table in code and is shown in the ledger.

| Code | Subcode | Outcome | Scope |
|---|---|---|---|
| 4 | any | Throttle 90 s, doubling to 600 s | app. Meta documents code 4 for app-token calls; we treat it as app-wide if seen on messaging. |
| 17, 32, 613, 80002 | any | Throttle 90 s, doubling to 600 s | account, that limit_kind |
| 100 | 2534001 | ramp cut (§8.6) | account, private_reply |
| 368 | any | pause account 24 h; alert | account (Meta's temporary block) |
| 190 | any | Fail; pause account; alert | account |
| 10, 200 | any | Fail; alert | run |
| 551 | any | Fail ("person unavailable") | run |
| 1, 2 | any | Retry | run |
| HTTP 5xx with no Graph error, or timeout | — | Read call (follow check): Retry. Send call: Uncertain. | run |
| any other | any | Fail | run |

## 9. Interfaces and operations

### 9.1 HTTP routes

| Route | Role | Does |
|---|---|---|
| `GET /webhook` | ingest | Meta subscription check (hub.challenge) |
| `POST /webhook` | ingest | T1 |
| `POST /meta/deauth` | web | deauthorize callback (§9.5) |
| `POST /meta/delete` | web | data-deletion callback; returns a status URL and confirmation code |
| `GET /meta/delete/status/{code}` | web | deletion status page that Meta links to |
| `GET /auth/*` | web | Google sign-in (hosted), admin login (self-host), Instagram Login connect and callback |
| `GET /api/accounts`, `GET /api/accounts/{id}/reels` | web | accounts; reel grid |
| `POST /api/workflows`, `PUT /api/workflows/{id}` | web | create; save the draft version |
| `POST /api/workflows/{id}/publish`, `/pause`, `/unpublish` | web | validate and go live; pause or resume; unpublish |
| `GET /api/runs?workflow={id}&contact={id}` | web | ledger; the contact filter is the Test run screen |
| `POST /api/runs/{id}/replay`, `DELETE /api/runs/{id}` | web | replay; reset a test commenter |
| `GET /api/queues` | web | backlog, estimated wait, pace and health per account |
| `GET /metrics`, `GET /healthz` | all | Prometheus; liveness |

### 9.2 Packages

`cmd/mc`, `internal/{ingest,router,dispatch,engine,actions/*,meta,store,web,observe}`.

### 9.3 Observability

- Creator: ledger, queue view, account health.
- Operator: Prometheus metrics, JSON logs with comment id and run id.
- Alerts: webhook 5xx for 2 min; uptime probe failing; dispatcher lag > 10 s; token expiring in 7 days; usage header > 80%; account paused (codes 190, 368); inbox guard.

### 9.4 Limits file

`limits.yaml` holds every value in §3.1 with its quote, URL and check date, and the §3.2 defaults. It is checked by hand before each release. Messaging limits have no usage header; the error codes in §8.7 are the runtime signal.

### 9.5 Security

- **Webhooks:** every POST is verified with `X-Hub-Signature-256` and the app secret before anything is stored.
- **Exposure:** only `/webhook` and `/meta/*` are public. Self-host: the UI, `/api` and `/metrics` listen on localhost; remote access goes through Cloudflare Access or a VPN. The admin login is rate limited.
- **API access:** every `/api` route requires a session cookie (`SameSite=Lax`, plus a CSRF token on writes). Every query is scoped to the session's workspace; ids from another workspace return 404.
- **Tokens:** encrypted with AES-GCM. Self-host: the key comes from the `MC_TOKEN_KEY` environment variable. Hosted: from the platform's secret manager. Tokens are never logged; a refresh job renews them 7 days before expiry.
- **Meta callbacks:** `/meta/deauth` and `/meta/delete` verify Meta's `signed_request`. Deauthorize pauses the account and deletes its token. Data deletion removes that person's contact, comments, runs and ledger rows and expires their queued runs. Backups age out within 14 days.

### 9.6 Builder UI

Screens: Reels grid · Workflow editor (reel pinned in the header, trigger plus actions 1–3, the follow gate shown inside its action, DM keyword field, phone preview) · Review & publish · Ledger (with the Test run filter) · Queue view · Settings.

### 9.7 Editions

| | Open source | Hosted (paid) |
|---|---|---|
| Runs | Docker Compose, `--role=all` | split roles, ≥ 2 ingest, managed Postgres + standby |
| Sign-in | one admin login | Google |
| Meta app | the creator's own app; standard access with themselves in an app role (unconfirmed, §12) | one app with Advanced Access through App Review and Business Verification, started in week 1 |
| Price | free | flat, not per contact |

### 9.8 Upgrades

Migrations are expand-then-contract and avoid long table locks. `migrate` runs before the new app starts; ingest keeps answering during the switch. River's version is pinned and upgraded with its own migrations.

### 9.9 What carries over from the prototype

- The Meta call shapes in `server.py`: private reply with a postback button, DM with a button, the follow check, usage-header logging.
- The backoff values (90 s → 600 s; 15 → 60 min on 2534001).
- Observed, not verified: a button tap seemed to let follow-up DMs through (§12, question 1).

## 10. Alternatives considered

| Option | Rejected because |
|---|---|
| Evolve the Python prototype | Weak points 1–3 are patchable, but many accounts, the UI, the ledger, versions and per-account pacing replace most of it. Postgres-backed queues exist in Python too; Go wins on one static binary for self-hosters and River's maturity. |
| Rust | The work waits on the network and on Meta, so Rust's lower memory does not change the pod size. We found no Rust queue with transactional insert, unique jobs and periodic jobs together. |
| Redis or Kafka for queues | Handing work from Postgres to a second system cannot be one transaction. Adds 300 MB–1 GB RAM (estimate). |
| Reserve a send time per job at enqueue | Our previous design. It needed 7 repair rules (throttle shift, give-back, pause re-slotting) and direct writes to River's table. Pulling due runs at dispatch time needs none of them. |
| A table per action queue | Schema migration for every new action. |
| SQLite (WAL) | Single writer; the hosted edition runs several processes. |
| Answer 200 before writing | Loses events on a crash. |
| Newest-first backlog | First in, first out is the owner's decision (§13); the DM fallback serves late commenters. |
| Matching by caption or "latest reel" | Replies sent for comments on the wrong post are a reported competitor complaint (https://community.manychat.com/, threads 6503 and 3542). |
| Node-based canvas builder | A trigger plus 3 linear actions covers the planned actions. |
| Pooling limits across accounts | Meta's messaging limits are per account. |
| Open-ended adaptive pacing | Probing above refusals risks the creator's account. The bounded ramp in §8.6 cuts back on the first refusal. |
| Retry sends after a timeout | Can send a link twice. Shown as "delivery uncertain" instead. |
| Local spool file for ingest | A second durability path; 503 plus Meta's retries cover a short Postgres outage. |

## 11. Risks and mitigations

| Risk | Mitigation |
|---|---|
| Meta's numbers change or contradict | `limits.yaml` with quotes and URLs, checked each release; stricter value where pages disagree |
| Refusals or a temporary block on a creator's account | start at 200/h; ramp only after clean days; halve on refusal; pause the account on code 368 |
| Host down for ~1 h → Meta unsubscribes the app | write-then-200; restart and healthcheck; named tunnel; no sleep; uptime probe; `mc resubscribe`; hosted: ≥ 2 ingest replicas |
| Hosted: one Meta app for every creator, so one outage unsubscribes all of them | ≥ 2 ingest replicas in separate zones; alert in 2 min; `mc resubscribe` for all accounts |
| Viral backlog longer than 7 days | ramp; DM fallback; first in, first out; the creator sees the backlog and the estimated wait |
| 72k-message inbox display limit | inbox guard alert |
| A tap may not allow follow-ups | direct mode (§4.1, item 4), chosen after the first-deploy test |
| Comment user id ≠ messaging id | the tap token links the contact on the first tap (§8.2) |
| Link sent twice after a timeout or crash | never retried automatically; "delivery uncertain" in the ledger |
| Token expiry (60-day tokens) | refresh job; alert 7 days ahead; pause on code 190 |
| Cross-workspace data access, forged webhooks or callbacks | §9.5 |
| Personal data | retention (§4.2); deletion callback; encrypted tokens |
| App Review delays the hosted edition | start in week 1; self-host works without it |
| Capacity estimates wrong | load test before launch (§5) |

## 12. Open questions (answered in the first deploy, on the owner's reels)

1. Does a button tap count as "the recipient responds" for the 24 h window? Yes → button mode; no → direct mode.
2. Does Meta reject a second private reply to the same comment?
3. Is the commenter's id in the comment webhook the same as `sender.id` in DMs? (The design works either way.)
4. Which Meta limit applies to the follow check (`is_user_follow_business`)?
5. Can a self-hoster connect their own account with standard access only?
6. Hosted pricing tiers.
7. Which outside action comes first: calendar link or payment link?

## 13. Decisions log

| Date | Decision |
|---|---|
| 4 Dec 2026 | Go; Postgres 17; River for jobs |
| 4 Dec 2026 | Backlog first in, first out per account |
| 4 Dec 2026 | Follow gate optional; ask once, then send the link |
| 4 Dec 2026 | Send API planned at 100/s |
| 4 Dec 2026 | Trigger plus up to 3 generic actions |
| 4 Dec 2026 | Tests on the owner's own reels from a second account; open questions answered in the first deploy |
| 4 Dec 2026 | Full scope from the start: both editions, 1M comments/day, 1,000 accounts |
| 4 Dec 2026 | Greeting pace ramps from 200/h to a ceiling of up to 750/h; halves on refusal |
| 4 Dec 2026 | DM fallback ("DM me LINK") in scope |
| 4 Dec 2026 | Pacing by dispatch-time pull, replacing enqueue-time slots |
| 4 Dec 2026 | Button mode and direct mode, chosen per account after the tap test |

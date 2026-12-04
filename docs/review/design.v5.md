# million-chat v2: design

Status: document draft 5, 4 Dec 2026 · no code yet · review history: [review/round-4/consolidated_review_report.md](review/round-4/consolidated_review_report.md)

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
| 2 | A link can be sent twice if the worker crashes after sending but before saving (`hook_worker.py:301`). | A send whose result is unknown is never retried automatically; it is shown as "delivery uncertain" (§8.5). |
| 3 | Rate limits are recognised from error text (`hook_worker.py:69`). | Error code and subcode (§8.7). |
| 4 | One reel, one account, hard-coded in launchd arguments. | Any reel, any connected account (§4.1). |

Weak points 1–3 could be patched in place. Serving any reel of any account, several accounts per sign-in, per-account pacing at a million comments a day, two editions with a builder UI, and a ledger need a new structure (§10).

## 2. Goals and non-goals

### 2.1 Goals

1. Comment-to-DM automation for **any reel of any connected Instagram professional account**.
2. **Two reels never mix**, including two reels of the same account that use the same keyword.
3. One sign-in can own 1–n Instagram accounts.
4. A workflow is a **trigger plus up to 3 actions**. Actions are generic. Planned for the first release: public reply, private reply with button, follow gate, send link. Later: calendar link, payment link, outside webhooks.
5. **Scale:** 1,000,000 comments in one day across up to 1,000 accounts. The whole system is estimated to fit on **one pod with 2 vCPU and 4 GB RAM** (§5, to be confirmed by load test).
6. **Reach for one high-volume account:** greet up to 750 commenters per hour per account, backing off on the first refusal (§8.6), and serve the rest over the Send API path (§8.2).
7. Two editions from day one: open source with a Docker guide, and a paid hosted edition, both with the builder UI (§9.7).
8. Creators can see what happened to every comment (the ledger).

### 2.2 Non-goals for the first release

- Following other accounts. The Instagram API has no follow endpoint; unofficial automation breaks Instagram's terms.
- Sending money to commenters (regulated). Payment *links* are in scope later.
- Platforms other than Instagram.
- AI-written replies.
- A drag-and-drop canvas builder.
- Distributed tracing (OpenTelemetry). The ledger and logs cover the first release.

## 3. Platform limits and our defaults

### 3.1 Meta's published limits

Read on 4 Dec 2026. Text in quotes is Meta's wording; text without quotes is our summary. Rows marked *enforced* drive a bucket or a rule and are copied into `limits.yaml` (§9.4); the others are reference.

| Limit | Wording | Source |
|---|---|---|
| Private replies *(enforced)* | "750 calls per hour per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Private reply rules *(enforced)* | "Only one message can be sent to the commenter"; "within 7 days of the comment" | https://developers.facebook.com/docs/instagram-platform/private-replies |
| Follow-ups *(enforced)* | "only … if the recipient responds, and must be sent within 24 hours of the response" | https://developers.facebook.com/docs/instagram-platform/private-replies |
| Send API (text, links), Instagram page *(enforced)* | "100 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Send API, Messenger rate-limit page | "300 calls per second per Instagram Professional account" | https://developers.facebook.com/documentation/business-messaging/messenger-platform/overview/rate-limiting |
| Send API (audio, video) | "10 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Conversations API | "2 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| App budget | "Calls within one hour = 200 * Number of Users"; applies to app access token calls, not messaging | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Instagram calls budget | "Calls within 24 hours = 4800 * Number of Impressions"; "excluding messaging" | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Usage headers | `X-App-Usage` and `X-Business-Use-Case-Usage` report `call_count`, `total_cputime`, `total_time` for our Graph calls | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Webhook response *(enforced)* | "200 OK HTTPS response within 5 or less seconds" | https://developers.facebook.com/docs/messenger-platform/webhooks |
| Webhook failure (messaging) *(enforced)* | "continues to fail for 1 hour … your app will be unsubscribed" | https://developers.facebook.com/docs/messenger-platform/webhooks |
| Webhook retries (generic) | failed deliveries are retried for up to 36 hours | https://developers.facebook.com/docs/graph-api/webhooks/getting-started |
| Webhook delivery | batches "with a maximum of 1000 updates"; "Your server should handle deduplication" | https://developers.facebook.com/docs/graph-api/webhooks/getting-started |
| Inbox volume | "more than 72,000 messages, new messages are not displayed"; no time window given | https://developers.facebook.com/documentation/business-messaging/messenger-platform/overview/rate-limiting |

Where pages disagree we use the stricter value: Send API 100/s, not 300/s; the 1 h unsubscribe rule, not the 36 h retries.

Consequence: **delivery speed is set per Instagram account by Meta, not by our hardware.** Quiet accounts cannot lend capacity to a busy one.

### 3.2 Our own defaults (not Meta limits)

| Setting | Value | Why |
|---|---|---|
| Greeting pace, start | 200/h per account | The prototype received refusals (code 100, subcode 2534001) while sending below 750/h. The exact rate and count: TBD from its logs before launch; 200/h is provisional until then. |
| Greeting pace, ramp | +50/h per clean day, up to the account's ceiling (default 750/h); halve and hold 24 h on a refusal (§8.6) | Probe upward in bounded steps and back off on the first refusal |
| Public-reply pace | 80/h per account | Our anti-spam pace; none found in Meta's docs (read 4 Dec 2026) |
| Follow-check pace | 200/h per account | Meta's limit for this call is not documented (§12) |
| Step workers | 200 (config `MC_STEP_WORKERS`) | Upper bound on Meta calls in flight (§8.6) |
| Sends in flight per account | min(20, max(1, step workers ÷ accounts with backlog)) | Shares workers fairly between accounts |
| Messaging window margin | 23 h of Meta's 24 h | Leaves 1 h for queue and call time |
| DM fallback prompt | when an account's estimated wait passes 24 h (creator setting) | Offer the Send API path before greetings start expiring |
| Inbox volume guard | alert at 60,000 messages per account per day | Meta gives no window for its 72,000 figure |

## 4. Requirements

### 4.1 Functional

1. **Accounts.** Hosted: Google sign-in creates a user and a workspace (the billing unit). Self-host: one admin login set at install. A workspace connects 1–n Instagram professional accounts through Instagram Login. On connect we subscribe the account to webhooks (`subscribed_apps`). An account belongs to one workspace; connecting it from another workspace requires disconnecting it first.
2. **Reel picker in the builder.** A thumbnail grid of the account's reels with date, caption excerpt and media-id suffix. One workflow per reel.
3. **Workflow.** Trigger: a comment on *this* reel, with keywords (whole word, case-insensitive) or any comment. Then actions 1–3. Optional **DM keyword** (for example "LINK"). Several reels of one account may share a DM keyword.
4. **Delivery mode.** One global setting in `limits.yaml` (`tap_opens_window`), set from the owner's tap test (§12, question 1). If that test is done before the build, only the winning mode is built.
   - **true, button mode:** the greeting has a button; a tap opens the window for follow-up DMs; the follow gate and the link come after the tap.
   - **false, direct mode:** the link is inside the greeting; publishing a workflow with a follow gate is refused.
5. **Follow gate** (button mode, optional). One action with two messages: if the commenter follows → send the link. If not, or if the follow-check pace has no room → send a follow ask with a "Done" button; on that tap, send the link whatever the answer.
6. **Draft and live.** A workflow holds `draft_steps` and `live_steps`. Publishing copies the draft to live. Each run copies the live steps when it is created; queued runs and Replay use the run's own copy, so a fixed link reaches only new runs.
7. **Repeat commenters.** One run per commenter per workflow while runs are kept (14 days). Further comments are shown in the ledger as "repeat".
8. **Testing.** The creator tests on their own reels from a second Instagram account (the account's own comments are ignored). The Test run screen is the ledger filtered to that commenter. A "reset test commenter" button deletes that commenter's run, unless a Meta call for it is in progress.
9. **Ledger.** Every comment, including repeats and comments on reels with no workflow: received → matched → queued (place in line and estimated wait) → each action sent, skipped, failed or delivery uncertain (Meta error in plain words, §8.7) → done or expired. **Replay** re-runs failed or expired actions, and uncertain actions other than the greeting, as a new attempt through the same checks (§8.1, T4a). It never re-sends an action marked sent. An uncertain greeting cannot be replayed until §12 question 2 is answered.
10. **Queue view.** Per account: backlog, estimated wait, current greeting pace and ceiling, sends in the last hour, token expiry, webhook status.
11. **Backlog order.** First in, first out per account.
12. **DM fallback.** When an account's estimated wait passes the prompt threshold (§3.2), the queue view suggests pinning a comment such as "Didn't get the link? DM me LINK". A DM with a DM keyword opens the person's window. If one active reel uses the keyword, that reel is used; if several do, the reply is a **reel picker** and the person taps the one they want (§8.2).
13. **Open window.** If a person's window is open (they messaged in the last 23 hours, §8.2), a new comment from them on any reel of that account does not wait for a greeting slot: the greeting's content goes out as a normal DM on the Send API path, and the run continues as if they had tapped.
14. **Public replies are best-effort.** If the public-reply pace has no room when the action is due, the action is skipped and logged "skipped (pace)"; the run continues.
15. **Pause and unpublish.** Pausing a workflow holds its queued runs; they keep their place in line. Unpublishing expires its runs; a Meta call already in progress finishes and is recorded.

### 4.2 Non-functional

| Need | Target |
|---|---|
| Volume | 1M comments/day; peak 40% in 2 h with 3× bursts ≈ 170 comments/s. Webhook fields: `comments`, `messaging_postbacks`, `messages`. Peak events: 170 comments/s + up to 200/s taps and DMs ≈ 370/s, planned as 400/s (estimate). |
| Webhook answer | 200 within 5 s, after the event is durable; target p99 < 100 ms (to be measured). Ingest has its own reserved database connections and a 2 s statement timeout. One bad entry never fails its batch (§8.1). |
| Durability | Committed rows survive process crashes. No accepted webhook and no queued run is lost while the database volume survives; self-host has no replica, so the Docker guide includes a nightly backup. |
| Delivery | A send is never repeated automatically when its result is unknown (§8.5). No send happens outside Meta's 24 h window or 7-day rule; this is checked at the moment of the call (§8.1). |
| Isolation | One account's backlog, errors or pause never block another account's dispatch; checked by the load test (§5). Shared workers are divided fairly (§3.2). |
| Pod | 2 vCPU, 4 GB RAM, 50 GB disk for the whole system (§5.1) |
| Availability | App container serving again within 30 s of a crash. Postgres crash recovery replays WAL since the last checkpoint; `checkpoint_timeout` 5 min keeps it near 1 min (estimate). Alert within 2 min of failing webhooks; Meta unsubscribes after 1 h. |
| Security | §9.5 |
| Retention | comment payloads 3 days; comments, runs, ledger and dead letters 14 days; messaging dedup keys 48 h; finished jobs 1 day; contacts 30 days after their last run (all configurable) |

## 5. Capacity

Before launch, a load test at 1M comments/day on one 2 vCPU / 4 GB pod (Docker on Linux and Docker Desktop on Mac) will check every figure in this section. It passes if: webhook p99 < 100 ms, dispatcher lag < 5 s, a quiet account's due runs are released within 5 s while another account has a 100k backlog, autovacuum keeps dead rows under 20% on `runs` and `river_job`, WAL < 20 GB/day, and "delivery uncertain" stays under 0.1% of sends (≈ 1,000 replays/day at full load).

### 5.1 Our side, one pod (estimates)

| Part | CPU at peak | RAM | Disk (steady state) |
|---|---|---|---|
| Ingest: HMAC + JSON + 1–2 inserts per event | 0.1–0.3 vCPU | 30–80 MB | — |
| Dispatcher + step workers. Meta calls ≈ 200/s; × 0.3–2 s latency ≈ 60–400 in flight, capped at 200 | 0.1–0.3 | 50–150 MB | — |
| Postgres 17 (shared_buffers 1 GB), ~8–12 row writes per comment; autovacuum settings chosen in the load test | 0.3–0.8 | 1.2–1.8 GB | comments + runs + ledger ≈ 1.5 GB/day × 14 ≈ 21 GB |
| WAL, River jobs, indexes, dedup | — | — | ≈ 5 GB |
| OS + page cache | — | ~1 GB | — |
| **Total** | **0.5–1.4 of 2 vCPU** | **2.3–3 GB of 4** (+0.4 GB with monitoring) | **≈ 26 GB of 50** |

### 5.2 Meta's side

Greetings must be sent within 7 days; automatic sending stops at 6.5 days (156 h).

| Case | At 200/h (start) | At 750/h (ramp ceiling) |
|---|---|---|
| 1 account gets all 1M, greetings only | ≈ 31.2k reached (3%) | ≈ 117k reached (12%) |
| Send API path on top (DM fallback, open window) | + every commenter who DMs; ≈ 10–60 sends/s with 20 in flight at 0.3–2 s per call (estimate) | + every commenter who DMs; same rate |
| 1,000 accounts × 1,000 each | all sent in 5 h | all sent in 1.3 h |
| Accounts needed to greet 1M in 24 h | ≥ 209 | ≥ 56 |

The Send API path is the only way past ≈ 117k for one account. Its reach depends on how many commenters DM, which we cannot predict. The 72,000-message inbox display limit applies (§3.2 guard).

### 5.3 Editions on top of the same numbers

- **Self-host:** one pod, `--role=all`, the creator's own accounts. Postgres `shared_buffers` 256 MB (estimate for up to 10 accounts).
- **Hosted:** N ≥ 2 replicas of the same `--role=all` container for availability, behind a load balancer, with managed Postgres and a standby. The 1M/day load is estimated to fit the one-pod budget (§5.1); extra replicas cover crashes and deploys. River runs periodic jobs (dispatcher, sweeper) on its elected leader only, so each runs once (§8.6).

## 6. Proposed architecture

One Go binary (`mc`), one Postgres, in Docker Compose. Inside the binary: ingest (webhooks), worker (route jobs, dispatcher, sweeper, step jobs) and web (UI and API). The `--role` flag can split them later if a measurement shows the need; both editions start with `--role=all`.

```text
Commenter → Meta webhooks → cloudflared → [ingest] → Postgres ← [worker: route → dispatcher → steps] → Graph API → Commenter
                                                         ↑
                                       Creator → [web: builder, ledger, queue view]
```

| Container | Image and settings |
|---|---|
| postgres | postgres:17 on a named volume; healthcheck |
| app | `mc --role=all`; healthcheck on `/healthz` |
| migrate | `mc migrate`, one-shot, runs before app starts |
| cloudflared | named tunnel with a fixed hostname. Exposes only `/webhook` and `/meta/*` to the internet. |
| prometheus, grafana | optional compose profile |

Memory limits, restart policy, Mac sleep settings, the outside uptime probe and nightly backups are in the Docker guide. If Meta unsubscribes the app, `mc resubscribe` re-subscribes every connected account.

Hosted: N ≥ 2 app replicas; managed Postgres with a standby and 14-day backups; secrets from the platform's secret manager.

## 7. Data model

The job queue is **River** (https://riverqueue.com), a Go library that keeps jobs in its own Postgres table (`river_job`). We use its public API only: transactional insert, queues, periodic jobs, leader election. We do not write to `river_job` directly. For step work, a River job is only a wake-up signal; the `runs` row is the single record of where a step stands.

| Table | Key columns | Purpose |
|---|---|---|
| users | id, google_sub (uk, nullable), email (uk), password_hash (self-host admin) | sign-in |
| workspaces | id, owner_id → users | billing unit (hosted) |
| ig_accounts | id, workspace_id, ig_user_id (uk), token_enc, token_expires_at, status | one row per connected account |
| workflows | id, ig_account_id, media_id, draft_steps (jsonb), live_steps (jsonb), keywords, dm_keyword, status (active, paused, unpublished), published_at | one row per reel; **unique (ig_account_id, media_id)** |
| contacts | id, ig_account_id, comment_user_id (nullable), igsid (nullable), username, window_until | a person per account; unique (ig_account_id, comment_user_id) and unique (ig_account_id, igsid) where not null |
| comments | comment_id (pk), ig_account_id, media_id, contact_id, text, payload (nulled after 3 days), received_at, outcome (matched, repeat, no_workflow, own, no_keyword), run_id | every comment; the ledger's first row |
| runs | id, workflow_id, comment_id (nullable), steps (jsonb copy), ig_account_id, contact_id, origin (comment, dm), state, step, attempt, limit_kind, created_at, due_at, call_started_at, tap_token (nullable), tap_pending | the queue of work and the single record of a step; unique (workflow_id, contact_id); partial index (ig_account_id, limit_kind, created_at) where state = 'Queued' |
| run_steps | run_id, step, attempt, state (sent, skipped, failed, uncertain), meta_error_code, meta_error_subcode, done_at | the ledger's action rows; unique (run_id, step, attempt) |
| message_dedup | mid (pk), seen_at | taps and DMs; deleted after 48 h. Separate from `comments` because comments are kept 14 days and messaging keys only 48 h. |
| rate_buckets | (ig_account_id, limit_kind) pk, rate, ceiling, next_slot, paused_until, backoff_level, clean_since | limit_kind `all` is the account-wide pause |
| dead_letters | id, payload, error, received_at | webhook entries that could not be stored; 14 days |
| river_job | River's own schema | args carry run_id and attempt |

Terms: `igsid` is the Instagram-scoped user id Meta uses in DMs; `mid` is Meta's message id.

## 8. Processing

### 8.1 Transactions

| Tx | Where | Steps |
|---|---|---|
| T1 | ingest, per webhook | Verify `X-Hub-Signature-256`. Then, for each entry, in its own savepoint: comment → insert into `comments` (`ON CONFLICT DO NOTHING` is the dedup); tap or DM → insert into `message_dedup`; if new, enqueue a `route` job. An entry that fails to parse or store goes to `dead_letters` with an alert. Commit, then 200. Only a database that cannot commit at all returns 503. |
| T2 | `route` job | Upsert the contact. Comment: apply §8.2, set `comments.outcome`, insert a run with `comment_id` and the next-step rule (§8.4). If the unique key hits a run with this same `comment_id` (a retried route job), nothing changes; any other conflict is outcome `repeat`. Tap, picker tap or DM: §8.2, then `advance` (§8.4). |
| T3 | dispatcher, every second | Move due runs from Queued to Dispatched within each bucket's pace and insert their step jobs (§8.6). |
| T4a | step job, before the call | Lock the run. Proceed only if: state is Dispatched and `attempt` matches the job; the step's deadline (§8.5) is in the future; the workflow is active; the contact exists; no `paused_until` covers the account or bucket. Then set state Calling and `call_started_at`, and, for a step whose message carries a button, write a new `tap_token` that the payload will carry. Commit. If a check fails: deadline passed → Expired; workflow unpublished or contact deleted → Expired; workflow paused or bucket paused → Queued with its place kept. Meta is not called. |
| T4b | step job, after the call | Write `run_steps` and apply the Outcome (§8.4), with every update conditional on `state = 'Calling' AND attempt = $attempt`. |

The Meta call sits between T4a and T4b and has a 30 s deadline. Only a run in state Calling can have an unknown result.

### 8.2 Routing rules

- A comment is matched **only** by `entry.id` (the account) and `media.id` (the reel). Never by caption, never by "latest reel".
- Comments by the account itself are ignored (outcome `own`).
- A comment on a reel with no active workflow is stored with outcome `no_workflow`.
- **The window.** `contacts.window_until` is set to the person's own message time + 23 h. A DM always sets it; a tap sets it only when `tap_opens_window` is true. Our own messages never set it.
- **Taps.** The button payload carries `run_id`, `step` and the run's current `tap_token`. The router accepts a tap only if all three match and the run's account is `entry.id`. The token is cleared when the run leaves Waiting, so an old button or a second tap fails. An accepted tap records `sender.id` as the contact's `igsid` (merging contacts if needed, below), updates the window, then calls `advance`.
- **DM keyword.** A DM updates the window. If its text matches a DM keyword, the router counts the active reels of this account that use it:
  - one → `advance` on the person's run for that reel (created if missing, origin `dm`);
  - several → send a **reel picker** over the Send API: a carousel with one card per reel (thumbnail, caption excerpt, "Get the link" button), newest 10 at most.
- **Picker tap.** Each card's payload is signed with HMAC over (account, igsid, workflow_id, issued_at). The router accepts it only if the signature is valid, the account is `entry.id`, the sender is that igsid, and it was issued less than 24 h ago. Then `advance` on the person's run for that reel (created if missing, origin `dm`).
- **Contact merge.** If a tap's `sender.id` already belongs to another contact of this account (one created from a DM), that contact is merged into the comment contact in the same transaction: its runs move over; where both have a run on the same workflow, the one further along is kept and the other is logged "merged"; the later `window_until` wins; the DM-only row is deleted. If §12 question 3 shows the ids are the same, the two id columns collapse into one and this rule is removed.
- Reels never mix: a comment selects its reel by media id; a DM selects a reel only when exactly one active reel uses the keyword, or when the person picks it.

### 8.3 Queues

Each action is a River **job kind** (`private_reply`, `send_link`, …) in a River queue of the same name. Waiting work lives in `runs`, not in River: River only holds jobs the dispatcher has released, so its queues stay short. River unique jobs are not used; the attempt check in T4a already stops a duplicate job from acting. Adding an action type adds a job kind, not infrastructure.

### 8.4 Actions, the next-step rule and `advance`

```go
type Action interface {
    Kind() string                       // River job kind and queue name
    Limit() LimitKind                   // which rate bucket it spends
    Validate(cfg json.RawMessage) error // checked before publish, using the global delivery mode
    Run(ctx context.Context, r *Run, cfg json.RawMessage) Outcome
}
```

Read calls: the follow check. Every other action is a send call.

**The next-step rule** runs every time a run enters Queued (route, Next, `advance`, and T4a when a window has closed):
- If the next step is the greeting and the contact's window is open: send the greeting's content as a normal DM on the `send_api` bucket, without the button, and continue as if the person had tapped. In direct mode the link stays inside that message.
- Otherwise: the step's own bucket.
- The public reply does not depend on the window; it stays best-effort on `comment_reply`.

Step jobs run with River `MaxAttempts = 1`; the Outcome decides every retry.

| Outcome (applied in T4b) | Effect on the run |
|---|---|
| Next | step sent; run → Queued for the next step (next-step rule) |
| Wait | step sent; run → Waiting. If `tap_pending` is set, → Queued for the next step instead. |
| Done | run → Done |
| Skip | step skipped; continue as Next |
| Throttle | raise the bucket's `paused_until` (§8.6); run → Queued with its place kept |
| Retry | run → Queued, attempt + 1, `due_at = now + backoff`, place kept. Only for read calls (§8.7). |
| Uncertain | step uncertain; run → Failed; Replay as in §4.1 item 9 |
| Fail(code) | step failed; run → Failed |

`advance(run, event)` handles taps, picker taps and DM keywords. It runs with the run row locked:

| Run state | Effect |
|---|---|
| Waiting or Queued | → Queued for the next step, using the next-step rule |
| Dispatched or Calling | set `tap_pending`; T4b applies it |
| Done; link sent or uncertain; or expired because the workflow was unpublished | no change; logged |
| Failed or expired before the link was sent; or no run yet | new attempt at the link action (or a new run with origin `dm` starting there) |

### 8.5 Deadlines, run states and the sweeper

- States: Queued → Dispatched → Calling → (Waiting → Queued →) … → Done. End states: Done, Failed, Expired.
- **Deadlines are computed, not stored:**
  - greeting sent as a private reply: comment time + 6.5 days;
  - any step on the Send API: the contact's `window_until`.
- The dispatcher releases only runs whose deadline is in the future; T4a checks it again at the moment of the call.
- The sweeper runs every minute:
  - Queued or Waiting past its deadline → Expired;
  - Dispatched for more than 2 minutes (the job never started the call) → attempt + 1, back to Queued with its place kept;
  - Calling for more than 2 minutes (the worker died during the call) → send call: "delivery uncertain", run Failed; read call: Retry.

### 8.6 Pacing, fairness and per-account order

Runs wait in `runs` (state Queued) in comment order. The **dispatcher** is a River periodic job, run every second by River's leader only. If a tick is still running when the next one is due, the next one is skipped. On each tick:

1. One query finds the buckets that have due Queued runs (partial index) and are not covered by a future `paused_until` on the bucket or on the account's `all` row. Runs of paused workflows and runs past their deadline are skipped.
2. For each such bucket, it releases the runs whose turn has come at the bucket's rate. Unused time is never saved up: an idle bucket releases at most one run at once.
3. It respects the in-flight caps in §3.2 (sends in Dispatched or Calling).
4. It takes the next runs of that account and limit_kind in comment order, skipping rows other transactions hold, sets them Dispatched, inserts their step jobs, and moves the bucket's clock forward by the number actually released. Each releasing bucket is one transaction, so one account's error cannot stop the tick.
5. Accounts are visited round-robin.

Effects:
- First in, first out per account, and one account's backlog or pause never blocks another's dispatch.
- Throttle and pause are writes to `paused_until`. There is no rescheduling of a backlog. T4a checks it too, so jobs already released stop.
- The waiting time shown to the creator is an estimate: place in line ÷ rate.

**Pauses and backoff.** All pauses live in `rate_buckets.paused_until`; the `all` row pauses a whole account. T4b may only raise it. One backoff function doubles from a base to a cap for each error class:

| Class | Base → cap |
|---|---|
| rate throttle (codes 4, 17, 32, 613, 80002) | 90 s → 600 s |
| greeting refusal (100 / 2534001) | 15 min → 60 min |
| temporary block (368) | 24 h, fixed |

**Greeting ramp** (`private_reply` bucket only):
- Start at 200/h.
- After 24 h with no refusal (`clean_since`), raise by 50/h, up to `ceiling` (a creator setting, default 750/h, never above 750/h).
- On a refusal (100 / 2534001): halve the rate (minimum 100/h), pause the bucket by the backoff above, and hold the rate for 24 h.
- The queue view shows the current rate, the ceiling and the last refusal.

The four buckets per account:

| limit_kind | Rate | Used by |
|---|---|---|
| private_reply | 200/h start, ramp to ceiling ≤ 750/h | greeting as a private reply |
| send_api | 100/s, within the in-flight caps | greeting in an open window, link, follow ask, reel picker |
| comment_reply | 80/h, best-effort | public reply |
| profile_read | 200/h; no room → follow ask instead (§4.1 item 5) | follow check: User Profile API field `is_user_follow_business` |

### 8.7 Errors

The outcome comes from `error.code` and `error_subcode`. Message text is only logged. The plain-words text for each code sits next to this table in code and is shown in the ledger. All scopes are per account; the `X-App-Usage` header above 80% raises an operator alert.

| Code | Subcode | Outcome | Scope |
|---|---|---|---|
| 4, 17, 32, 613, 80002 | any | Throttle | that account's bucket |
| 100 | 2534001 | ramp cut (§8.6) | account, private_reply |
| 368 | any | pause account 24 h; alert | account `all` row |
| 190 | any | Fail; pause account; alert | account `all` row |
| 10, 200 | any | Fail; alert | run |
| 551 | any | Fail ("person unavailable") | run |
| 1, 2 | any | read call: Retry. Send call: Uncertain (Meta does not document whether the message was sent). | run |
| HTTP 5xx with no Graph error, or timeout | — | read call: Retry. Send call: Uncertain. | run |
| any other | any | Fail | run |

## 9. Interfaces and operations

### 9.1 HTTP routes

| Route | Does |
|---|---|
| `GET /webhook` | Meta subscription check (hub.challenge) |
| `POST /webhook` | T1 |
| `POST /meta/deauth` | deauthorize callback (§9.5) |
| `POST /meta/delete` | data-deletion callback; returns a status URL and confirmation code |
| `GET /meta/delete/status/{code}` | deletion status page that Meta links to |
| `GET /auth/*` | Google sign-in (hosted), admin login (self-host), Instagram Login connect and callback |
| `GET /api/accounts`, `GET /api/accounts/{id}/reels` | accounts; reel grid |
| `POST /api/workflows`, `PUT /api/workflows/{id}` | create; save the draft |
| `POST /api/workflows/{id}/publish`, `/pause`, `/unpublish` | validate and go live; pause or resume; unpublish |
| `GET /api/runs?workflow={id}&contact={id}` | ledger; the contact filter is the Test run screen |
| `POST /api/runs/{id}/replay`, `DELETE /api/runs/{id}` | replay; reset a test commenter |
| `GET /api/queues` | backlog, estimated wait, pace and health per account |
| `GET /metrics`, `GET /healthz` | Prometheus; liveness |

### 9.2 Packages

`cmd/mc`, `internal/{ingest,router,dispatch,engine,actions/*,meta,store,web,observe}`.

### 9.3 Observability

- Creator: ledger, queue view, account health.
- Operator: Prometheus metrics, JSON logs with comment id and run id.
- Alerts: webhook 5xx for 2 min; uptime probe failing; dead letters; dispatcher lag > 10 s; "delivery uncertain" above 0.1%; token expiring in 7 days; `X-App-Usage` > 80%; account paused (codes 190, 368); inbox guard.

### 9.4 Limits file

`limits.yaml` holds the *enforced* rows of §3.1 with quote, URL and check date, the §3.2 defaults, and the global `tap_opens_window` setting. It is checked by hand before each release. Messaging limits have no usage header; the error codes in §8.7 are the runtime signal.

### 9.5 Security

- **Webhooks:** every POST is verified with `X-Hub-Signature-256` and the app secret before anything is stored.
- **Exposure:** only `/webhook` and `/meta/*` are public. Self-host: the UI, `/api` and `/metrics` listen on localhost; remote access goes through Cloudflare Access or a VPN. The admin login allows 5 failed tries per 15 minutes per IP.
- **API access:** every `/api` route requires a session cookie (`SameSite=Lax`, plus a CSRF token on writes). Every query is scoped to the session's workspace; ids from another workspace return 404.
- **Tokens:** encrypted with AES-GCM. Self-host: the key comes from the `MC_TOKEN_KEY` environment variable. Hosted: from the platform's secret manager. Tokens are never logged; a refresh job renews them 7 days before expiry. Picker payloads are signed with a separate key.
- **Meta callbacks:** `/meta/deauth` and `/meta/delete` verify Meta's `signed_request`. Deauthorize pauses the account and deletes its token. Data deletion removes that person's contact, comments, runs and ledger rows; T4a then finds no contact, so nothing more is sent. Backups age out within 14 days.

### 9.6 Builder UI

Screens: Reels grid · Workflow editor (reel pinned in the header, trigger plus actions 1–3, the follow gate shown inside its action, DM keyword field showing which other reels share it, phone preview) · Review & publish · Ledger (with the Test run filter) · Queue view · Settings.

### 9.7 Editions

| | Open source | Hosted (paid) |
|---|---|---|
| Runs | Docker Compose, one `--role=all` container | N ≥ 2 `--role=all` replicas, managed Postgres + standby |
| Sign-in | one admin login | Google |
| Meta app | the creator's own app in development mode, where it works for people with a role on the app (admin, developer or tester); unconfirmed for this use (§12). If it does not work: the creator connects through the hosted Meta app while processing stays on their own machine. | one app with Advanced Access through App Review and Business Verification (https://developers.facebook.com/docs/app-review), started in week 1 of the build |
| Price | free | flat, not per contact |

### 9.8 Upgrades

Migrations add columns and tables first and remove old ones in a later release, and avoid any lock held longer than 1 s. `migrate` runs before the new app starts; ingest keeps answering during the switch. River's version is pinned and upgraded with its own migrations.

### 9.9 What carries over from the prototype

- The Meta call shapes in `server.py`: private reply with a postback button, DM with a button, the follow check, usage-header logging.
- The backoff values (90 s → 600 s; 15 → 60 min on 2534001).
- Observed, not verified: a button tap seemed to let follow-up DMs through (§12, question 1).

## 10. Alternatives considered

| Option | Rejected because |
|---|---|
| Evolve the Python prototype | Weak points 1–3 are patchable, but many accounts, the UI, the ledger and per-account pacing replace most of it. Postgres-backed queues exist in Python too. Go produces one static binary for self-hosters. River provides transactional insert, periodic jobs and leader election. |
| Rust | The work waits on the network and on Meta, so Rust's lower memory does not change the pod size. We found no Rust queue with transactional insert, periodic jobs and leader election together. |
| Redis or Kafka for queues | Handing work from Postgres to a second system cannot be one transaction. Adds 300 MB–1 GB RAM (estimate). |
| Reserve a send time per job at enqueue | Our first design. It needed 7 repair rules (throttle shift, give-back, pause re-slotting) and direct writes to River's table. Pulling due runs at dispatch time needs none of them. |
| Step state in both `runs` and River jobs | A job could start after the run was given up and still send. The run row is the only record; the job is a wake-up signal (§7, §8.1). |
| A deadline stored on each run | Two formulas drifted apart. Deadlines are computed from the comment time and the contact's window, and checked at the call (§8.5). |
| A table per action queue | Schema migration for every new action. |
| Numbered workflow versions | Each run already copies its steps; draft and live columns cover editing. Add history when a rollback screen is needed. |
| SQLite (WAL) | Single writer; the hosted edition runs several processes. |
| Answer 200 before writing | Loses events on a crash. |
| Newest-first backlog | Serves fresh commenters but is unfair to early ones and makes the wait unpredictable; first in, first out gives each commenter a stable estimate (§13). |
| Matching by caption or "latest reel" | Replies sent for comments on the wrong post are a reported competitor complaint (community.manychat.com threads 6503 and 3542). |
| One DM keyword per account | Simpler, but creators reuse "LINK" across reels. The reel picker keeps one keyword and lets the person choose. |
| A table of sent pickers | A signed payload carries the same facts with no table or cleanup. |
| Username lookup to link DM ids to comment ids | Spends follow-check budget on a path meant to run at fallback rates. |
| App-wide pause on code 4 | Messaging limits are per account; one account's error would pause all. The usage header raises an alert instead. |
| Node-based canvas builder | A trigger plus 3 linear actions covers the planned actions. |
| Pooling limits across accounts | Meta's messaging limits are per account. |
| Open-ended adaptive pacing | Probing above refusals can lead to Meta's temporary block (code 368). The bounded ramp in §8.6 cuts back on the first refusal. |
| Retry sends after a timeout | Can send a link twice. Shown as "delivery uncertain" instead. |
| Confirm sends through message echoes or the Conversations API | Behaviour on Instagram is unconfirmed; the Conversations API allows 2 calls/s. The Calling state limits "uncertain" to calls in progress. |
| Caching follow status | Goes stale; the follow ask keeps the gate's intent when the check has no room. |
| Local spool file for ingest | A second durability path; 503 plus Meta's retries cover a Postgres outage under 1 h (§3.1). |

## 11. Risks and mitigations

| Risk | Mitigation |
|---|---|
| Meta's numbers change or contradict | `limits.yaml` with quotes and URLs, checked each release; stricter value where pages disagree |
| Refusals or a temporary block on a creator's account | start at 200/h; ramp only after clean days; halve on refusal; pause the account on code 368; T4a re-checks the pause before every call |
| Sending outside Meta's 24 h or 7-day rules | deadlines checked at the moment of the call (T4a), with a 1 h margin on the 24 h window |
| Host down for ~1 h → Meta unsubscribes the app | write-then-200; restart and healthcheck; named tunnel; uptime probe; `mc resubscribe`; hosted: ≥ 2 replicas |
| Hosted: one Meta app for every creator, so one outage unsubscribes all of them | ≥ 2 replicas in separate zones; alert in 2 min; `mc resubscribe` for all accounts |
| Backlog longer than 7 days on one account | ramp; DM fallback prompt at 24 h estimated wait; open-window rule; first in, first out; the creator sees the backlog and the estimated wait |
| 72k-message inbox display limit | inbox guard alert |
| A tap may not open the window | direct mode (§4.1, item 4), chosen by the tap test |
| Comment ids differ from DM ids | reel picker needs no link; taps merge contacts (§8.2). Remaining case: a person who DMs and is later greeted before tapping may receive the link twice; the ledger shows both. |
| Link sent twice after a crash during the call | never retried automatically; "delivery uncertain" in the ledger; alert above 0.1% |
| One bad webhook entry | savepoint per entry; dead-letter row; batch still answered 200 |
| Development-mode apps not allowed for self-host | connect through the hosted Meta app, processing stays local (§9.7) |
| Token expiry (60-day tokens) | refresh job; alert 7 days ahead; pause on code 190 |
| Cross-workspace data access, forged webhooks, callbacks or picker taps | §9.5, §8.2 |
| Personal data | retention (§4.2); deletion callback; encrypted tokens |
| App Review delays the hosted edition | start in week 1 of the build; self-host works without it |
| Capacity estimates wrong | load test before launch (§5) |

## 12. Open questions

The owner answers these on their own reels, before the build where possible and at the latest in the first deploy.

1. Does a button tap count as "the recipient responds" for the 24 h window? Yes → button mode; no → direct mode.
2. Does Meta reject a second private reply to the same comment? Until answered, an uncertain greeting is not replayed.
3. Is the commenter's id in the comment webhook the same as `sender.id` in DMs? If yes, contacts need one id and no merge rule.
4. Which Meta limit applies to the follow check (`is_user_follow_business`)?
5. Can a self-hoster run their own app in development mode for their own account?
6. Does Meta send code 1 or 2 after a message was delivered?
7. How many refusals did the prototype get, and at what rate? (Sets the 200/h start.)
8. Hosted pricing tiers.
9. Which outside action comes first: calendar link or payment link?

## 13. Decisions log

| Date | Decision |
|---|---|
| 4 Dec 2026 | Go; Postgres 17; River for jobs |
| 4 Dec 2026 | Backlog first in, first out per account |
| 4 Dec 2026 | Follow gate optional; ask once, then send the link |
| 4 Dec 2026 | Send API planned at 100/s |
| 4 Dec 2026 | Trigger plus up to 3 generic actions |
| 4 Dec 2026 | Tests on the owner's own reels from a second account |
| 4 Dec 2026 | Full scope from the start: both editions, 1M comments/day, 1,000 accounts |
| 4 Dec 2026 | Greeting pace ramps from 200/h to a ceiling of up to 750/h; halves on refusal |
| 4 Dec 2026 | DM fallback ("DM me LINK") in scope |
| 4 Dec 2026 | Pacing by dispatch-time pull, replacing enqueue-time slots |
| 4 Dec 2026 | One global delivery mode (button or direct), set by the tap test |
| 4 Dec 2026 | The `runs` row is the only record of a step; Calling state before each Meta call |
| 4 Dec 2026 | One DM keyword can map to many reels; a reel picker lets the person choose |
| 4 Dec 2026 | Hosted runs N replicas of `--role=all` |
| 4 Dec 2026 | A person whose 24 h window is open gets the greeting as a normal DM on the Send API path |
| 4 Dec 2026 | Send permission checked at the moment of the call; window stored on the contact |

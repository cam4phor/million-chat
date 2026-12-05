# million-chat v2: design

Status: document draft 7, **frozen for the build** on 4 Dec 2026 · no code yet · review history: [review/round-6/consolidated_review_report.md](review/round-6/consolidated_review_report.md) · platform evidence: [review/round-5/platform_evidence.md](review/round-5/platform_evidence.md)

Frozen means: the architecture and the rules in §8 are settled. A new edge case found from now on becomes a new row in §8.9 and a test, not a new review round.

## 1. Problem statement

Creators post Instagram reels and ask viewers to comment a keyword ("comment LINK"). Each commenter should then get a DM with what was promised (a link, a file, a booking page). Answering by hand stops working once comments arrive faster than a person can reply.

The prototype (`reels/million-chat`, commit `3eeef61`) does this for one reel of one account. It is Python on one Mac, in three files:

- `webhook_receiver.py` checks the HMAC and appends each webhook to `events.jsonl`.
- `hook_worker.py` reads the file and sends greetings, public replies, and links after a follow check.
- `server.py` holds the Meta API calls both of them use.

Weak points of the prototype, and what v2 does about each:

| # | Weak point | v2 |
|---|---|---|
| 1 | The receiver answers 200 before it writes the event (`webhook_receiver.py:65–72`). | Write, then 200 (§8.1). |
| 2 | A link can be sent twice if the worker crashes after sending but before saving (`hook_worker.py:301`). | A Send API message whose result is unknown is never retried automatically; it is shown as "delivery uncertain" (§8.5). |
| 3 | Rate limits are recognised from error text (`hook_worker.py:69`). | Error code and subcode (§8.7). |
| 4 | One reel, one account, hard-coded in launchd arguments. | Any reel, any connected account (§4.1). |

Weak points 1–3 could be patched in place. The rest needs a new structure (one Go binary and a Postgres job queue, §6): any reel of any account, several accounts per sign-in, per-account pacing at a million comments a day, two editions with a builder UI, and a ledger.

### 1.1 Terms

- **Greeting:** the first DM to a commenter, sent as a Meta *private reply* to their comment, with a button. Meta allows one per comment, within 7 days.
- **Tap:** the person presses a button in our DM; Meta sends a `messaging_postbacks` webhook.
- **Window:** the 24 h after the person's own message or tap, during which Meta lets us send normal DMs. We use 23 h of it (§3.2).
- **Send API path:** normal DMs inside the window: follow ask, link, reel picker, and the greeting when the window is already open.
- **Follow gate:** an optional action that checks whether the commenter follows the account, and asks them to follow if not (§4.1 item 5).
- **Reel picker:** a DM with one card per reel, sent when a DM keyword belongs to several reels (§8.2).
- **Rate bucket:** a per-account counter for one kind of Meta call (greetings, Send API, public replies, follow checks). Its **rate** (also called pace) is how many calls it releases per hour (§8.6).
- **Step workers:** River worker slots that run step jobs, one Meta call each.
- **Held:** the state of a run whose workflow is paused.

## 2. Goals and non-goals

### 2.1 Goals

1. Comment-to-DM automation for **any reel of any connected Instagram professional account**.
2. **Two reels never mix**, including two reels of the same account that use the same keyword.
3. One sign-in can own 1–n Instagram accounts.
4. A workflow is a **trigger plus up to 4 actions**. Actions are generic. Planned for the first release: public reply, greeting, follow gate, send link. Later: calendar link, payment link, outside webhooks.
5. **Scale:** 1,000,000 comments in one day across up to 1,000 accounts. The whole system is estimated to fit on **one pod with 2 vCPU and 4 GB RAM** (§5, to be confirmed by load test).
6. **Reach for one high-volume account:** greet up to 750 commenters per hour per account, backing off on the first throttle (§8.6), and serve the rest over the Send API path (§8.2).
7. Two editions from day one: open source with a Docker guide, and a paid hosted edition, both with the builder UI (§9.7).
8. Creators can see what happened to every comment (the ledger).

### 2.2 Non-goals for the first release

- Following other accounts. The Instagram API has no follow endpoint, and automating follows outside the API breaks Instagram's Terms of Use (https://help.instagram.com/581066165581870).
- Sending money to commenters (regulated). Payment *links* are in scope later.
- Platforms other than Instagram.
- AI-written replies.
- A drag-and-drop canvas builder.
- Distributed tracing (OpenTelemetry). The ledger and logs cover the first release.

## 3. Platform limits and our defaults

### 3.1 Meta's published limits

Read on 4 Dec 2026. Text in quotes is Meta's wording; text without quotes is our summary. Rows marked *enforced* drive a bucket or a rule and their numbers are copied into `limits.yaml` (§9.4). Reference-only limits (Messenger's 300/s page, audio and video sends, app and Instagram call budgets) are in the [evidence file](review/round-5/platform_evidence.md).

| Limit | Wording | Source |
|---|---|---|
| Private replies *(enforced)* | "750 calls per hour per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Private reply rules *(enforced)* | "Only one message can be sent to the commenter"; "within 7 days of the comment" | https://developers.facebook.com/docs/instagram-platform/private-replies |
| Follow-ups *(enforced)* | "only … if the recipient responds, and must be sent within 24 hours of the response" | https://developers.facebook.com/docs/instagram-platform/private-replies |
| Send API (text, links) *(enforced)* | "100 calls per second per Instagram professional account" (a Messenger page says 300/s; we use the stricter value) | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Conversations API | "2 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| Usage headers | `X-App-Usage` and `X-Business-Use-Case-Usage` report `call_count`, `total_cputime`, `total_time` for our Graph calls | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Webhook response *(enforced)* | "200 OK HTTPS response within 5 or less seconds" | https://developers.facebook.com/docs/messenger-platform/webhooks |
| Webhook failure (messaging) *(enforced)* | "continues to fail for 1 hour … your app will be unsubscribed" (stricter than the 36 h of retries on the generic webhooks page) | https://developers.facebook.com/docs/messenger-platform/webhooks |
| Webhook delivery | batches "with a maximum of 1000 updates"; "Your server should handle deduplication" | https://developers.facebook.com/docs/graph-api/webhooks/getting-started |
| Inbox volume | "more than 72,000 messages, new messages are not displayed"; no time window given | https://developers.facebook.com/documentation/business-messaging/messenger-platform/overview/rate-limiting |

Consequence: **delivery speed is set per Instagram account by Meta, not by our hardware.** Quiet accounts cannot lend capacity to a busy one.

### 3.2 Our own defaults (not Meta limits)

| Setting | Value | Why |
|---|---|---|
| Greeting rate, start | 200/h per account | Below Meta's 750/h. The prototype sent at most 110 greetings/h with no throttle (3 Dec 2026), so 200/h is above anything observed; the ramp only climbs on evidence. |
| Greeting rate, ramp | +50/h per 24 busy hours with no throttle, up to the account's ceiling (default 750/h); halve and hold 24 h on a throttle (§8.6) | Climb only on evidence that the current rate is safe |
| Public-reply rate | 80/h per account | Our anti-spam rate; none found in Meta's docs (read 4 Dec 2026) |
| Follow-check rate | 200/h per account (`limits.yaml`) | Meta's limit for this call is not documented (§12.2) |
| Step workers | 200 (config `MC_STEP_WORKERS`) | Upper bound on Meta calls in progress (§8.6) |
| Calls in progress per account | max(1, step workers ÷ accounts with backlog) | Every account with backlog gets an equal share of the step workers |
| Window margin | 23 h of Meta's 24 h | Leaves 1 h for queue and call time |
| Button lifetime | 7 days after the button was sent | Our choice, matching Meta's 7-day private-reply rule; a run waiting for a tap expires after this |
| DM fallback prompt | when an account's estimated wait passes 24 h (creator setting) | Offer the Send API path before greetings start expiring |
| Inbox volume guard | alert at 60,000 messages we send per account per day | Meta gives no window for its 72,000 figure |

## 4. Requirements

### 4.1 Functional

1. **Accounts.** Hosted: Google sign-in creates a user and a workspace (the billing unit). Self-host: one admin login set at install. A workspace connects 1–n Instagram professional accounts through Instagram Login (https://developers.facebook.com/docs/instagram-platform/instagram-api-with-instagram-login). On connect we subscribe the account to webhooks (`subscribed_apps`). An account belongs to one workspace; connecting it from another workspace requires disconnecting it first.
2. **Reel picker in the builder.** A thumbnail grid of the account's reels with date, caption excerpt and media-id suffix. One workflow per reel.
3. **Workflow.** Trigger: a comment on *this* reel, with keywords (whole word, case-insensitive) or any comment. Then actions 1–3. Optional **DM keyword** (for example "LINK"). Several reels of one account may share a DM keyword.
4. **Delivery.** The greeting carries a button. A tap opens the window (observed in the prototype, §12.1), and the follow gate and the link come after the tap.
5. **Follow gate** (optional). One action with two messages: if the commenter follows → send the link. If not, or if the follow-check rate has no free slot within 5 s (§8.4) → send a follow ask with a "Done" button; on that tap, send the link whatever the answer. The gate can ask up to 5 times (`max_asks`, default 1), and checks again after each Done tap. `if_not_following` decides what happens when they still do not follow after the last ask: `stop` (default) ends the run Expired by `not_following` and the later actions are not sent (a later comment, or a DM of the reel's DM keyword, restarts the gate); `continue` sends the later actions anyway, as the first release did.
6. **Draft and live.** A workflow holds `draft_steps` and `live_steps`. Publishing copies the draft to live. Each run copies the live steps when it is created; queued runs and Replay use the run's own copy, so a fixed link reaches only new runs.
7. **Repeat commenters.** One run per commenter per workflow while runs are kept (14 days). A further comment is treated as "they did not get it" where that is likely (§8.1, T2): if the greeting is still in line, it moves to the new comment (fresh deadline, place kept); if the greeting was sent at least 1 h ago and not tapped, it is sent once more as a private reply to the new comment; if the earlier run failed or expired before the link, the run restarts. Otherwise the comment is shown in the ledger as "repeat". A greeting is re-sent at most once per run, by this rule or by the delivery check (§8.4).
8. **Testing.** The creator tests on their own reels from a second Instagram account (the account's own comments are ignored). The Test run screen is the ledger filtered to that commenter. A "reset test commenter" button deletes that commenter's run, unless a Meta call for it is in progress.
9. **Ledger.** Every comment, including repeats and comments on reels with no workflow: received → matched → queued (place in line and estimated wait) → each action sent, skipped, failed or delivery uncertain (Meta error in plain words, §8.7) → done or expired. **Replay** re-runs failed, expired and uncertain actions as a new attempt through the same checks (§8.1, T4a). It never re-sends an action marked sent.
10. **Queue view.** Per account: backlog, estimated wait, current greeting rate and ceiling, sends in the last hour, token expiry, webhook status.
11. **Backlog order.** First in, first out per account.
12. **DM fallback.** When an account's estimated wait passes the prompt threshold (§3.2), the queue view suggests pinning a comment such as "Didn't get the link? DM me LINK". Any DM opens the person's window. A DM with a DM keyword also picks a reel: if one active reel uses the keyword, that reel is used; if several do, the reply is a **reel picker** and the person taps the one they want (§8.2).
13. **Open window.** If a person's window is open, a new comment from them on any reel of that account does not wait for a greeting slot: the greeting's content goes out as a normal DM on the Send API path, without a button, and the run continues to the next step.
14. **Public replies are best-effort.** If the public-reply rate has no free slot within 60 s (§8.4), the action is skipped and logged "skipped (pace)"; the run continues.
15. **Pause and unpublish.** Pausing a workflow moves its waiting runs to Held, and comments made during the pause still create runs, in Held. Resuming moves them back with their place in line kept. Unpublishing expires its runs; a Meta call already in progress finishes and is recorded.

### 4.2 Non-functional

| Need | Target |
|---|---|
| Volume | 1M comments/day; peak 40% in 2 h with 3× bursts ≈ 170 comments/s. Webhook fields: `comments`, `messaging_postbacks`, `messages`. Peak events: 170 comments/s + up to 200/s taps and DMs + echoes of our own messages, planned as 600/s (estimate). |
| Webhook answer | 200 within 5 s, after the event is durable; target p99 < 100 ms (to be measured). One bad entry never fails its batch (§8.1). |
| Durability | Committed rows survive process crashes. No accepted webhook and no queued run is lost while the database volume survives; self-host has no replica, so the Docker guide includes a nightly backup. Comments sent while the app was unsubscribed are fetched again after resubscribe (§8.8). |
| Delivery | Only private replies are retried after an unknown result, because Meta refuses a second one to the same comment. A greeting sent as a DM with an unknown result is checked by reading the conversation, and re-sent once only if it is not there (§8.4). Every other Send API message is never repeated automatically (§8.5). No send happens outside Meta's 24 h window or 7-day rule; this is checked at the moment of the call (§8.1). |
| Isolation | One account's backlog, errors or pause never block another account's dispatch; checked by the load test (§5). |
| Pod | 2 vCPU, 4 GB RAM, 50 GB disk for the whole system (§5.1) |
| Availability | App container serving again within 30 s of a crash. Postgres crash recovery replays WAL since the last checkpoint, about 1 min (estimate). Alert within 2 min of failing webhooks; Meta unsubscribes after 1 h. |
| Security | §9.5 |
| Retention | comment payloads 3 days; comments, runs, ledger, contacts (after their last run) and dead letters 14 days; messaging dedup keys 48 h; finished jobs 1 day (all configurable) |

## 5. Capacity

Before launch, a load test at 1M comments/day on one 2 vCPU / 4 GB pod (Docker on Linux and Docker Desktop on Mac) checks every figure in §5.1. The figures in §5.2 come from Meta's limits and cannot be load-tested. The test passes if:
- webhook p99 < 100 ms;
- dispatcher lag < 5 s (time from a run's turn, its `due_at` and its bucket's slot, to state Dispatched);
- a quiet account's due runs are released within 5 s while another account has a 100k backlog;
- autovacuum keeps dead rows under 20% on `runs` and `river_job`;
- WAL < 20 GB/day;
- "delivery uncertain" stays under 0.1% of Send API messages;
- every scenario in §8.9 passes as an automated test.

### 5.1 Our side, one pod (estimates)

| Part | CPU at peak | RAM | Disk (steady state) |
|---|---|---|---|
| Ingest: HMAC + JSON + 1–2 inserts per event | 0.1–0.3 vCPU | 30–80 MB | — |
| Dispatcher + step workers. Meta calls ≈ 200/s; × 0.3–2 s latency ≈ 60–400 in progress, capped at 200 | 0.1–0.3 | 50–150 MB | — |
| Postgres 17, ~8–12 row writes per comment | 0.3–0.8 | 1.2–1.8 GB | comments + runs + ledger ≈ 1.5 GB/day × 14 ≈ 21 GB |
| WAL, River jobs, indexes, dedup | — | — | ≈ 5 GB |
| OS + page cache | — | ~1 GB | — |
| **Total** | **0.5–1.4 of 2 vCPU** | **2.3–3 GB of 4** (+0.4 GB with monitoring) | **≈ 26 GB of 50** |

Postgres settings, ingest's reserved connections and statement timeout are in the Docker guide and set by the load test.

### 5.2 Meta's side

Greetings must be sent within 7 days; automatic sending stops at 6.5 days (156 h).

| Case | At 200/h (start) | At 750/h (after about 11 busy days of ramp) |
|---|---|---|
| 1 account gets all 1M, greetings only | ≈ 31.2k reached (3%) | ≈ 117k reached (12%) |
| Send API path on top (DM fallback, open window) | + every commenter who DMs, up to 100 messages/s per account when step workers are free (estimate) | same |
| 1,000 accounts × 1,000 each | all sent in 5 h | all sent in 1.3 h |
| Accounts needed to greet 1M in 24 h | ≥ 209 | ≥ 56 |

The ramp counts busy hours, so a viral account under full load climbs about +50/h per day of backlog. The Send API path is the only way past ≈ 117k for one account. Its reach depends on how many commenters DM, which we cannot predict. The 72,000-message inbox display limit applies (§3.2 guard).

### 5.3 Editions on top of the same numbers

- **Self-host:** one pod, the `mc` app container with every part in one process, the creator's own accounts. Smaller Postgres memory (estimate for up to 10 accounts).
- **Hosted:** N ≥ 2 replicas of the same app container for availability, behind a load balancer, with managed Postgres and a standby. The 1M/day load is estimated to fit the one-pod budget (§5.1); extra replicas cover crashes and deploys.
- **Periodic jobs on several replicas.** River's elected leader inserts periodic jobs, and any replica may run them. So each periodic job (dispatcher, sweeper, subscription check) first takes a Postgres advisory lock for its kind and exits if another replica holds it. Each therefore runs once at a time, and a tick still running makes the next one exit.

## 6. Proposed architecture

One Go binary (`mc`), one Postgres, in Docker Compose. Inside the binary: ingest (webhooks), worker (route jobs, dispatcher, sweeper, step jobs, subscription check) and web (UI and API). The tables are in §7 and the flow of a comment through them is in §8.

```text
Commenter → Meta webhooks → cloudflared → [ingest] → Postgres ← [worker: route → dispatcher → steps] → Graph API → Commenter
                                                         ↑
                                       Creator → [web: builder, ledger, queue view]
```

| Container | Image and settings |
|---|---|
| postgres | postgres:17 on a named volume; healthcheck |
| app | `mc`; healthcheck on `/healthz` |
| migrate | `mc migrate`, one-shot, runs before app starts |
| cloudflared | named tunnel with a fixed hostname. Exposes only `/webhook` and `/meta/*` to the internet. |
| prometheus, grafana | optional compose profile |

Memory limits, restart policy, Mac sleep settings, the outside uptime probe and nightly backups are in the Docker guide. If Meta unsubscribes the app, the subscription check resubscribes within an hour (§8.8); `mc resubscribe` does the same at once.

Hosted: N ≥ 2 app replicas; managed Postgres with a standby and 14-day backups; secrets from the platform's secret manager.

## 7. Data model

The job queue is **River** (https://riverqueue.com), a Go library that keeps jobs in its own Postgres table (`river_job`). We use its public API only: transactional insert, queues, periodic jobs. We do not write to `river_job` directly. For step work, a River job is only a wake-up signal; the `runs` row is the single record of where a step stands.

| Table | Key columns | Purpose |
|---|---|---|
| users | id, google_sub (uk, nullable), email (uk), password_hash (self-host admin) | sign-in |
| workspaces | id, owner_id → users | billing unit (hosted) |
| ig_accounts | id, workspace_id, ig_user_id (uk), username, picture_url, token_enc, token_expires_at, status, last_subscribed_ok, connected_at | one row per connected account; `last_subscribed_ok` is the last check that saw it subscribed |
| workflows | id, ig_account_id, media_id, draft_steps (jsonb), live_steps (jsonb), keywords, dm_keyword, status (draft, active, paused, unpublished), published_at | one row per reel; **unique (ig_account_id, media_id)** |
| contacts | id, ig_account_id, ig_user_id, username, window_until, last_run_at | a person per account; **unique (ig_account_id, ig_user_id)**. The person id in a comment (`from.id`) and in a DM (`sender.id`) is the same (observed for 10 of 10 people, §12.1). |
| comments | comment_id (pk), ig_account_id, media_id, contact_id, text, payload (nulled after 3 days), commented_at (Meta's timestamp), received_at, outcome (matched, repeat, repeat_moved, repeat_resent, no_workflow, own, no_keyword) | every comment; the ledger's first row |
| runs | id, workflow_id, comment_id (nullable), steps (jsonb copy), ig_account_id, contact_id, origin (comment, dm), state, step, attempt, greeting_resent (bool), limit_kind, created_at, due_at, dispatched_at, call_started_at, button_sent_at, expired_by (empty, `deadline` or `unpublish`) | the queue of work and the single record of a step; unique (workflow_id, contact_id); partial index (ig_account_id, limit_kind, created_at) where state = 'Queued' |
| run_steps | run_id, step, attempt, state (sent, skipped, failed, uncertain), meta_error_code, meta_error_subcode, done_at | the ledger's action rows; unique (run_id, step, attempt) |
| run_events | id, run_id → runs, step, attempt, kind (throttle, pause_account, retry, check), code, subcode, at | one row per throttle, account pause, retry or delivery check, so no code is lost when one attempt is throttled twice; a step's `retry` rows count toward the retry cap (6) |
| message_dedup | mid (pk), seen_at, routed_at | taps and DMs; `routed_at` is set by the route job (T2), so a replayed job changes nothing; deleted after 48 h. Separate from `comments` because comments are kept 14 days and messaging keys only 48 h. |
| rate_buckets | (ig_account_id, limit_kind) pk, rate, ceiling, next_slot, paused_until, backoff_level, busy_clean_hours, hour_started_at, hour_released, hour_backlog_left, hour_throttled, ramp_hold_until | limit_kind `all` is the account-wide pause; the `hour_*` columns are the dispatcher's bookkeeping for the current hour (the ramp, §8.6), `ramp_hold_until` is the end of the 24 h hold after a throttle. Six rows are created when an account connects. |
| dead_letters | id, payload, error, received_at | webhook entries that could not be stored; 14 days |
| sessions | id (pk, the `mc_session` cookie), user_id → users, workspace_id → workspaces, csrf, created_at, last_seen_at | admin sign-in; idle expiry 7 days; `csrf` is the token every write carries (§9.5) |
| login_failures | key (`email:…` or `ip:…`), at | the login limit (§9.5); the limiter counts only its 15-minute window; retention deletes rows after 1 day (§4.2) |
| oauth_states | state (pk), session_id → sessions, created_at | Instagram Login `state`: single use, bound to the session that started the connect |
| deletion_requests | code (pk), ig_account_id (nullable), ig_user_id, status, created_at | Meta data-deletion callbacks; `code` is the confirmation code on the status page (§9.1) |
| river_job | River's own schema | args carry run_id and attempt |

Migrations 0004 to 0007 add `run_events`, `message_dedup.routed_at`, the web tables above (`sessions`, `login_failures`, `oauth_states`, `deletion_requests`), the `ig_accounts` profile columns, the `draft` workflow status, and the retention indexes (on `runs`, `contacts`, `comments`, `message_dedup`, `dead_letters`, `run_events`, `sessions`, `login_failures` and `oauth_states`; indexes are in the migration files, not listed here).

Run states: Queued, Held, Dispatched, Calling, Waiting, Done, Failed, Expired (§8.5). The step's bucket is read from the step table (§8.4), not stored.

Terms: `ig_user_id` is the person's Instagram-scoped id; `mid` is Meta's message id.

## 8. Processing

### 8.1 Transactions

| Tx | Where | Steps |
|---|---|---|
| T1 | ingest, per webhook | Verify `X-Hub-Signature-256`. Then, for each entry, in its own savepoint: echo of a message (`is_echo`) → dropped; comment → insert into `comments` (`ON CONFLICT DO NOTHING` is the dedup); tap or DM → insert into `message_dedup`; if new, enqueue a `route` job. An entry that fails to parse or store goes to `dead_letters` with an alert. Commit, then 200. Only a database that cannot commit at all returns 503. |
| T2 | `route` job | Upsert the contact by (account, ig user id). Comment: apply §8.2, set `comments.outcome`, insert a run with `comment_id` and enter the first step (§8.4). On the unique key: a run with this same `comment_id` (a retried route job) → nothing changes; a run that Failed or Expired before the link was sent, not by unpublish → point it at the new `comment_id`, attempt + 1, enter the first step; a run Queued or Held on the private-reply greeting → point it at the new `comment_id`, deadline from the new `commented_at`, place kept, outcome `repeat_moved`; a run Waiting on the greeting with `button_sent_at` ≤ now − 1 h and `greeting_resent` false → point it at the new `comment_id`, set `greeting_resent`, attempt + 1, `enqueue` the greeting, outcome `repeat_resent` (a tap on the first button still counts, `advance` row 1); any other run → outcome `repeat`. Tap, picker tap or DM: §8.2, then `advance` (§8.4). A unique-key conflict with a route job running at the same time fails the job, and River retries it. |
| T3 | dispatcher, every second | Move due runs from Queued to Dispatched within each bucket's rate and insert their step jobs (§8.6). |
| T4a | step job, before the call | Lock the run. Proceed only if: state is Dispatched and `attempt` matches the job; the step's deadline (§8.4) is in the future; the workflow is active; the contact exists; no `paused_until` covers the account or bucket. Then set state Calling and `call_started_at`. Commit. If a check fails, Meta is not called: deadline passed → the step's rule (§8.4); workflow paused → `enqueue` (Held); bucket paused → Queued with its place kept; workflow unpublished or contact deleted → Expired. |
| T4b | step job, after the call | Only if `state = 'Calling' AND attempt = $attempt`: write `run_steps` and apply the Outcome (§8.4). Otherwise do nothing: a tap or the sweeper has already moved the run. |

The Meta call sits between T4a and T4b and has a 30 s deadline. Only a run in state Calling can have an unknown result.

### 8.2 Routing rules

- A comment is matched **only** by `entry.id` (the account) and `media.id` (the reel). Never by caption, never by "latest reel".
- Comments by the account itself are ignored (outcome `own`).
- A comment on a reel whose workflow is active or paused creates a run (Held if paused). A comment on a reel with no workflow, or a draft or unpublished one, is stored with outcome `no_workflow`.
- **The window.** `contacts.window_until` is set to the person's own message or tap time + 23 h. Our own messages never set it; their echoes are dropped in T1.
- **Taps.** The button payload carries `run_id` and `step`. The router accepts a tap only if the run's account is `entry.id` and the run's contact is `sender.id`. Meta signs the webhook, and only buttons Meta delivered produce taps. An accepted tap updates the window, then calls `advance`.
- **DM keyword.** A DM updates the window. If its text matches a DM keyword, the router counts the active reels of this account that use it:
  - one → `advance` on the person's run for that reel (created if missing, origin `dm`);
  - several → send a **reel picker** over the Send API: a carousel with one card per reel (thumbnail, caption excerpt, "Get the link" button), newest 10 at most.
- **Picker tap.** Each card's payload carries the workflow id and the time it was issued. The router accepts it only if the account is `entry.id`, it was issued less than 23 h ago, and the workflow is still active. Then `advance` on the person's run for that reel (created if missing, origin `dm`).
- Reels never mix: a comment selects its reel by media id; a DM selects a reel only when exactly one active reel uses the keyword, or when the person picks it.

### 8.3 Queues and actions

Each action is a River **job kind** (`private_reply`, `send_link`, …) in a River queue of the same name. Waiting work lives in `runs`, not in River: River only holds jobs the dispatcher has released, so its queues stay short. River unique jobs are not used; the attempt check in T4a already stops a duplicate job from acting. Adding an action type adds a job kind, not infrastructure.

```go
type Action interface {
    Kind() string                       // River job kind and queue name
    Limit() LimitKind                   // which rate bucket it spends
    WaitsForTap() bool                  // from the step table
    Validate(cfg json.RawMessage) error // checked before publish
    Run(ctx context.Context, r *Run, cfg json.RawMessage) Outcome
}
```

### 8.4 Steps, outcomes and `advance`

#### The step table

Every step a run can be on is one row of this table. The dispatcher, T4a and the sweeper read every deadline and rule from it and from nowhere else.

| Step | Bucket (§8.6) | Deadline | Waits for a tap | No free slot in time, or deadline passed |
|---|---|---|---|---|
| Greeting, window closed | private_reply | `commented_at` + 6.5 days | yes | waits in line; at the deadline → Expired |
| Greeting, window open (no button) | send_api | `window_until` | no | window closed and `commented_at` + 6.5 days still ahead → back to the private_reply line, place kept; else → Expired |
| Delivery check (after a DM greeting with an unknown result) | conv_read | `window_until` | no | → Uncertain, run Failed |
| Public reply | comment_reply | due + 60 s | no | → Skipped, run continues |
| Follow check | profile_read | due + 5 s | no | → replaced by the follow ask |
| Follow ask | send_api | `window_until` | yes | → Expired |
| Link | send_api | `window_until` | no | → Expired |
| Waiting for a tap (after any step that waits) | — | `button_sent_at` + 7 days | — | → Expired |

#### Entering a step

Every move to a step goes through one function, `enqueue(run)`. It picks the step's row (the greeting row depends on whether the contact's window is open) and sets `limit_kind` and `due_at`. It then sets state **Held** if the workflow is paused, **Queued** otherwise. For a step with a short deadline (public reply, follow check), it looks at the bucket first: if the next free slot, after the runs already queued there, is later than the deadline, the step's last-column rule applies at once.

#### Outcomes

Step jobs run with River `MaxAttempts = 1`; the Outcome decides every retry. **Retry only where Meta refuses duplicates:** private replies, and read calls, which send nothing. Exception: each step may set `retries` (0–5, default 0). A step that ends Uncertain is then sent again that many times, with the normal backoff; the person may get the message twice.

| Outcome (applied in T4b) | Effect on the run |
|---|---|
| Next | step sent; → Waiting if the step waits for a tap, else `enqueue` the next step |
| Done | run → Done |
| Skip | step skipped; `enqueue` the next step |
| Throttle | raise the bucket's `paused_until` (§8.6); run → Queued with its place kept |
| Pause account | raise the account's `all` row (§8.7); run → Queued with its place kept |
| Retry | run → Queued, attempt + 1, `due_at = now + backoff`, place kept. Only for the greeting sent as a private reply and for read calls (§8.7). |
| Check | DM greeting result unknown and `greeting_resent` false: step uncertain; run → Delivery check, `due_at = now + 30 s`. The check reads the conversation: our greeting is there → greeting sent, `enqueue` the next step; not there → set `greeting_resent`, `enqueue` the greeting again (once); read error → Retry. |
| Uncertain | step uncertain; run → Failed. Every Send API message with an unknown result, except a DM greeting not yet re-sent (Check). Replay as in §4.1 item 9. |
| Fail(code) | step failed; run → Failed |

#### `advance(run, event)`

`advance` handles taps, picker taps and DM keywords, with the run row locked. **A tap proves its step was delivered**: only a delivered button can be tapped.

| Event and run | Effect |
|---|---|
| Tap for step s = `run.step`, run in Queued, Held, Dispatched, Calling, Waiting, Failed, or Expired not by unpublish | record step s sent; attempt + 1 (a late T4b then does nothing); `enqueue` the next step |
| DM keyword or picker tap, run Queued or Held on the greeting, window now open | `enqueue` the greeting again: it moves to the Send API row (no button) |
| DM keyword or picker tap, run Waiting on step s | counts as the answer to step s; `enqueue` the next step |
| DM keyword or picker tap, run Failed or Expired before the link was sent (not by unpublish), or no run yet | new attempt at the first step after the greeting (or a new run with origin `dm` starting there) |
| anything else (tap for another step; Done; link already sent or uncertain; DM while a call is in progress; expired by unpublish) | no change; logged |

Comparing the event's step with `run.step` means a second tap, an old button or a DM can never skip a queued link or re-send a greeting.

### 8.5 Run states and the sweeper

- States: Queued → Dispatched → Calling → (Waiting →) next step … → Done. Held: the run's workflow is paused. End states: Done, Failed, Expired.
- Pausing a workflow takes a lock on the workflow row and moves its Queued runs to Held; resuming moves them back. `created_at` is unchanged, so they keep their place, and the dispatcher never sees Held runs.
- The dispatcher releases only runs whose deadline is in the future; T4a checks it again at the moment of the call.
- The sweeper runs every minute (one replica at a time, §5.3):
  - Queued, Held or Waiting past its deadline → the step's rule (§8.4);
  - Dispatched for more than 2 minutes (the job never started the call) → attempt + 1, back to Queued with its place kept;
  - Calling for more than 2 minutes (the worker died during the call) → private-reply greeting or read call: Retry; DM greeting not yet re-sent: Check; other Send API message: "delivery uncertain", run Failed.

A private-reply greeting can be retried because Meta refuses a second private reply to the same comment ("already has a reply", seen once in the prototype's logs), which T4b records as sent (§8.7). If that refusal is not recognised, the run fails and the person's tap on the delivered greeting repairs it (§8.4).

### 8.6 Pacing and per-account order

Runs wait in `runs` (state Queued) in arrival order (`created_at`). The **dispatcher** is a River periodic job that runs every second, one replica at a time (§5.3). On each tick:

1. One query finds the buckets that have due Queued runs (partial index, `due_at` ≤ now) and are not covered by a future `paused_until` on the bucket or on the account's `all` row.
2. For each such bucket, in its own transaction, it locks the bucket row.
3. It releases the runs whose turn has come at the bucket's rate, within the account's share of calls in progress (§3.2). Unused time is never saved up: an idle bucket releases at most one run in its first tick.
4. It takes the next runs of that account and limit_kind in arrival order, skipping rows other transactions hold and runs past their deadline, sets them Dispatched, inserts their step jobs, and moves the bucket's `next_slot` forward by the number actually released. One account's error cannot stop the tick.
5. Accounts are visited round-robin.

Effects:
- First in, first out per account, and one account's backlog or pause never blocks another's dispatch.
- Throttle and pause are writes to `paused_until`. There is no rescheduling of a backlog. T4a checks it too, so jobs already released stop.
- The waiting time shown to the creator is an estimate: place in line ÷ rate.

#### Pauses and backoff

All pauses live in `rate_buckets.paused_until`; the `all` row pauses a whole account. T4b may only raise it. One backoff function doubles from a base to a cap for each error class:

| Class | Base → cap |
|---|---|
| throttle (codes 4, 17, 32, 613, 80002) | 90 s → 600 s |
| temporary block (368) | 24 h, fixed |

#### Greeting ramp

For the `private_reply` bucket only:
- Start at 200/h.
- The dispatcher adds 1 to `busy_clean_hours` for each hour in which the bucket released at its full rate with backlog left over and got no throttle. Every 24 such hours, the rate rises by 50/h, up to `ceiling` (a creator setting, default 750/h, never above 750/h). An idle account never climbs.
- On a throttle on this bucket: halve the rate (minimum 100/h), reset `busy_clean_hours`, pause the bucket by the backoff above, and hold the rate for 24 h.
- The queue view shows the current rate, the ceiling and the last throttle.

#### The four buckets per account

| limit_kind | Rate | Used by |
|---|---|---|
| private_reply | 200/h start, ramp to ceiling ≤ 750/h | greeting when the window is closed |
| send_api | 100/s, within the account's share of calls in progress | greeting when the window is open, link, follow ask, reel picker |
| comment_reply | 80/h, best-effort | public reply |
| profile_read | 200/h (`limits.yaml`) | follow check: User Profile API field `is_user_follow_business` |
| conv_read | 2/s (Conversations API) | delivery check: our latest messages in the thread with this person |

### 8.7 Errors

The outcome comes from `error.code` and `error_subcode`. Message text is only logged, with one temporary exception below. The ledger shows each code in plain words. All scopes are per account; the `X-App-Usage` header above 80% raises an operator alert.

| Code | Subcode | Outcome | Scope |
|---|---|---|---|
| 4, 17, 32, 613, 80002 | any | Throttle (and ramp cut on `private_reply`, §8.6) | that account's bucket |
| -1 | "already has a reply" | private-reply greeting: treat as sent. Until the subcode is known (§12.2), matched on code -1 plus the message text. | run |
| 100 | 2534001, 2534014 | Fail ("person unavailable": conversation deleted, or user not found) | run |
| 368 | any | Pause account 24 h; alert | account `all` row |
| 190 | any | Fail; Pause account until the token is refreshed or the account reconnected; alert | account `all` row |
| 10, 200, 230 | any | Fail; alert | run |
| 551 | any | Fail ("person unavailable") | run |
| 1, 2 | any | read call or private-reply greeting: Retry. DM greeting not yet re-sent: Check. Other Send API message: Uncertain (a private reply that returned code 1 was delivered, §12.1; we assume the same can happen on the Send API). | run |
| HTTP 5xx with no Graph error, or timeout | — | read call or private-reply greeting: Retry. DM greeting not yet re-sent: Check. Other Send API message: Uncertain. | run |
| any other | any | Fail | run |

### 8.8 Subscription check and comment backfill

- Every hour (one replica at a time, §5.3), a job reads `subscribed_apps` for each connected account and the app's own webhook subscription, and resubscribes what has dropped. `mc resubscribe` runs the same check at once. Whether the per-account read shows an app-level unsubscribe is open (§12.2).
- After a resubscribe, a one-off backfill lists comments on reels with active or paused workflows from `last_subscribed_ok` − 1 h (Meta unsubscribes after 1 h of failures), and stores them through the T1 path; `comment_id` makes the overlap harmless. Each comment keeps Meta's `commented_at`, so the 6.5-day deadline still holds. Backfilled comments join the back of the line.
- Taps and DMs are not backfilled (the Conversations API allows 2 calls/s). A run whose tap was lost stays Waiting; the person recovers it by tapping again or sending the DM keyword (§8.4), otherwise it expires after 7 days.
- `mc replay-dead-letters` sends stored dead-letter entries back through T1 after a fix: all comments, and messaging entries less than 48 h old (older ones would pass the messaging dedup).

### 8.9 Scenarios

Every rule in §8 was checked against these timelines on 4 Dec 2026, and each one becomes an automated test before launch. A new edge case becomes a new row.

| # | Timeline | Expected result | Rules |
|---|---|---|---|
| S1 | Comment → greeting → tap → follow check says follows → link | Done; one greeting, one link | §8.4 |
| S2 | Same, but follow check says not following → follow ask → tap "Done" | Link sent whatever the answer; Done | §4.1 item 5 |
| S3 | Follow check has no free slot within 5 s | Follow ask sent instead; no check | step table |
| S4 | Public-reply bucket full when the reply is due | Reply skipped "skipped (pace)"; run continues | step table |
| S5 | Person taps while the greeting call is still in Calling | Greeting recorded sent; next step queued; the late T4b does nothing | `advance` row 1, T4b guard |
| S6 | Greeting returns code 1 but was delivered → Retry → Meta says "already has a reply" → person taps the first button | Retry recorded as sent; the tap matches run and step, run moves on | §8.7, `advance` row 1 |
| S7 | As S6, but the refusal text is not recognised | Run Failed; the tap still recovers it | §8.5, `advance` row 1 |
| S8 | Person taps the same button twice | Second tap: step already passed → no change | `advance` row 5 |
| S9 | Person taps the old greeting button while waiting on the follow ask | Step mismatch → no change | `advance` row 5 |
| S10 | Greeting is days back in line; person DMs "LINK" | Window open → greeting goes as a DM, no button, then next step | `advance` row 2 |
| S11 | Greeting sent as a DM returns code 1; it did not arrive | Delivery check after 30 s finds no greeting → greeting sent once more; a code 1 on that re-send → Uncertain, Failed | §8.4 Check, §8.7 |
| S12 | Greeting moved to the DM path, then the window closes before it is sent | Back to the private-reply line, place kept, if `commented_at` + 6.5 days is ahead | step table |
| S13 | Window closes while the link is queued | Link Expired; a later DM "LINK" opens a window and tries the link again | step table, `advance` row 4 |
| S14 | Person DMed 3 h ago, then comments on another reel | Greeting as a DM at once, then next step | §4.1 item 13 |
| S15 | Second comment while the greeting is still in line, or was sent less than 1 h ago, or is being sent | In line: greeting moves to the new comment, place kept, one greeting; otherwise logged "repeat", nothing sent | T2 |
| S16 | Second comment after the run expired before the link | Run restarts on the new comment with a new greeting | T2 |
| S17 | Second comment after Done | Logged "repeat" | T2 |
| S18 | Workflow paused with runs queued; new comments arrive; then resumed | All wait in Held, new ones included; resume keeps arrival order | `enqueue`, §8.5 |
| S19 | Workflow paused while a greeting is in Calling | Call finishes and is recorded; next step goes to Held | T4b, `enqueue` |
| S20 | Person taps while the workflow is paused | Step recorded sent; next step goes to Held | `advance` row 1, `enqueue` |
| S21 | Pause lasts past a held greeting's deadline | Sweeper expires it | §8.5 |
| S22 | Workflow unpublished; person later DMs "LINK" or comments | Runs Expired; DM → no change; comment → `no_workflow` | §8.2, `advance` row 5 |
| S23 | Code 4 on the greeting bucket of account A | A's greeting bucket paused, rate halved; account B unaffected | §8.6 |
| S24 | Two replicas start the dispatcher tick at the same time | One takes the advisory lock; the other exits | §5.3 |
| S25 | DM "LINK" where 3 reels use LINK; person taps Reel B's card; another taps a 2-day-old card | Picker sent; Reel B run created after the greeting; old card rejected | §8.2 |
| S26 | Our greeting text says "DM me LINK"; Meta sends its echo | Echo dropped in T1; no window, no keyword | T1 |
| S27 | App unsubscribed for 2 h, then resubscribed | Comments from the gap backfilled once; deadlines from `commented_at` | §8.8 |
| S28 | A tap is lost during the outage | Run stays Waiting; a second tap or a DM "LINK" recovers it; else Expired after 7 days | §8.8, `advance` rows 1 and 3 |
| S29 | Worker dies during the link call | After 2 min: "delivery uncertain", Failed; creator may Replay | §8.5 |
| S30 | Meta data-deletion callback for a person with a queued run | T4a finds no contact → Expired; Meta is not called | T4a, §9.5 |
| S31 | Person DMs "LINK" while waiting on the follow ask | Counts as the answer → link | `advance` row 3 |
| S32 | Person DMs "LINK" while the greeting call is in Calling | No change; the greeting arrives with its button | `advance` row 5 |
| S33 | Greeting sent as a DM returns code 1, but it did arrive | Delivery check finds it → greeting recorded sent, next step; no second greeting | §8.4 Check |
| S34 | Greeting sent 2 h ago, not tapped (it sits in message requests); person comments again | Greeting sent once more as a private reply to the new comment; a third comment → "repeat"; a tap on either button moves the run on | T2, `advance` row 1 |
| S35 | Private-reply greeting returns code 1 seven times in a row | Retried after attempts 1–6, each logged in `run_events`; the 7th failure → Fail(1), run Failed | §8.4 Retry, §8.7 |
| S36 | The route job of one DM (same `mid`) runs again after it committed | No change: the run advanced once; `message_dedup.routed_at` is set | T2 |
| S37 | Greeting-only workflow; run Expired before the link; person DMs the keyword, later comments | DM → no change, run stays Expired; the comment restarts it, outcome `matched` | `advance` row 5, T2 |
| S38 | Two throttles on one greeting attempt | Two `run_events` rows of kind `throttle` with code 4; one `run_steps` row for the attempt | §8.4 Throttle, §8.6 |
| S39 | Workflow unpublished, then published again; a person who commented before comments again | Publish sets the workflow active and turns the runs Expired by `unpublish` into Expired by `deadline`; the new comment restarts the run with a new greeting, outcome `matched` | §4.1 item 6, R57, T2 |
| S40 | The link call returns code 1 ("delivery uncertain", run Failed); the creator presses Replay | A new attempt (attempt + 1) at the link only; greeting and follow check are not sent again; the run finishes Done | §4.1 item 9, §8.4 Uncertain |
| S41 | "Reset test commenter" while the greeting call is in Calling | Refused ("a message is being sent right now"), nothing changes; the call is recorded. A reset after it deletes the run, keeps the contact and the comment's outcome; the next comment starts a fresh run | §4.1 item 8 |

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
| `GET /api/queues` | backlog, estimated wait, rate and health per account |
| `GET /metrics`, `GET /healthz` | Prometheus; liveness |

### 9.2 Packages

`cmd/mc`, `internal/{ingest,router,dispatch,engine,actions/*,meta,store,web,observe}`.

### 9.3 Observability

- Creator: ledger, queue view, account health.
- Operator: Prometheus metrics, JSON logs with comment id and run id.
- Alerts: webhook 5xx for 2 min; uptime probe failing; account resubscribed; dead letters; dispatcher lag > 10 s; "delivery uncertain" above 0.1% of Send API messages; token expiring in 7 days; `X-App-Usage` > 80%; account paused (codes 190, 368); inbox guard.

### 9.4 Limits file

`limits.yaml` holds only the numbers the code reads: the *enforced* rows of §3.1 and the §3.2 defaults. Their quotes, URLs and check dates stay in §3 of this document, which is checked by hand before each release. Messaging limits have no usage header; the error codes in §8.7 are the runtime signal.

### 9.5 Security

- **Webhooks:** every POST is verified with `X-Hub-Signature-256` and the app secret before anything is stored. Taps and picker taps are trusted only through this check plus the account and person checks in §8.2.
- **Exposure:** only `/webhook` and `/meta/*` are public. Self-host: the UI, `/api` and `/metrics` listen on localhost; remote access goes through Cloudflare Access or a VPN. The admin login is rate-limited.
- **API access:** every `/api` route requires a session and CSRF protection on writes. Every query is scoped to the session's workspace; ids from another workspace return 404.
- **Tokens:** encrypted with AES-GCM. Self-host: the key comes from the `MC_TOKEN_KEY` environment variable. Hosted: from the platform's secret manager. Tokens are never logged; a refresh job renews them 7 days before expiry.
- **Meta callbacks:** `/meta/deauth` and `/meta/delete` verify Meta's `signed_request`. Deauthorize pauses the account and deletes its token. Data deletion removes that person's contact, comments, runs and ledger rows; T4a then finds no contact, so nothing more is sent. Backups age out within 14 days.

### 9.6 Builder UI

Screens: Reels grid · Workflow editor (reel pinned in the header, trigger plus actions 1–4, the follow gate shown inside its action, DM keyword field showing which other reels share it, phone preview) · Review & publish · Ledger (with the Test run filter) · Queue view · Settings.

### 9.7 Editions

| | Open source | Hosted (paid) |
|---|---|---|
| Runs | Docker Compose, one app container | N ≥ 2 app replicas, managed Postgres + standby |
| Sign-in | one admin login | Google |
| Meta app | the creator's own app in development mode (unconfirmed for this use; §12.2 also covers the fallback) | one app with Advanced Access through App Review and Business Verification (https://developers.facebook.com/docs/app-review), started in week 1 of the build |
| Price | free | flat, not per contact |

### 9.8 Upgrades

Migrations add columns and tables first and remove old ones in a later release, and avoid any lock held longer than 1 s. `migrate` runs before the new app starts; ingest keeps answering during the switch. River's version is pinned and upgraded with its own migrations.

## 10. Alternatives considered

| Option | Rejected because |
|---|---|
| Evolve the Python prototype | Weak points 1–3 are patchable, but many accounts, the UI, the ledger and per-account pacing replace most of it. Go produces one static binary for self-hosters, and River provides transactional insert and periodic jobs. What carries over: the Meta call shapes in `server.py` and the backoff values. |
| Rust | The work waits on the network and on Meta, so Rust's lower memory would not change the pod size (estimate). |
| Redis or Kafka for queues | Handing work from Postgres to a second system cannot be one transaction. Adds 300 MB–1 GB RAM (estimate). |
| Reserve a send time per job at enqueue | Needed 7 repair rules (throttle shift, give-back, pause re-slotting) and direct writes to River's table. Pulling due runs at dispatch time needs none of them. |
| Step state in both `runs` and River jobs | A job could start after the run was given up and still send. The run row is the only record; the job is a wake-up signal (§7, §8.1). |
| Deadlines per bucket, or stored on each run | A run waiting for a tap had no window yet and expired at once. One step table holds every deadline (§8.4). |
| A tap token per attempt, and a pending-tap note | A retried greeting replaced the token in the button the person already had. A tap now proves delivery of its step (§8.4). |
| Relying on River's leader to run periodic jobs once | The leader only inserts them; any replica runs them. An advisory lock per job kind does it (§5.3). |
| A direct mode (link inside the greeting, no button) | The prototype showed taps open the window (§12.1). Kept as the fallback if Meta changes this: the link goes into the greeting and the follow gate is dropped. |
| Two person ids and a contact-merge rule | The person id is the same in comments and DMs (§12.1). |
| Signing picker payloads | Meta signs the webhook and only delivers taps on buttons it sent; account, age and workflow checks cover the rest. |
| Reconciling every uncertain send through the Conversations API or echoes | Done for the DM greeting only (§8.4 Check), where a lost greeting strands the person. For links and follow asks: under 0.1% of Send API messages, Replay exists, and taps already resolve uncertain follow asks. |
| Backfilling taps after an outage | Needs the 2/s Conversations API and content matching, for a loss not yet measured. |
| A table per action queue | Schema migration for every new action. |
| Numbered workflow versions | Each run already copies its steps; draft and live columns cover editing. |
| SQLite (WAL) | Single writer; the hosted edition runs several processes. |
| Answer 200 before writing | Loses events on a crash. |
| Newest-first backlog | Early commenters would wait longer than later ones and the wait would be unpredictable; first in, first out gives each commenter a stable estimate (§13). |
| Matching by caption or "latest reel" | A comment on an older reel would trigger the newest reel's workflow. |
| One DM keyword per account | Simpler, but creators reuse "LINK" across reels. The reel picker keeps one keyword and lets the person choose. |
| App-wide pause on code 4 | Messaging limits are per account; one account's error would pause all. The usage header raises an alert instead. |
| A ramp for the follow-check rate | New machinery for an undocumented limit; the follow ask keeps the gate's intent when the check has no room. |
| Continuous comment polling | The hourly subscription check plus a one-off backfill covers outages (§8.8). |
| Node-based canvas builder | A trigger plus 3 linear actions covers the planned actions. |
| Pooling limits across accounts | Meta's messaging limits are per account. |
| Ramp by calendar days, or open-ended adaptive pacing | Calendar days let an idle account reach 750/h untested; open-ended probing risks Meta's temporary block (code 368). The ramp counts busy, throttle-free hours and is capped (§8.6). |
| Retry Send API messages after a timeout | Can send a link twice. Shown as "delivery uncertain" instead. |
| Caching follow status | Goes stale; the follow ask keeps the gate's intent when the check has no room. |
| Local spool file for ingest | A second durability path; 503 plus Meta's retries cover a Postgres outage under 1 h (§3.1). |
| A `--role` flag to split ingest, worker and web | No measurement needs it yet. |

## 11. Risks and mitigations

| Risk | Mitigation |
|---|---|
| Meta's numbers change or contradict | `limits.yaml`, with §3 quotes and URLs checked each release; stricter value where pages disagree |
| Throttles or a temporary block on a creator's account | start at 200/h; climb only on busy throttle-free hours; halve on a throttle; pause the account on code 368; T4a re-checks the pause before every call |
| Sending outside Meta's 24 h or 7-day rules | deadlines from one step table, checked at the moment of the call (T4a), with a 1 h margin on the 24 h window |
| Meta stops letting a tap open the window | observed working on 3 Dec 2026 (§12.1); re-checked in the first deploy. Fallback: link inside the greeting (§10). |
| "Already has a reply" not recognised | the run fails safely (Meta never sends twice) and the person's tap repairs it (§8.5) |
| Host down for ~1 h → Meta unsubscribes the app | write-then-200; restart and healthcheck; named tunnel; uptime probe; hourly subscription check; comment backfill (§8.8); hosted: ≥ 2 replicas |
| The per-account check does not show an app-level unsubscribe | the check also reads the app's own subscription; confirmed in the first deploy (§12.2); webhook-silence alert as a backstop |
| Taps lost during an outage | runs stay Waiting; the person taps again or DMs the keyword; the ledger shows them as waiting |
| Hosted: one Meta app for every creator, so one outage unsubscribes all of them | ≥ 2 replicas in separate zones; alert in 2 min; subscription check and backfill for all accounts |
| Backlog longer than 7 days on one account | ramp; DM fallback prompt at 24 h estimated wait; open-window rule; first in, first out; the creator sees the backlog and the estimated wait |
| 72k-message inbox display limit | inbox guard alert |
| Link sent twice after a crash during the call | never retried automatically; "delivery uncertain" in the ledger; alert above 0.1% |
| One bad webhook entry | savepoint per entry; dead-letter row; batch still answered 200; `mc replay-dead-letters` after a fix |
| Development-mode apps not allowed for self-host | open (§12.2) |
| Token expiry (60-day tokens) | refresh job; alert 7 days ahead; pause on code 190 until refreshed |
| Cross-workspace data access | every query scoped to the session's workspace (§9.5) |
| Forged webhooks, callbacks or taps | signature checks on webhooks and callbacks; account and person checks on every tap (§8.2, §9.5) |
| Personal data | retention (§4.2); deletion callback; encrypted tokens |
| App Review delays the hosted edition | start in week 1 of the build; self-host works without it |
| Capacity estimates wrong | load test before launch (§5) |
| An edge case not in §8.9 | add it as a scenario and a test; the design stays frozen |

## 12. Open questions

### 12.1 Answered from the prototype's logs

Checked on 4 Dec 2026 in the logs of 3 Dec 2026, without sending anything ([evidence](review/round-5/platform_evidence.md)):

| Question | Answer |
|---|---|
| Is the person id in a comment webhook the same as `sender.id` in DMs? | Yes for 10 of 10 people checked; 126 DM senders also appear as commenters. |
| Does Meta reject a second private reply to the same comment? | Yes: code -1, "The comment you are trying to reply to, already has a reply." (seen once) |
| Does Meta send code 1 or 2 after a message was delivered? | Yes: a private reply returned code 1 and was delivered (seen once). |
| Does a button tap open the 24 h window? | Observed yes: 232 follow-up messages sent after taps without a window error. Re-checked in the first deploy. |
| What refusals did the prototype get? | 2534001 means "conversation archived or deleted", not a rate refusal. Throttles came as code 4. |

### 12.2 Still open

Answered before the build where possible, and at the latest in the first deploy:

1. Which Meta limit applies to the follow check (`is_user_follow_business`)?
2. Can a self-hoster run their own app in development mode for their own account? If not, what is the fallback (for example, the hosted app receives the webhooks and forwards them)?
3. The exact subcode of "already has a reply" (the prototype's log cut it off at `253402…`).
4. Does an app-level unsubscribe show in each account's `subscribed_apps`, and does re-posting it undo the unsubscribe?
5. Hosted pricing tiers.
6. Which outside action comes first: calendar link or payment link?
7. How soon does a sent DM show in the Conversations API? The delivery check waits 30 s (§8.4 Check); if Meta is slower, a delivered greeting can be sent twice.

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
| 4 Dec 2026 | Greeting rate ramps from 200/h to a ceiling of up to 750/h on busy, throttle-free hours; halves on a throttle |
| 4 Dec 2026 | DM fallback ("DM me LINK") in scope |
| 4 Dec 2026 | Pacing by dispatch-time pull, replacing enqueue-time slots |
| 4 Dec 2026 | The `runs` row is the only record of a step; Calling state before each Meta call |
| 4 Dec 2026 | One DM keyword can map to many reels; a reel picker lets the person choose |
| 4 Dec 2026 | Hosted runs N replicas of the same app container; periodic jobs take an advisory lock |
| 4 Dec 2026 | A person whose 24 h window is open gets the greeting as a normal DM on the Send API path |
| 4 Dec 2026 | Send permission checked at the moment of the call; window stored on the contact |
| 4 Dec 2026 | Button mode only; one person id per account (from prototype logs) |
| 4 Dec 2026 | One step table holds every deadline and no-room rule |
| 4 Dec 2026 | A tap proves delivery of its step; pause is one state (Held); only private replies are retried |
| 4 Dec 2026 | Design frozen; new edge cases become scenarios and tests |
| 4 Dec 2026 | Owner review of scenarios: an uncertain DM greeting is checked and re-sent once (S11, S33); a repeat comment re-anchors or re-sends the greeting once (S15, S34) |
| 4 Dec 2026 | `runs.expired_by` (`deadline` or `unpublish`): `advance` row 4 and T2 must know whether a run expired by unpublish, which restarts differently |
| 4 Dec 2026 | `runs.dispatched_at`: the sweeper's "Dispatched for more than 2 minutes" needs a dispatch time (§8.5) |
| 4 Dec 2026 | `rate_buckets` hour columns and `ramp_hold_until`: the ramp needs the current hour's release count, backlog and throttle flags, and the hold after a throttle (§8.6) |
| 4 Dec 2026 | `run_events` (run_id, step, attempt, kind `throttle`/`pause_account`/`retry`/`check`, code, subcode, at): `run_steps` keeps one row per (step, attempt), so a second throttle on one attempt overwrote the first one's code (S38). Retry is capped at 6 retries; the 7th failure is Fail with its code (S35) |
| 4 Dec 2026 | `message_dedup.routed_at`: set by the message's route job in T2; a replayed route job finds it set and changes nothing (S36) |
| 4 Dec 2026 | `sessions` (id, user_id, workspace_id, csrf, created_at, last_seen_at): admin sign-in keeps a 32-byte random id in the `mc_session` cookie and the session in Postgres, with its CSRF token; idle expiry 7 days (§9.5) |
| 4 Dec 2026 | `login_failures` (key, at): the admin login limit, 5 failed tries per 15 minutes per email and 20 per IP, must hold across restarts and replicas (§9.5) |
| 4 Dec 2026 | `oauth_states` (state, session_id, created_at): Instagram Login's `state` is single-use and bound to the session that started the connect |
| 4 Dec 2026 | `deletion_requests` (code, ig_account_id, ig_user_id, status, created_at): `/meta/delete` returns a confirmation code whose status page Meta links to (§9.1) |
| 4 Dec 2026 | `ig_accounts.username`, `picture_url`, `connected_at`: the account picker and queue view show who is connected and since when |
| 4 Dec 2026 | `workflows.status` also allows `draft` (R56): `POST /api/workflows` creates a draft with `published_at` NULL; publish moves draft, paused or active to active. The router treats draft like unpublished (`no_workflow`); pause, resume and unpublish on a draft answer 409 |
| 4 Dec 2026 | A restart refreshes the run's `steps` copy from the workflow's current `live_steps` (R60): T2 restarting a Failed or Expired run on a new comment, and `advance` row 4 starting a new attempt from a DM keyword. A restart is a new run for the person. Runs in progress and replays keep their own copy (§4.1 item 6) |
| 4 Dec 2026 | Publishing an `unpublished` workflow is allowed (R57): it becomes active, and its runs Expired by `unpublish` become Expired by `deadline` so a later comment restarts them (S39). The editor's shared-DM-keyword warning lists only active and paused workflows, the ones a DM can pick (R59) |
| 4 Dec 2026 | Indexes for retention (migration 0007): `runs (comment_id)`, `runs (contact_id)`, partial `runs (created_at)` for end states, `comments (contact_id)`, `comments (received_at)`, an expression index on a contact's idle time, and the age columns of `message_dedup`, `dead_letters`, `run_events`, `sessions`, `oauth_states`; without them every comment or contact delete scans a whole table at 14M rows. Later indexes on big tables use CREATE INDEX CONCURRENTLY (§9.8) |

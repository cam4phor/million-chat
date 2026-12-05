# Slice 1 Implementation Plan: the run engine and the 34 scenarios

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Go module whose run engine (T1–T4, `enqueue`, `advance`, dispatcher, sweeper, backfill) passes all 34 scenarios of design §8.9 against a fake Meta and a real Postgres.

**Architecture:** One module, packages as in design §9.2. Every rule lives in the design; this plan names the file, the signature and the test for each rule and cites the § instead of restating it. Tests drive the real code through a `scenario.World` harness: real Postgres 17, real River inserts, a fake clock and a fake Meta. Nothing in this slice calls Instagram.

**Tech Stack:** Go 1.27 · Postgres 17 · pgx v5 (`github.com/jackc/pgx/v5`) · River (`github.com/riverqueue/river`, `riverpgxv5`, `rivermigrate`) · goose v3 for our migrations · Docker Compose for the dev database.

**Spec:** [docs/design.md](design.md), draft 7, frozen. Read §1.1, §7 and §8 before Task 1. When this plan and the design disagree, the design wins; record the conflict as a new §8.9 row instead of guessing.

**Out of scope for slice 1:** the real Graph API client, the web UI and `/api`, sign-in, token encryption, `limits.yaml` loading (constants for now), metrics, Meta callbacks other than the data-deletion store function, the app Docker image.

## Global Constraints

- Module path `github.com/million-chat/mc`; binary `cmd/mc`; packages `internal/{clock,model,store,engine,actions,meta,ingest,router,dispatch,scenario}`. `model` holds the shared types and imports nothing internal, so no import cycles.
- Postgres 17. River version pinned in `go.mod`; River tables created only by `rivermigrate`, never by our SQL.
- No SQL calls `now()`. Every time comes from `clock.Clock` and is passed as a parameter, so tests control time.
- Production code never writes to `river_job`. Tests may list and delete jobs through River's client API only.
- Every state change to a run happens with the run row locked (`SELECT … FOR UPDATE`).
- Step jobs: River `MaxAttempts = 1` (design §8.4 Outcomes).
- Rates and timings are constants in `internal/engine/limits.go`, copied from design §3.2 and §8.6: private_reply start 200/h, ramp +50/h per 24 busy hours, ceiling 750/h, floor 100/h; send_api 100/s; comment_reply 80/h; profile_read 200/h; conv_read 2/s; window margin 23 h; greeting deadline 6.5 days; button lifetime 7 days; public-reply slot 60 s; follow-check slot 5 s; delivery check delay 30 s; Dispatched/Calling stuck after 2 min; throttle backoff 90 s → 600 s; code 368 pause 24 h; repeat-comment resend after 1 h; Meta call deadline 30 s.
- Throttle codes: 4, 17, 32, 613, 80002. "Already has a reply": code -1 plus the text `already has a reply` (design §8.7).
- Test names for scenarios: `TestSNN_<Name>` (two digits), one per §8.9 row, in `internal/scenario/sNN_*_test.go`. Task 14 checks all 34 exist.
- Never send anything to Instagram; never read or print any `.env`.

## Review Focus

1. **A webhook batch with one bad entry among many** (Meta sends up to 1,000): every good entry must be stored and the response must still be 200. Test in Task 5.
2. **A tap and a late T4b racing on the same run** from two goroutines: exactly one of them changes the run. Test in Task 9.
3. **Keyword matching on real comment text** ("LINK!", "link 🔥", "Link\n", "linked", "LİNK"): whole word, case-insensitive; "linked" does not match. Test in Task 6.
4. **The same person commenting on two reels of one account**, both with keyword LINK: two runs, each greeting replies to its own comment. Test in Task 6.
5. **Backfilled comments with `commented_at` 6 days old**: the deadline counts from `commented_at`, not from arrival, so the greeting has 12 h left, not 6.5 days. Test in Task 13.

---

## File map

| File | Responsibility |
|---|---|
| `compose.dev.yaml` | Postgres 17 on port 54329 for dev and tests |
| `cmd/mc/main.go` | `mc migrate`, `mc run` (ingest + worker in one process) |
| `internal/clock/clock.go` | `Clock` interface, `System`, `Fake` |
| `internal/store/migrations/*.sql`, `store/migrate.go`, `store/db.go`, `store/models.go` | schema §7, migration runner (goose + rivermigrate), `InTx`, shared row structs |
| `internal/engine/steps.go` | step names, step table §8.4, `NextStep` |
| `internal/engine/enqueue.go` | `Enqueue` (§8.4 Entering a step) |
| `internal/engine/advance.go` | `Advance` (§8.4 table) |
| `internal/model/model.go` | shared types: `Step`, `State`, `LimitKind`, `StepSpec`, `Outcome`, `Run`, `Contact`, `RunStep` |
| `internal/engine/outcome.go` | `Apply` (§8.4 Outcomes) |
| `internal/engine/stepjob.go` | T4a `Begin`, T4b `Finish`, River worker |
| `internal/engine/limits.go` | constants from Global Constraints |
| `internal/meta/meta.go`, `meta/classify.go`, `meta/metafake/fake.go` | Meta interface, §8.7 error → Outcome, scripted fake |
| `internal/actions/{greeting,publicreply,followgate,link,deliverycheck,picker}.go` | one `Action` (§8.3) per file |
| `internal/ingest/webhook.go` | T1 HTTP handler |
| `internal/router/route.go`, `router/match.go` | T2 route job, §8.2 matching |
| `internal/dispatch/{lock,tick,buckets,ramp,sweeper,subscription}.go` | §5.3 advisory lock, T3, §8.6, §8.5 sweeper, §8.8 |
| `internal/scenario/world.go`, `scenario/sNN_*_test.go` | test harness and the 34 scenario tests |

## Shared types (`internal/model/model.go`, created in Task 1, used everywhere)

```go
// internal/clock
type Clock interface{ Now() time.Time }
type Fake struct{ /* mutex + t */ }; func (f *Fake) Advance(d time.Duration)

// internal/model
type Step string // "public_reply" "greeting" "delivery_check" "follow_check" "follow_ask" "link"
type State string // "Queued" "Held" "Dispatched" "Calling" "Waiting" "Done" "Failed" "Expired"
type LimitKind string // "private_reply" "send_api" "comment_reply" "profile_read" "conv_read" "all"
type StepSpec struct{ Kind string; Config json.RawMessage } // runs.steps jsonb: []StepSpec, kinds "public_reply" "greeting" "follow_gate" "link"

type Outcome struct{ Kind string /* Next Done Skip Throttle PauseAccount Retry Check ResendGreeting Uncertain Fail */; Code, Subcode int; Followed *bool }
type Contact struct{ ID, IGAccountID int64; IGUserID string; WindowUntil *time.Time }
type RunStep struct{ RunID int64; Step Step; Attempt int; State string; Code, Subcode int; DoneAt time.Time }
type Run struct{ ID int64; WorkflowID, CommentID *string /*nullable*/; Steps []model.StepSpec; IGAccountID, ContactID int64
  Origin string; State model.State; Step model.Step; Attempt int; GreetingResent bool; LimitKind model.LimitKind
  CreatedAt, DueAt time.Time; CallStartedAt, ButtonSentAt *time.Time; ExpiredBy string /* "", "deadline", "unpublish" */ }
```

`ExpiredBy` is the one column this plan adds to design §7: `advance` row 4 and T2 need to know whether a run expired by unpublish. Add it to §7 when Task 1 lands.

Button payloads: tap `r:<run_id>:<step>`, picker card `p:<workflow_id>:<issued_unix>`.

---

### Task 1: Module, dev database, schema and migrations

**Files:**
- Create: `go.mod`, `compose.dev.yaml`, `cmd/mc/main.go`, `internal/clock/clock.go`, `internal/model/model.go`, `internal/store/{db,migrate,models}.go`, `internal/store/migrations/0001_init.sql`
- Test: `internal/store/migrate_test.go`

**Interfaces:**
- Produces: `store.Open(ctx, url string) (*pgxpool.Pool, error)`; `store.Migrate(ctx, pool) error` (goose up, then `rivermigrate` up); `store.InTx(ctx, pool, func(pgx.Tx) error) error`; `clock.Clock`, `clock.System{}`, `clock.NewFake(t time.Time) *clock.Fake`; env `TEST_DATABASE_URL` (default `postgres://mc:mc@localhost:54329/mc?sslmode=disable`).

- [ ] **Step 1:** Install Go if missing (`brew install go`, expect `go version go1.27`), `go mod init github.com/million-chat/mc`, add `compose.dev.yaml` (service `db`, image `postgres:17`, user/password/db `mc`, port `54329:5432`, healthcheck `pg_isready`). Run `docker compose -f compose.dev.yaml up -d --wait`; expect `db  Healthy`.
- [ ] **Step 2: Write the failing test** `TestMigrate_CreatesSchema`: on a fresh database, `Migrate` succeeds twice in a row, and these hold:
  - every table in design §7 exists, plus `river_job`;
  - `INSERT` of two `workflows` rows with the same `(ig_account_id, media_id)` fails with unique violation `23505`;
  - same for `contacts (ig_account_id, ig_user_id)`, `runs (workflow_id, contact_id)`, `run_steps (run_id, step, attempt)`;
  - `runs` has the partial index on `(ig_account_id, limit_kind, created_at) WHERE state = 'Queued'`.
- [ ] **Step 3:** Run `go test ./internal/store/ -run TestMigrate -v`; expect FAIL (no `Migrate`).
- [ ] **Step 4:** Write `0001_init.sql` from design §7 (columns, keys, the partial index; enum-like columns as `text` with `CHECK`), plus `runs.expired_by text NOT NULL DEFAULT ''`. Implement `Open`, `Migrate`, `InTx`, `clock`. `cmd/mc migrate` calls `store.Migrate`.
- [ ] **Step 5:** Run the test; expect PASS. Run `go vet ./...`; expect no output.
- [ ] **Step 6:** Commit `feat(store): schema from design §7 and migrations`.

### Task 2: Step table and step order

**Files:**
- Create: `internal/engine/{steps,limits}.go`
- Test: `internal/engine/steps_test.go`

**Interfaces:**
- Produces:
  - `type StepRow struct{ Bucket LimitKind; WaitsForTap bool }`
  - `func Row(step Step, windowOpen bool) StepRow` (greeting: windowOpen → send_api, no tap; else private_reply, waits)
  - `func Deadline(step Step, r model.Run, c model.Contact, commentedAt time.Time) time.Time` (§8.4 Deadline column; Waiting uses `ButtonSentAt + 7 days`)
  - `func NextStep(specs []model.StepSpec, cur model.Step, followed *bool) (model.Step, bool)` (false = no next step, run is Done). `follow_gate` expands to `follow_check` then, if `*followed == false`, `follow_ask`; after either comes the next spec. `delivery_check` is followed by the step after `greeting`.

- [ ] **Step 1: Write the failing tests**, table-driven:
  - `TestRow`: 6 rows of the step table; greeting with window open → `send_api`, `WaitsForTap=false`.
  - `TestDeadline`: greeting closed = `commentedAt + 156h`; greeting open, follow ask, link, delivery check = `c.WindowUntil`; public reply = `r.DueAt + 60s`; follow check = `r.DueAt + 5s`; Waiting = `ButtonSentAt + 168h`.
  - `TestNextStep`: specs `[public_reply, greeting, follow_gate, link]`: `public_reply→greeting`, `greeting→follow_check`, `follow_check`(followed=true)`→link`, `follow_check`(false)`→follow_ask`, `follow_ask→link`, `link→(none)`, `delivery_check→follow_check`.
- [ ] **Step 2:** `go test ./internal/engine/ -run 'TestRow|TestDeadline|TestNextStep' -v`; expect FAIL.
- [ ] **Step 3:** Implement. No database access in this file.
- [ ] **Step 4:** Run; expect PASS. Commit `feat(engine): step table §8.4`.

### Task 3: Fake Meta, error classification and the scenario harness

**Files:**
- Create: `internal/meta/{meta,classify}.go`, `internal/meta/metafake/fake.go`, `internal/scenario/world.go`
- Test: `internal/meta/classify_test.go`, `internal/scenario/world_test.go`

**Interfaces:**
- Produces, in `meta`:
  - `type Meta interface { PrivateReply(ctx, acct int64, commentID string, m Message) (Result, error); SendDM(ctx, acct int64, igUserID string, m Message) (Result, error); PublicReply(ctx, acct int64, commentID, text string) (Result, error); FollowCheck(ctx, acct int64, igUserID string) (follows bool, err error); RecentOutgoing(ctx, acct int64, igUserID string, since time.Time) ([]string /*texts*/, error); ListComments(ctx, acct int64, mediaID string, since time.Time) ([]Comment, error); SubscribedApps(ctx, acct int64) (bool, error); Subscribe(ctx, acct int64) error }`
  - `type Message struct{ Text string; Buttons []Button; Cards []Card }`, `type Result struct{ MessageID string }`
  - `type GraphError struct{ HTTPStatus, Code, Subcode int; Message string }` (also used for timeouts: `HTTPStatus: 0, Code: 0`)
  - `func Classify(step model.Step, viaSendAPI, greetingResent bool, err error) model.Outcome` — design §8.7 table, row by row.
- Produces, in `metafake`: `New() *Fake` (implements `meta.Meta`; default: every call succeeds, `FollowCheck` returns true); `Script(kind CallKind, igUserID string, results ...error)` (next calls for that person return these in order, `nil` = success); `SetFollows(igUserID string, v bool)`; `Calls() []Call` with `Call{Kind CallKind; Acct int64; IGUserID, CommentID, Text string; Buttons []Button}`; `MarkDelivered(igUserID, text string)` makes `RecentOutgoing` return it.
- Produces, in `scenario` (full harness; later tasks fill in the parts that call their code):

```go
func New(t *testing.T) *World // fresh database from a migrated template (CREATE DATABASE … TEMPLATE), clock at 2026-12-07T10:00Z, metafake, River insert-only client
func (w *World) Account(name string) int64                       // connected account, ig_user_id = name, buckets created
func (w *World) Reel(acct int64, o ReelOpts) (workflowID, mediaID string)
type ReelOpts struct{ Keywords []string; DMKeyword string; Steps []model.StepSpec; Paused bool } // default Steps: greeting, follow_gate, link
func (w *World) Comment(acct int64, mediaID, user, text string) (commentID string) // signed webhook → T1 → work route jobs
func (w *World) Tap(acct int64, user, payload string)
func (w *World) DM(acct int64, user, text string)
func (w *World) Tick()                    // dispatcher tick, then work every released step job, then route jobs
func (w *World) RunFor(d time.Duration)   // 1 s clock steps calling Tick; sweeper every 60 s
func (w *World) StartStep(runID int64) (finish func()) // T4a now; finish() = Meta call + T4b (for "during the call" scenarios)
func (w *World) RunOf(workflowID, user string) model.Run
func (w *World) Ledger(runID int64) []model.RunStep
func (w *World) Payload(runID int64, step model.Step) string // "r:<id>:<step>"
```

- [ ] **Step 1: Write the failing tests**:
  - `TestClassify` with one case per §8.7 row: code 4 → Throttle; `-1` + "already has a reply" on greeting via private reply → Next; `100/2534014` → Fail; `368` → PauseAccount; `190` → PauseAccount; `1` on greeting private reply → Retry; `1` on greeting via Send API, `greetingResent=false` → Check; same with `true` → Uncertain; `1` on link → Uncertain; `1` on follow check (read) → Retry; timeout on link → Uncertain; code `999` → Fail.
  - `TestWorld_Boots`: `New(t)`, `Account("creator")`, `Reel(...)`; then `w.Tick()` does nothing and `metafake.Calls()` is empty.
- [ ] **Step 2:** Run `go test ./internal/meta/... ./internal/scenario/ -v`; expect FAIL.
- [ ] **Step 3:** Implement `Classify` (a switch over code, then subcode; text only for the -1 case), the fake, and the parts of `World` that Task 1–2 code supports (`New`, `Account`, `Reel`, `RunOf`); the other methods call `t.Fatal("not wired: Task N")` until their task lands.
- [ ] **Step 4:** Run; expect PASS. Commit `feat(meta): §8.7 classification, fake Meta, scenario harness`.

### Task 4: `enqueue`

**Files:**
- Create: `internal/engine/enqueue.go`
- Test: `internal/engine/enqueue_test.go`, `internal/scenario/s03_follow_check_no_slot_test.go`, `internal/scenario/s04_public_reply_full_test.go`

**Interfaces:**
- Consumes: Task 2 `Row`, `Deadline`; Task 1 models.
- Produces: `func Enqueue(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, step Step) error` — design §8.4 "Entering a step": picks the row (window open from `contacts.window_until > now`), sets `Step`, `LimitKind`, `DueAt = now`, State Held if the workflow is paused else Queued, saves. For `public_reply` and `follow_check` it reads the bucket's `next_slot` plus the Queued count ahead at the bucket's rate; if that is after the deadline it applies the step's last-column rule at once (public reply: record `skipped`, enqueue next; follow check: enqueue `follow_ask`).
- `created_at` is never changed by `Enqueue` ("place kept").

- [ ] **Step 1: Write the failing tests**:
  - `TestEnqueue_PausedGoesHeld`: workflow status `paused` → state `Held`, `due_at = now`.
  - `TestEnqueue_GreetingRowFollowsWindow`: window open → `limit_kind = send_api`; closed → `private_reply`.
  - `TestEnqueue_KeepsCreatedAt`.
  - `TestS03_FollowCheckNoSlot`: profile_read bucket with `next_slot = now + 10s` → run step `follow_ask`, no `follow_check` call in `metafake.Calls()` after `RunFor(1m)`.
  - `TestS04_PublicReplyFull`: comment_reply bucket `next_slot = now + 2m` → ledger has `public_reply skipped`, run moves to `greeting`.
- [ ] **Step 2:** Run `go test ./internal/engine/ ./internal/scenario/ -run 'Enqueue|S03|S04' -v`; expect FAIL. (S03/S04 also need Tasks 5–10 wired; mark them `t.Skip("needs Task 10")` until then, and remove the skip in Task 10.)
- [ ] **Step 3:** Implement `Enqueue`.
- [ ] **Step 4:** Run the engine tests; expect PASS. Commit `feat(engine): enqueue §8.4`.

### Task 5: T1 ingest

**Files:**
- Create: `internal/ingest/webhook.go`
- Test: `internal/ingest/webhook_test.go`, `internal/scenario/s26_echo_dropped_test.go`

**Interfaces:**
- Produces: `func NewHandler(pool *pgxpool.Pool, clk clock.Clock, river *river.Client[pgx.Tx], appSecret []byte) http.Handler` serving `GET /webhook` (hub challenge with verify token from config) and `POST /webhook` per design §8.1 T1. Route job args: `type RouteArgs struct{ Kind string /*"comment"|"message"*/; CommentID string; Entry json.RawMessage }`, River kind `route`.
- World: `Comment`, `Tap`, `DM` build signed payloads in Meta's shapes (`entry[].changes[]` for comments, `entry[].messaging[]` for taps and DMs) and POST them to this handler.

- [ ] **Step 1: Write the failing tests**:
  - `TestWebhook_BadSignature401`: nothing stored.
  - `TestWebhook_CommentStoredOnceAndRouteJobQueued`: same comment posted twice → 1 `comments` row, 1 `route` job.
  - `TestWebhook_BadEntryDoesNotFailBatch` (Review Focus 1): batch of 50 entries with entry 17 malformed → 200, 49 comments stored, 1 `dead_letters` row.
  - `TestWebhook_DBDown503`: closed pool → 503.
  - `TestS26_EchoDropped`: an `is_echo` message containing "LINK" → 200, no `message_dedup` row, no route job, contact `window_until` unchanged.
- [ ] **Step 2:** Run `go test ./internal/ingest/ ./internal/scenario/ -run 'Webhook|S26' -v`; expect FAIL.
- [ ] **Step 3:** Implement: verify `X-Hub-Signature-256` (HMAC-SHA256, constant-time compare) before parsing; one transaction; one savepoint per entry; commit; 200.
- [ ] **Step 4:** Run; expect PASS. Commit `feat(ingest): T1 webhook`.

### Task 6: T2 route job, comments

**Files:**
- Create: `internal/router/{route,match}.go`
- Test: `internal/router/match_test.go`, `internal/scenario/{s15_repeat_too_soon,s16_repeat_after_expiry,s17_repeat_after_done,s34_repeat_resend}_test.go`, `internal/scenario/reels_never_mix_test.go`

**Interfaces:**
- Consumes: `engine.Enqueue`, `RouteArgs`.
- Produces: `type RouteWorker struct{ river.WorkerDefaults[RouteArgs]; ... }` with `Work(ctx, job)`; `func MatchKeyword(text string, keywords []string) bool` (whole word, case-insensitive, Unicode-aware; empty list = any comment). The comment branch of design §8.1 T2 and §8.2, including all five unique-key branches and the outcomes `matched, repeat, repeat_moved, repeat_resent, no_workflow, own, no_keyword`.

- [ ] **Step 1: Write the failing tests**:
  - `TestMatchKeyword` (Review Focus 3): `LINK!`, `link 🔥`, `Link\n`, `pls send link` → true; `linked`, `blink` → false; `LİNK` → false (no Turkish case folding).
  - `TestRoute_OwnCommentIgnored`: outcome `own`, no run.
  - `TestRoute_NoWorkflow`: outcome `no_workflow`.
  - `TestReelsNeverMix` (Review Focus 4): one person comments LINK on reels A and B of one account → 2 runs; after `RunFor(1m)` the two private replies target the two different comment ids.
  - `TestS15_RepeatTooSoon`: three sub-tests: greeting Queued → second comment moves `comment_id`, `created_at` unchanged, outcome `repeat_moved`, one greeting total after `RunFor`; greeting sent 30 min ago → `repeat`, no new call; greeting in Calling (`StartStep`) → `repeat`.
  - `TestS16_RepeatAfterExpiry`: run Expired by deadline → new comment restarts at `greeting`, attempt + 1, a second private reply to the new comment.
  - `TestS17_RepeatAfterDone`: outcome `repeat`, no call.
  - `TestS34_RepeatResend`: greeting sent, `RunFor(2h)`, second comment → `repeat_resent`, second private reply to the new comment; third comment → `repeat`; tap on the first button's payload → run moves to `follow_check`.
- [ ] **Step 2:** Run; expect FAIL.
- [ ] **Step 3:** Implement. Unique-key conflict from a concurrent route job → return the error (River retries the route job; this is a route job, not a step job).
- [ ] **Step 4:** Run; expect PASS (S15–S17, S34 may need Task 9 for the send; keep `t.Skip("needs Task 9")` until then). Commit `feat(router): T2 comments`.

### Task 7: `advance`, taps, DM keywords and the reel picker

**Files:**
- Create: `internal/engine/advance.go`; add the message branch to `internal/router/route.go`; `internal/actions/picker.go`
- Test: `internal/engine/advance_test.go`, `internal/scenario/{s08_double_tap,s09_old_button,s10_dm_while_in_line,s20_tap_while_paused,s25_picker,s31_dm_answers_follow_ask,s32_dm_during_greeting_call}_test.go`

**Interfaces:**
- Produces: `type Event struct{ Kind string /*"tap"|"dm"|"picker"*/; Step Step }`; `func Advance(ctx, tx pgx.Tx, clk clock.Clock, r *model.Run, ev Event) (changed bool, err error)` — the five rows of the design §8.4 `advance` table, in order. Router: tap payload parsing and the account/sender check (§8.2); window update `now + 23h` on any tap or DM; DM keyword → count active reels → `Advance` or send picker; picker tap check (account, < 23 h, workflow active).

- [ ] **Step 1: Write the failing tests**:
  - `TestAdvance_Table`: one sub-test per row, using a run fixture in each listed state; assert state and step after.
  - `TestTap_WrongSenderRejected`: tap payload of Riya's run sent by another person → no change.
  - `TestS08_DoubleTap`, `TestS09_OldButton`: second/old tap → `changed == false`, no new call.
  - `TestS10_DMWhileInLine`: greeting Queued at place 500 in line; DM "LINK" → greeting row becomes `send_api`; after `Tick`, a DM greeting with no buttons, then `follow_check`.
  - `TestS20_TapWhilePaused`: workflow paused, tap greeting → ledger greeting `sent`, run `Held` on `follow_check`.
  - `TestS25_Picker`: 3 reels share LINK; DM "LINK" → one SendDM with 3 cards; tap Reel B card → a run for Reel B with origin `dm` on the step after greeting; a card issued 48 h ago → rejected, no run.
  - `TestS31_DMAnswersFollowAsk`: Waiting on `follow_ask`, DM "LINK" → link sent.
  - `TestS32_DMDuringGreetingCall`: `StartStep` on the greeting, DM "LINK" → no change; `finish()` → Waiting with button.
- [ ] **Step 2:** Run; expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run; expect PASS (scenarios needing Task 9/10 keep a skip naming the task). Commit `feat(engine): advance §8.4`.

### Task 8: Actions

**Files:**
- Create: `internal/actions/{action,greeting,publicreply,followgate,link,deliverycheck}.go`
- Test: `internal/actions/actions_test.go`

**Interfaces:**
- Produces: the `Action` interface of design §8.3, with `Run(ctx, r *model.Run, cfg json.RawMessage) model.Outcome`; `actions.ForStep(step model.Step) Action`. Each calls one `meta.Meta` method and returns `meta.Classify(...)` on error:
  - greeting: window open → `SendDM` with the greeting text, no button; else `PrivateReply` with button payload `r:<run_id>:greeting`;
  - public_reply → `PublicReply`; follow_check → `FollowCheck` (result decides `NextStep`); follow_ask → `SendDM` with a "Done" button `r:<run_id>:follow_ask`; link → `SendDM` with the link; delivery_check → `RecentOutgoing(since = call_started_at)`, found greeting text → Next, not found → `ResendGreeting`, error → Retry.
  - `Validate(cfg)` rejects an empty link URL and a greeting over 1,000 characters.
- `ResendGreeting` is the Outcome for the "not there" branch of Check (already listed in `model.Outcome`).

- [ ] **Step 1: Write the failing tests**: one per action against `metafake`: which method was called, with which buttons, and the returned Outcome for success and for one scripted error each.
- [ ] **Step 2–4:** Fail, implement, pass. Commit `feat(actions): greeting, public reply, follow gate, link, delivery check`.

### Task 9: Step job T4a/T4b and outcomes

**Files:**
- Create: `internal/engine/{stepjob,outcome}.go`
- Test: `internal/engine/stepjob_test.go`, `internal/scenario/{s01_follower_gets_link,s02_non_follower_gets_link,s05_tap_during_call,s06_retry_already_replied,s07_refusal_text_missed,s11_dm_greeting_lost,s19_pause_during_call,s30_data_deleted,s33_dm_greeting_delivered}_test.go`

**Interfaces:**
- Produces: `type StepArgs struct{ RunID int64; Attempt int }` (River kind = step name); `func Begin(ctx, pool, clk, args StepArgs) (*Call, error)` (T4a: the five checks of design §8.1 T4a; returns nil when a check fails after applying its effect); `func Finish(ctx, pool, clk, c *Call, o Outcome) error` (T4b: guard `state='Calling' AND attempt=$attempt`, write `run_steps`, apply `o`); `func Apply(ctx, tx, clk, r *model.Run, o Outcome) error` (design §8.4 Outcomes table plus `ResendGreeting`: set `greeting_resent`, enqueue `greeting`); `StepWorker` wraps Begin → action (30 s context) → Finish. Store function `store.DeleteContactData(ctx, tx, acct int64, igUserID string)` (design §9.5 deletion).

- [ ] **Step 1: Write the failing tests**:
  - `TestTapVsLateFinish_Race` (Review Focus 2): 100 iterations; goroutine A taps the greeting payload, goroutine B calls `finish()`; afterwards exactly one `run_steps` row `greeting sent` for the current attempt and the run is on `follow_check`.
  - `TestS01_FollowerGetsLink`: comment → `RunFor(1m)` → tap → `RunFor(1m)` → Done; calls = [PrivateReply, FollowCheck, SendDM(link)].
  - `TestS02_NonFollowerGetsLink`: `SetFollows(false)` → follow ask with Done button → tap → link → Done.
  - `TestS05_TapDuringCall`: `StartStep(greeting)`, tap → `follow_check` Queued; `finish()` changes nothing.
  - `TestS06_RetryAlreadyReplied`: script greeting `code 1`, then `-1 "already has a reply"` → ledger greeting attempt 2 `sent`; tap first payload → moves on.
  - `TestS07_RefusalTextMissed`: script `code 1`, then `-1 "other text"` → Failed; tap → moves on.
  - `TestS11_DMGreetingLost`: window open, script SendDM `code 1` → `delivery_check` due in 30 s; not delivered → greeting re-sent once; script `code 1` again → Failed (uncertain), no third send.
  - `TestS33_DMGreetingDelivered`: as S11, but `MarkDelivered` → greeting `sent`, next step, exactly one SendDM greeting.
  - `TestS19_PauseDuringCall`: `StartStep`, pause workflow, `finish()` → greeting `sent`, run `Held` on `follow_check`.
  - `TestS30_DataDeleted`: queued run, `DeleteContactData`, `Tick` → no Meta call; run gone or Expired with no ledger send.
- [ ] **Step 2:** Run; expect FAIL.
- [ ] **Step 3:** Implement. Remove the `t.Skip("needs Task 9")` lines from Tasks 6–7.
- [ ] **Step 4:** `go test ./... -race`; expect PASS. Commit `feat(engine): T4 step jobs and outcomes`.

### Task 10: Dispatcher T3, buckets and the greeting ramp

**Files:**
- Create: `internal/dispatch/{lock,tick,buckets,ramp}.go`
- Test: `internal/dispatch/tick_test.go`, `internal/scenario/{s23_throttle_isolated,s24_two_dispatchers}_test.go`

**Interfaces:**
- Produces: `func WithAdvisoryLock(ctx, pool, kind string, fn func(pgx.Tx) error) (ran bool, err error)` (`pg_try_advisory_xact_lock(hashtext(kind))`; design §5.3); `func Tick(ctx, pool, clk, riv *river.Client[pgx.Tx], stepWorkers int) error` (design §8.6 steps 1–5); `func OnThrottle(ctx, tx, clk, acct int64, kind LimitKind)` (backoff, ramp cut); `func RampHour(ctx, tx, clk)` (busy-clean-hour accounting, §8.6 Greeting ramp).

- [ ] **Step 1: Write the failing tests**:
  - `TestTick_FIFOPerAccount`: 5 queued runs → released in `created_at` order.
  - `TestTick_IdleBucketReleasesOne`: idle 1 h at 200/h → first tick releases 1, not 200.
  - `TestTick_Isolation`: account A 10,000 Queued, account B 1 Queued → B released in the first tick.
  - `TestTick_SkipsPastDeadline`.
  - `TestRamp`: 24 busy clean hours → 250/h; a throttle → 125/h and reset; never above ceiling, never below 100/h.
  - `TestS23_ThrottleIsolated`: script account A greeting code 4 → A `private_reply` `paused_until = now + 90s`, rate 100/h (halved from 200, floor 100); account B greeting sent in the same minute.
  - `TestS24_TwoDispatchers`: two goroutines call `Tick` at once on one due run → exactly one `river_job` inserted, one `ran == false`.
- [ ] **Step 2:** Run; expect FAIL.
- [ ] **Step 3:** Implement. Remove skips from S03, S04.
- [ ] **Step 4:** `go test ./... -race`; expect PASS. Commit `feat(dispatch): T3, buckets, ramp`.

### Task 11: Sweeper

**Files:**
- Create: `internal/dispatch/sweeper.go`
- Test: `internal/scenario/{s12_window_closes_dm_greeting,s13_window_closes_link,s21_pause_past_deadline,s29_worker_dies_link}_test.go`

**Interfaces:**
- Produces: `func Sweep(ctx, pool, clk) error` under the advisory lock `sweeper`: the three bullets of design §8.5, using `engine.Deadline` and the step table's last column.

- [ ] **Step 1: Write the failing tests**:
  - `TestS12_WindowClosesDMGreeting`: greeting on `send_api`, window closes → back to `private_reply`, `created_at` unchanged; if `commented_at + 6.5 d` has passed → Expired.
  - `TestS13_WindowClosesLink`: link Queued, `RunFor(24h)` with send_api paused → Expired; then DM "LINK" → link sent.
  - `TestS21_PausePastDeadline`: paused 7 days → Held greeting Expired by the sweeper.
  - `TestS29_WorkerDiesLink`: `StartStep(link)`, never `finish()`, `RunFor(3m)` → Failed, ledger `uncertain`, no second link call.
  - `TestSweep_DispatchedStuck`: Dispatched 3 min, job never ran → Queued, attempt + 1, `created_at` unchanged.
- [ ] **Step 2–4:** Fail, implement, pass. Commit `feat(dispatch): sweeper §8.5`.

### Task 12: Pause, resume, unpublish

**Files:**
- Create: `internal/engine/workflow.go`
- Test: `internal/scenario/{s18_pause_resume_order,s22_unpublish}_test.go`

**Interfaces:**
- Produces: `func Pause(ctx, pool, workflowID string) error`, `func Resume(...)`, `func Unpublish(...)` (design §8.5 bullet 2, §4.1 item 15). Unpublish sets runs Expired with `expired_by = 'unpublish'` except Calling, which T4b finishes and then expires.

- [ ] **Step 1: Write the failing tests**:
  - `TestS18_PauseResumeOrder`: 3 Queued, pause, 2 new comments → all 5 Held; resume → released in comment order.
  - `TestS22_Unpublish`: runs Expired; DM "LINK" → no change; new comment → outcome `no_workflow`.
- [ ] **Step 2–4:** Fail, implement, pass. Commit `feat(engine): pause, resume, unpublish`.

### Task 13: Subscription check and comment backfill

**Files:**
- Create: `internal/dispatch/subscription.go`
- Test: `internal/scenario/{s27_backfill,s28_tap_lost}_test.go`, `internal/dispatch/subscription_test.go`

**Interfaces:**
- Produces: `func CheckSubscriptions(ctx, pool, clk, m meta.Meta, ingestComment func(ctx, meta.Comment) error) error` under lock `subscription` (design §8.8). Backfill stores through the same T1 comment path (`ingest.StoreComment(ctx, tx, c)`, extracted in this task from Task 5).

- [ ] **Step 1: Write the failing tests**:
  - `TestS27_Backfill`: `SubscribedApps` false for 2 h; 3 comments exist in `ListComments` during the gap, one already stored → resubscribe called once, 2 new comments stored, each with Meta's `commented_at`.
  - `TestBackfill_DeadlineFromCommentedAt` (Review Focus 5): a backfilled comment 6 days old → greeting deadline = `commented_at + 156h` (12 h from now).
  - `TestS28_TapLost`: run Waiting, tap never delivered → second tap recovers it; in a second sub-test, DM "LINK" recovers it; in a third, `RunFor(7d)` → Expired.
- [ ] **Step 2–4:** Fail, implement, pass. Commit `feat(dispatch): subscription check and backfill §8.8`.

### Task 14: Wire River and `mc run`; scenario coverage gate

**Files:**
- Modify: `cmd/mc/main.go`
- Create: `internal/scenario/coverage_test.go`, `internal/scenario/s14_open_window_other_reel_test.go`
- Modify: `docs/design.md` §7 (`runs.expired_by`)

**Interfaces:**
- Produces: `mc run` starts the River client with queues `route` and one per step name (step queue max workers from `MC_STEP_WORKERS`, default 200), periodic jobs `dispatcher` (1 s), `sweeper` (1 min), `subscription` (1 h), the ingest handler and `GET /healthz` (200 when the pool pings) on `:8080`. Uses `meta.Meta` = a stub that returns an error "real Meta client is slice 2" for every call.

- [ ] **Step 1: Write the failing tests**:
  - `TestS14_OpenWindowOtherReel`: DM 3 h ago, comment on reel B → greeting as SendDM in the next tick, no private reply.
  - `TestScenarioCoverage`: reads `internal/scenario/*_test.go`, finds `func TestS(\d\d)_`, and fails listing every number 01–34 that has no test or still contains `t.Skip`.
- [ ] **Step 2:** Run `go test ./internal/scenario/ -run 'S14|Coverage' -v`; expect FAIL listing missing numbers.
- [ ] **Step 3:** Implement S14 support if missing, wire `mc run`, add `expired_by` to design §7 with one decisions-log row.
- [ ] **Step 4:** `go test ./... -race -count=1`; expect PASS with 34 `TestSNN_` tests. `go build ./cmd/mc && ./mc migrate` against the dev database; expect exit 0. Commit `feat: wire River and mc run; all 34 scenarios pass`.

---

## Done when

1. `go test ./... -race -count=1` passes, and `TestScenarioCoverage` reports 34 of 34.
2. `go vet ./...` is clean.
3. `mc migrate` and `mc run` start against `compose.dev.yaml`; `curl localhost:8080/healthz` returns 200.
4. No file in the repo contains a home path, an access token or an Instagram handle.

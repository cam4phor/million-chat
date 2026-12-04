# Slice 2 Implementation Plan: from engine to usable self-host app

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A self-hosted creator can sign in, connect an Instagram professional account, build and publish a workflow on a reel, and watch comments turn into DMs in the ledger. The engine from slice 1 drives a real Graph API client, and the app ships as a Docker Compose stack with a guide.

**Architecture:** Slice 1's engine stays as it is; this slice adds what surrounds it (design §6, §9). `internal/meta/graph` implements `meta.Meta` over HTTP. `internal/web` serves two listeners: a public one (`/webhook`, `/meta/*`, `/healthz`) and an admin one on localhost (UI pages, `/api`, `/auth`, `/metrics`). One `web.Service` holds the logic; JSON handlers and server-rendered HTML pages are both thin layers over it. Everything is tested against Postgres and `httptest` fakes of Meta.

**Tech Stack:** as slice 1 (Go 1.27, Postgres 17, pgx v5, River v0.51.2, goose v3), plus `golang.org/x/crypto/bcrypt`, `gopkg.in/yaml.v3` and `github.com/prometheus/client_golang`. UI: Go `html/template` with `embed`, plain CSS and a little plain JS; no JS build step.

**Spec:** [docs/design.md](design.md), draft 7, frozen. Slice 1's rulings are in [docs/review/slice-1-rulings.md](review/slice-1-rulings.md). When this plan and the design disagree, the design wins. A new edge case becomes a §8.9 row (S35 onward) and a test.

**Base:** branch `slice-2`, created from `slice-1`. Neither branch is merged into `master` until this plan's final review is clean.

**Out of scope (slice 3):**
- the hosted edition: Google sign-in, N replicas, managed Postgres;
- reading the app-level webhook subscription (§8.8 first bullet, second half), which needs an app access token;
- calendar and payment link actions;
- the load test of §5.

## Global Constraints

- **Nothing in this plan contacts Instagram or Meta.**
  - Every Graph, OAuth and CDN base URL is a config value.
  - Tests point those values at `httptest` servers.
  - No test, script or command may use the default hosts.
  - Never read or print any `.env` file.
- Defaults for the base URLs:
  - Graph: `https://graph.instagram.com` with version `v27.0`, set by `MC_GRAPH_VERSION`.
  - OAuth authorize: `https://www.instagram.com/oauth/authorize`.
  - Code exchange: `https://api.instagram.com/oauth/access_token`.
  - All three are checked at the first deploy, like §12.2.
- **Packages:**
  - Slice 1's layout stays.
  - New: `internal/limits`, `internal/secret`, `internal/meta/graph`, `internal/web` (API, pages, auth, sessions), `internal/observe` and `internal/retention`.
  - `model` still imports nothing internal.
- Every `/api` route and UI page:
  - needs a session;
  - every write needs a valid CSRF token;
  - every query is scoped to the session's workspace;
  - an id from another workspace returns 404 (§9.5).
- **Listeners:**
  - `MC_ADDR` (default `:8080`) serves only `GET/POST /webhook`, `/meta/*` and `GET /healthz`.
  - `MC_ADMIN_ADDR` (default `127.0.0.1:8081`) serves the UI, `/api/*`, `/auth/*`, `/metrics` and `GET /healthz`.
- **Tokens:**
  - stored only as AES-256-GCM ciphertext in `ig_accounts.token_enc`;
  - the key is `MC_TOKEN_KEY`, 32 bytes, standard base64;
  - a token is never logged, never returned by `/api` and never put in an error message.
- **Passwords:** stored as bcrypt cost 12. The login limit is 5 failed tries per 15 minutes per email, and 20 per IP.
- **Sessions:**
  - a 32-byte random id in the cookie `mc_session`, stored in Postgres;
  - cookie flags: HttpOnly, SameSite=Lax, and Secure when `MC_ADMIN_URL` starts with `https://`;
  - idle expiry 7 days.
- No SQL calls `now()`. Time comes from `clock.Clock`, as in slice 1.
- Migrations:
  - continue numbering at `0004`;
  - each one only adds tables or columns (§9.8);
  - a new column or table gets a row in design §13 in the same commit.
- Scenario tests for new rows are named `TestSNN_<Name>`, in `internal/scenario/sNN_*_test.go`. The coverage gate in `internal/scenario/coverage_test.go` is raised to each new row.
- Every new periodic job takes the §5.3 advisory lock for its kind and holds no transaction during a Meta call (R39).
- Before each commit, scan the staged diff for home paths, Instagram handles and media ids. Never stage `.claude/CLAUDE.md`, `.vscode/mcp.json` or `.mcp.json`.

## Review Focus

1. **Meta's edge answers with a non-JSON body** (an HTML 502, an empty 500, a cut-off body). The client returns `GraphError{HTTPStatus: 502}` with Code 0, so §8.7 treats it as transient. It must never be a parse error that fails the run. Test in Task 4.
2. **Another workspace's ids.** A signed-in user requests another workspace's account, reel, workflow or run on any route. The result is 404, never 403, never data. This is one table-driven test over every route. Test in Task 9.
3. **The wrong or a changed `MC_TOKEN_KEY`.** Tokens that cannot be decrypted:
   - set the account's status to `token_unreadable`;
   - pause the account (its `all` row);
   - show "reconnect" in the queue view.

   The process must not crash or loop. Test in Task 3.
4. **An OAuth callback with a missing or reused `state`, `error=access_denied`, or a failed code exchange.** No account is created or changed; the page says what to do next. Test in Task 7.
5. **An Instagram account already connected to another workspace.** Connecting it is refused with "disconnect it there first" (§4.1 item 1). The other workspace's row and token are not touched. Test in Task 7.

---

## File map

| File | Responsibility |
|---|---|
| `internal/store/migrations/0004_slice2.sql` | `run_events`, `message_dedup.routed_at` (Task 1) |
| `internal/store/migrations/0005_web.sql` | `sessions`, `login_failures`, `oauth_states`, `ig_accounts.username`/`picture_url`/`connected_at`, `deletion_requests` (Tasks 6, 7, 12) |
| `internal/limits/{limits.go,limits.yaml}` | §9.4 file, embedded default, `Load`, `Apply` |
| `internal/secret/box.go`, `internal/store/tokens.go` | AES-GCM box; save and load account tokens |
| `internal/meta/graph/{client.go,send.go,read.go,oauth.go}` | Graph API client implementing `meta.Meta` and `meta.Accounts` |
| `internal/web/{server.go,service.go,auth.go,session.go,csrf.go,api.go,pages.go,connect.go,callbacks.go}` | the two listeners, the shared service, sign-in, the JSON API, the HTML pages, Instagram connect, Meta callbacks |
| `internal/web/templates/*.html`, `internal/web/static/{app.css,app.js}` | builder UI §9.6 |
| `internal/engine/replay.go` | `Replay`, `ResetContact` |
| `internal/retention/retention.go`, `internal/dispatch/tokens.go` | §4.2 retention job; token refresh job |
| `internal/observe/{metrics.go,log.go}`, `deploy/prometheus/alerts.yml` | §9.3 metrics, JSON logs, alert rules |
| `cmd/mc/{main.go,run.go,config.go,admin.go,ops.go}` | commands `migrate`, `run`, `admin set-password`, `resubscribe`, `replay-dead-letters` |
| `Dockerfile`, `compose.yaml`, `docs/docker.md` | app image, the §6 stack, the Docker guide |
| `cmd/mc/e2e_test.go` | the whole flow against a fake Graph server |

---

### Task 1: Slice 1 leftovers

**Files:**
- Create: `internal/store/migrations/0004_slice2.sql`
- Modify: `internal/engine/outcome.go`, `internal/engine/advance.go`, `internal/engine/limits.go`, `internal/router/route.go` (move the tap/DM half to `internal/router/message.go`), `internal/dispatch/lock.go`, `internal/dispatch/subscription.go`, `docs/design.md` (§8.9 rows S35–S38, §13 rows)
- Test: `internal/scenario/s35_retry_cap_test.go`, `s36_dm_route_replay_test.go`, `s37_greeting_only_dm_test.go`, `s38_throttle_in_ledger_test.go`, `internal/dispatch/lock_test.go`

**Interfaces:**
- Produces:
  - `engine.MaxRetries = 6`;
  - table `run_events(id bigint identity pk, run_id → runs ON DELETE CASCADE, step text, attempt int, kind text CHECK IN ('throttle','pause_account','retry','check'), code int, subcode int, at timestamptz)`;
  - column `message_dedup.routed_at timestamptz`;
  - `dispatch.WithSessionLock(ctx, pool, kind string, fn func(context.Context) error) (ran bool, err error)`.

- [ ] **Step 1: Write the failing tests.**
  - **S35:** a private-reply greeting that gets code 1 seven times in a row. Assert `run_steps` has `failed` on attempt 7 and the run is Failed with code 1. Attempts 1–6 each wrote a `run_events` row of kind `retry`.
  - **S36:** run the same DM route job (same `mid`) twice, the second after the first committed. The run advances once, and `message_dedup.routed_at` is set.
  - **S37:** a greeting-only workflow whose run is Expired before the link. The person DMs the keyword: no change, and the run stays Expired. A later comment restarts it per T2, with outcome `matched`, not `repeat`.
  - **S38:** two throttles on one greeting attempt. Two `run_events` rows of kind `throttle` with code 4, and no `run_steps` conflict.
  - **`TestWithSessionLock_SecondCallerSkips`:** two goroutines. One gets `ran=true`, the other `ran=false`. Neither holds a transaction while `fn` runs (`fn` calls `pool.Begin` itself and commits).
- [ ] **Step 2: Run the tests and see them fail.** Run `go test ./internal/scenario -run 'TestS3[5-8]' ./internal/dispatch -run TestWithSessionLock`. Expected: FAIL, because the new rows and functions do not exist.
- [ ] **Step 3: Implement.**
  - `Apply`: Retry with `attempt ≥ MaxRetries+1` becomes Fail. Throttle, PauseAccount, Retry and Check each insert a `run_events` row.
  - The message route job: `UPDATE message_dedup SET routed_at = $now WHERE mid = $1 AND routed_at IS NULL`, in the route transaction. Zero rows means the job returns nil.
  - `Advance`'s new-attempt path: when `AfterGreeting` has no step, it changes nothing and logs it (sibling of R45).
  - `WithSessionLock`:
    - takes a dedicated conn from the pool;
    - calls `pg_try_advisory_lock(hashtext($kind))`;
    - runs `fn` with no transaction open;
    - calls `pg_advisory_unlock` and releases the conn.
  - `CheckSubscriptions` uses `WithSessionLock` instead of its current lock.
  - Add S35–S38 to §8.9, and §13 rows for `run_events` and `routed_at`.
- [ ] **Step 4: Run all the tests.** Run `go test ./... -race -count=1`. Expected: PASS, and the coverage gate shows 38 of 38.
- [ ] **Step 5: Commit.** `git commit -m "fix: retry cap, DM route replay, greeting-only DM, throttle ledger, session lock (S35-S38)"`.

### Task 2: `limits.yaml`

**Files:**
- Create: `internal/limits/limits.go`, `internal/limits/limits.yaml`, `internal/limits/limits_test.go`
- Modify: `internal/engine/limits.go` (`const` becomes `var`), `cmd/mc/config.go` (`MC_LIMITS_FILE`), `cmd/mc/run.go`

**Interfaces:**
- Produces:
  - `limits.Limits` (struct with yaml tags, one field per value in `internal/engine/limits.go` that §9.4 names: the *enforced* rows of §3.1 and the §3.2 defaults);
  - `limits.Default() Limits` (parses the embedded file);
  - `limits.Load(path string) (Limits, error)` (reads the file and overlays it on the defaults, so a partial file is valid);
  - `limits.Apply(l Limits)` (sets the engine vars once, before `wire`).

- [ ] **Step 1: Write the failing tests.**
  - **`TestDefault_MatchesSlice1Values`:** every field equals today's constant. Examples: `PrivateReplyStartPerHour == 200`, `SendAPIPerSecond == 100`, `GreetingDeadline == 156h`, `MaxRetries == 6`.
  - **`TestLoad_PartialFileOverlays`:** a file with only `private_reply: {ceiling_per_hour: 500}` changes only the ceiling.
  - **`TestLoad_Rejects`:** a ceiling above 750, a zero rate, a negative duration, or an unknown key → each returns an error naming the key.
- [ ] **Step 2: Run the tests and see them fail.** Run `go test ./internal/limits`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - YAML durations are Go duration strings, for example `156h`.
  - Use `yaml.v3` with `KnownFields(true)`.
  - Engine code reads the vars unchanged.
  - Code paths and timings that §9.4 does not name stay as constants: `StuckAfter`, `FinishTimeout` and `MetaCallDeadline`.
- [ ] **Step 4: Run the tests.** Run `go test ./... -race -count=1`. Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: limits.yaml with embedded defaults (design 9.4)"`.

### Task 3: Token encryption and storage

**Files:**
- Create: `internal/secret/box.go`, `internal/secret/box_test.go`, `internal/store/tokens.go`, `internal/store/tokens_test.go`
- Modify: `cmd/mc/config.go` (`MC_TOKEN_KEY`, required for `run`)

**Interfaces:**
- Produces:
  - `secret.NewBox(key []byte) (*Box, error)`; the key must be 32 bytes.
  - `secret.ParseKey(b64 string) ([]byte, error)`.
  - `(*Box).Seal(plain []byte) []byte`; the output is the nonce followed by the ciphertext.
  - `(*Box).Open(ct []byte) ([]byte, error)`.
  - `store.SaveToken(ctx, tx, box, acct int64, token string, expiresAt time.Time) error`.
  - `store.LoadToken(ctx, q pgx.Tx-or-pool, box, acct int64) (string, time.Time, error)`.
  - `store.ErrTokenUnreadable`.

- [ ] **Step 1: Write the failing tests.**
  - **`TestBox_RoundTrip`:** a round trip returns the same token.
  - **`TestBox_TamperFails`:** a flipped byte fails `Open`.
  - **`TestBox_NonceUnique`:** 1,000 seals produce 1,000 distinct nonces.
  - **`TestParseKey_WrongLength`:** a key of the wrong length errors without echoing the value.
  - **`TestLoadToken_WrongKey`** (Review Focus 3):
    - Save with key A and load with key B. Expect `ErrTokenUnreadable`.
    - The account's status becomes `token_unreadable`.
    - Its `all` bucket gets `paused_until = now + AccountPauseUntilReconnect`.
    - Both changes happen in one transaction.
    - The error text has no token or key bytes.
- [ ] **Step 2: Run the tests and see them fail.** Run `go test ./internal/secret ./internal/store -run 'Box|ParseKey|Token'`. Expected: FAIL.
- [ ] **Step 3: Implement.** Use `crypto/aes` + `crypto/cipher` GCM, with a random 12-byte nonce from `crypto/rand`.
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: AES-GCM token storage (design 9.5)"`.

### Task 4: Graph client, send calls

**Files:**
- Create: `internal/meta/graph/client.go`, `internal/meta/graph/send.go`, `internal/meta/graph/client_test.go`, `internal/meta/graph/send_test.go`

**Interfaces:**
- Consumes: `meta.Meta`, `meta.GraphError`, `store.LoadToken`.
- Produces:
  - `graph.Config{GraphBase, Version string; HTTP *http.Client}`.
  - `graph.TokenSource` interface `Token(ctx, acct int64) (igUserID, token string, err error)`.
  - `graph.New(cfg Config, ts TokenSource, obs Observer) *Client`.
  - `graph.Observer` interface `{ Call(kind string, status int, code int, appUsagePct float64) }`; `graph.NopObserver{}`.
  - The methods `PrivateReply`, `SendDM` and `PublicReply`.

- [ ] **Step 1: Write the failing tests.** Each test uses an `httptest.Server` that records requests.
  - **`TestPrivateReply_Shape`:**
    - `POST {base}/v27.0/{ig_user_id}/messages`, with header `Authorization: Bearer <token>`.
    - The JSON body is `{"recipient":{"comment_id":"C1"},"message":{"attachment":{"type":"template","payload":{"template_type":"button","text":"hi","buttons":[{"type":"postback","title":"Send it","payload":"r:7:greeting"}]}}}}`.
    - The result's `MessageID` comes from `message_id`.
  - **`TestSendDM_TextOnly`:** a message with no buttons sends `{"recipient":{"id":"U1"},"message":{"text":"..."}}`.
  - **`TestSendDM_Cards`:** cards send a generic template with `elements[]` holding `title`, `subtitle`, `image_url` and `buttons`.
  - **`TestPublicReply`:** `POST /{comment_id}/replies` with `message`.
  - **`TestErrors_GraphBody`:** a body of `{"error":{"code":4,"error_subcode":2446079,"message":"x"}}` with HTTP 400 → `GraphError{400,4,2446079,"x"}`.
  - **`TestErrors_NonJSON`** (Review Focus 1): HTML with 502, an empty body with 500, or a truncated JSON body with 503 → `GraphError{HTTPStatus: 5xx}` with Code 0.
  - **`TestTimeout`:** the server sleeps past a 50 ms test deadline → `GraphError{}` with HTTPStatus 0.
  - **`TestUsageHeader`:** `X-App-Usage: {"call_count":85,...}` → the observer gets 85.
  - **`TestTokenNeverInError`:** the error strings never contain the token.
- [ ] **Step 2: Run the tests and see them fail.** Run `go test ./internal/meta/graph`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - Each call uses a context with the `MetaCallDeadline` timeout.
  - Each call reads at most 1 MiB of the body.
  - `X-App-Usage` sets `appUsagePct` to the largest of `call_count`, `total_cputime` and `total_time`.
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: Graph client send calls (design 8.7)"`.

### Task 5: Graph client, reads, subscriptions and OAuth; wire it in

**Files:**
- Create: `internal/meta/graph/read.go`, `internal/meta/graph/oauth.go`, `internal/meta/graph/read_test.go`, `internal/meta/graph/oauth_test.go`
- Modify: `internal/meta/meta.go` (add `Accounts`, `Reel`, `Profile`, `TokenGrant`), `internal/meta/metafake/fake.go` (implement `Accounts`), `cmd/mc/run.go` (use `graph.New` instead of `stubMeta`; delete `stubmeta.go`), `cmd/mc/config.go` (`MC_APP_ID`, `MC_GRAPH_VERSION`, `MC_GRAPH_BASE`, `MC_IG_OAUTH_URL`, `MC_IG_TOKEN_URL`)

**Interfaces:**
- Produces:
  - `meta.Reel{ID, Caption, MediaType, ThumbnailURL, Permalink string; Timestamp time.Time}`.
  - `meta.Profile{IGUserID, Username, PictureURL string}`.
  - `meta.TokenGrant{Token string; ExpiresAt time.Time}`.
  - `meta.Accounts` interface:
    - `AuthorizeURL(state, redirectURI string) string`
    - `ExchangeCode(ctx, code, redirectURI string) (TokenGrant, error)`, which does the short-lived exchange and then the long-lived exchange
    - `RefreshToken(ctx, token string) (TokenGrant, error)`
    - `Me(ctx, token string) (Profile, error)`
    - `ListReels(ctx, acct int64, after string) (reels []Reel, next string, err error)`
  - `graph.Config` gains `AppID`, `AppSecret`, `OAuthURL` and `TokenURL`.

- [ ] **Step 1: Write the failing tests** (httptest only).
  - **`TestFollowCheck`:** `GET /{igsid}?fields=is_user_follow_business` → true or false.
  - **`TestRecentOutgoing`:**
    - `GET /{ig_user_id}/conversations?platform=instagram&user_id={igsid}&fields=messages.limit(10){message,from,created_time}`.
    - Returns only texts `from` the account and after `since`.
  - **`TestListComments_PagesAndStops`:**
    - `GET /{media}/comments?fields=id,text,timestamp,from` follows `paging.next`.
    - It stops at the first comment older than `since`.
  - **`TestSubscribe`:** `POST /{ig_user_id}/subscribed_apps?subscribed_fields=comments,messages,messaging_postbacks`.
  - **`TestSubscribedApps`:** a non-empty `data` → true.
  - **`TestAuthorizeURL`:**
    - `client_id`, `redirect_uri`, `response_type=code` and `state`.
    - `scope=instagram_business_basic,instagram_business_manage_messages,instagram_business_manage_comments`.
  - **`TestExchangeCode`:**
    - A form POST to TokenURL with `grant_type=authorization_code`.
    - Then `GET {GraphBase}/access_token?grant_type=ig_exchange_token`.
    - `ExpiresAt = now + expires_in`.
  - **`TestRefreshToken`:** `GET /refresh_access_token?grant_type=ig_refresh_token`.
  - **`TestMe`:** `GET /{version}/me?fields=user_id,username,profile_picture_url`.
  - **`TestListReels`:**
    - `GET /{ig_user_id}/media?fields=id,caption,media_type,media_product_type,thumbnail_url,permalink,timestamp`.
    - Only `media_product_type == "REELS"`.
    - `after` is passed through.
  - **`TestConfig_GraphDefaults`** in `cmd/mc`: the defaults equal the Global Constraints values, and the overrides work.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.**
  - The app secret goes only in OAuth form and query fields, never in logs.
  - `run.go` builds a `TokenSource` over `store.LoadToken`.
- [ ] **Step 4: Run the tests.** Run `go test ./... -race -count=1`. Expected: PASS, including `TestWire`.
- [ ] **Step 5: Commit.** `git commit -m "feat: Graph client reads, subscriptions and Instagram Login; replace stub"`.

### Task 6: Two listeners, admin sign-in, sessions, CSRF

**Files:**
- Create:
  - `internal/store/migrations/0005_web.sql`, with every Task 6, 7 and 12 table and column so that there is one web migration;
  - `internal/web/server.go`, `session.go`, `csrf.go`, `auth.go`, `service.go`;
  - `templates/{layout,login}.html`, `static/app.css`;
  - `internal/web/auth_test.go`;
  - `cmd/mc/admin.go`.
- Modify: `cmd/mc/run.go`, `cmd/mc/main.go`, `cmd/mc/config.go` (`MC_ADMIN_ADDR`, `MC_ADMIN_URL`, `MC_PUBLIC_URL`), `docs/design.md` §13

**Interfaces:**
- Produces:
  - **Tables:**
    - `sessions(id text pk, user_id → users, workspace_id → workspaces, csrf text, created_at, last_seen_at)`
    - `login_failures(key text, at timestamptz)`
    - `oauth_states(state text pk, session_id → sessions ON DELETE CASCADE, created_at)`
    - `deletion_requests(code text pk, ig_account_id bigint, ig_user_id text, status text, created_at)`
    - `ig_accounts` gains `username text NOT NULL DEFAULT ''`, `picture_url text NOT NULL DEFAULT ''` and `connected_at timestamptz`.
  - `web.Deps{Pool, Clock, River, Meta meta.Meta, Accounts meta.Accounts, Box *secret.Box, Cfg web.Config}`.
  - `web.Config{AppSecret, VerifyToken, AdminURL, PublicURL string; Secure bool}`.
  - `web.PublicHandler(d Deps) http.Handler` and `web.AdminHandler(d Deps) http.Handler`.
  - `web.Session{ID string; UserID, WorkspaceID int64; CSRF string}`.
  - `web.FromContext(ctx) (Session, bool)`.
  - `mc admin set-password --email E`:
    - reads the password from stdin, minimum 12 characters;
    - creates the user and workspace on the first run;
    - only updates the hash after that.

- [ ] **Step 1: Write the failing tests.**
  - **`TestPublicListener_OnlyPublicRoutes`:** `/api/accounts`, `/metrics` and `/` → 404 on the public handler. `/webhook` GET, `/meta/delete` and `/healthz` are routed.
  - **`TestLogin`:**
    - The right password → 303 to `/` with the `mc_session` cookie (HttpOnly, SameSite=Lax).
    - The wrong password → 401 with the same message for an unknown email.
  - **`TestLogin_RateLimit`:** the 6th failure in 15 minutes for one email → 429 even with the right password. The limit is lifted after 15 minutes on the fake clock.
  - **`TestSession_Required`:** with no cookie, `/api/accounts` → 401 JSON and `/` → 303 to `/login`.
  - **`TestCSRF`:** a POST to `/api/...` without the `X-CSRF-Token` header (API) or the `csrf` form field (pages) → 403.
  - **`TestSession_IdleExpiry`:** a session last seen 7 days + 1 s ago → treated as signed out.
  - **`TestLogout`:** deletes the session row.
  - **`TestAdminSetPassword`:**
    - The first run creates the user and workspace.
    - A second run changes only the hash.
    - A password shorter than 12 characters → error.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.**
  - Use the `net/http` ServeMux patterns.
  - `run.go` starts both servers and stops both in the slice 1 shutdown order.
  - `/healthz` is on both listeners.
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: admin sign-in, sessions, CSRF, public and admin listeners (design 9.5)"`.

### Task 7: Connect and disconnect an Instagram account

**Files:**
- Create: `internal/web/connect.go`, `internal/web/connect_test.go`
- Modify: `internal/web/service.go`

**Interfaces:**
- Consumes: `meta.Accounts`, `store.SaveToken`, `store.CreateBuckets`, `meta.Meta.Subscribe`.
- Produces:
  - `GET /auth/instagram/start` stores a random `state` in `oauth_states` and redirects to `AuthorizeURL(state, AdminURL+"/auth/instagram/callback")`.
  - `GET /auth/instagram/callback` checks the state, then `ExchangeCode`, `Me`, the upsert and `Subscribe`.
  - `Service.Connect(ctx, ws int64, grant TokenGrant, p Profile) (acct int64, err error)`.
  - `Service.Disconnect(ctx, ws, acct int64) error`.
  - `web.ErrConnectedElsewhere`.

- [ ] **Step 1: Write the failing tests.** Use `metafake` with `Accounts`.
  - **`TestConnect_New`:** one `ig_accounts` row with an encrypted token (not equal to the plain token), `connected_at` and the username. Six `rate_buckets` rows. `Subscribe` called once; `last_subscribed_ok` set.
  - **`TestConnect_Reconnect`:** the same workspace → the token is replaced, the status is `active` again, and the `all` pause is cleared. A `token_unreadable` or 190 pause is lifted.
  - **`TestConnect_OtherWorkspace`** (Review Focus 5): → `ErrConnectedElsewhere`. The callback page says "disconnect it there first", and the other row is unchanged.
  - **`TestCallback_BadState`** (Review Focus 4):
    - The cases are: a missing state, an unknown state, a reused state (deleted on first use), a state older than 10 minutes, a state from another session, `error=access_denied`, and `ExchangeCode` failing.
    - Each leaves no account row changed and shows a page with a "Try again" link.
  - **`TestDisconnect`:**
    - The token is set to NULL and the status to `disconnected`.
    - The `all` row is paused.
    - Active workflows are unpublished through `engine.Unpublish`.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.** `Subscribe` is called after the commit; no transaction is open during the Meta call. If it fails, the account is still connected with status `unsubscribed`, and the hourly check retries.
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: Instagram Login connect and disconnect (design 4.1 item 1)"`.

### Task 8: API for accounts, reels and workflows; publish validation

**Files:**
- Create: `internal/web/api.go`, `internal/web/api_workflows_test.go`
- Modify: `internal/web/service.go`, `internal/actions/*.go` (`Validate` for every action)

**Interfaces:**
- Produces the routes of §9.1. Each route returns JSON, and each error has the shape `{"error": "<plain words>"}`.
  - `GET /api/accounts` returns `[{id, username, picture_url, status, token_expires_at, last_subscribed_ok}]`.
  - `GET /api/accounts/{id}/reels?after=` returns `{reels: [...], next, workflows: {media_id: workflow_id}}`.
  - `POST /api/workflows {account_id, media_id}` → 201 `{id}`. A second workflow on the same reel → 409.
  - `PUT /api/workflows/{id}` with `{draft_steps, keywords, dm_keyword}`.
  - `POST /api/workflows/{id}/publish` returns 200 `{published_at}` or 422 `{errors: [{step, message}]}`.
  - `POST /api/workflows/{id}/pause` and `/resume` call `engine.Pause` and `engine.Resume`.
  - `POST /api/workflows/{id}/unpublish` calls `engine.Unpublish`.
  - `GET /api/workflows/{id}` returns the workflow plus `shared_dm_keyword: [{workflow_id, media_id}]`.
- Publish validation (R21):
  - 1–3 steps;
  - a greeting is required, and so is a link;
  - order: `public_reply` first if present, then `greeting`, then `follow_gate` (optional), then `link`;
  - each step's `Validate` passes;
  - the greeting text is 1–1000 characters and its button title 1–20;
  - the link URL is `https` and absolute;
  - the keyword list is empty (any comment) or each keyword is 1–30 characters with no spaces;
  - the DM keyword is empty or a single word.
- Publishing copies the draft steps to live and sets `published_at` and status `active` (§4.1 item 6).

- [ ] **Step 1: Write the failing tests.**
  - **`TestPublish_Valid`:**
    - live = draft, and the status is active.
    - A run created before the publish keeps its old `steps` copy.
  - **`TestPublish_Invalid`:** a table of the cases above, each with the exact `message` text. The table has at least: "add a greeting", "add a link", "link must start with https://", "button title is at most 20 characters".
  - **`TestWorkflow_OneReelOneWorkflow`:** the second POST → 409.
  - **`TestSharedDMKeyword`:** two reels with `LINK` → each lists the other.
  - **`TestPauseResumeUnpublish_API`:** each calls the engine function, and the status changes.
  - **`TestReels_Grid`:** reels come from `metafake`, with workflow ids attached.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: workflow API with publish validation (design 9.1, R21)"`.

### Task 9: API for the ledger, Replay, reset test commenter and the queue view

**Files:**
- Create: `internal/engine/replay.go`, `internal/engine/replay_test.go`, `internal/web/api_runs_test.go`, `internal/web/isolation_test.go`
- Modify: `internal/web/api.go`, `internal/web/service.go`

**Interfaces:**
- Produces:
  - `engine.Replay(ctx, pool, clk, runID int64) error`:
    - The run must be Failed or Expired (not by unpublish); otherwise it returns `engine.ErrNotReplayable`.
    - The new attempt is at the first step whose last `run_steps` row is `failed` or `uncertain`, or at the current step when the run Expired.
    - It never re-sends a step whose last row is `sent` (§4.1 item 9).
    - It sets attempt + 1 and calls `Enqueue`.
  - `engine.ResetContact(ctx, pool, ws, workflowID, contactID int64) error`:
    - deletes that contact's run on the workflow;
    - returns `engine.ErrCallInProgress` when the run is Calling (§4.1 item 8).
  - `GET /api/runs?workflow=&contact=&state=&before=` returns at most 100 rows, newest first. Each row has `{run_id, contact: {id, username}, comment: {id, text, commented_at, outcome}, state, step, place, estimated_wait_s, steps: [{step, attempt, state, error_text, at}], events: [{kind, code, at}]}`.
    - `error_text` is the §8.7 code in plain words.
    - `place` and `estimated_wait_s` are set only for Queued and Held runs.
  - `GET /api/comments?workflow=` lists comments with outcomes, including `no_workflow` and `repeat` (§4.1 item 9).
  - `POST /api/runs/{id}/replay` → 200, or 409 `{error}`.
  - `DELETE /api/runs/{id}` → 204, or 409 "a message is being sent right now, try again in a minute".
  - `GET /api/queues` returns `[{account_id, username, backlog, estimated_wait_s, greeting_rate_per_hour, ceiling_per_hour, last_throttle_at, sent_last_hour, token_expires_at, webhook_ok, paused_until, dm_fallback_suggested}]`.
    - `estimated_wait_s` is place in line ÷ rate (§8.6).
    - `webhook_ok` is `last_subscribed_ok` within 2 h.
    - `dm_fallback_suggested` is `estimated_wait_s > 24 h`, per §3.2 and §4.1 item 12.
  - `meta.ErrorText(code, subcode int) string`, in `internal/meta/errortext.go`, covers every row of §8.7.

- [ ] **Step 1: Write the failing tests.**
  - **`TestReplay_UncertainLink`:** a run Failed on an uncertain link is Queued on the link, attempt + 1, and the greeting is not re-sent.
  - **`TestReplay_ExpiredByUnpublish`:** → `ErrNotReplayable`.
  - **`TestReplay_Done`:** → `ErrNotReplayable`.
  - **`TestResetContact_Calling`:** → 409. **`TestResetContact_Waiting`:** the run is deleted; a new comment creates a fresh run.
  - **`TestRuns_Ledger`:** the place and estimated wait for 3 Queued runs at 200/h are 1/18 s, 2/36 s and 3/54 s. Error text appears for code 100/2534001.
  - **`TestQueues`:** the backlog, rate and fallback flag are right at a 25 h estimated wait.
  - **`TestIsolation_EveryRoute`** (Review Focus 2):
    - Two workspaces, A and B.
    - For every `/api` route with an id (account, reels, workflow GET/PUT/publish/pause/resume/unpublish, runs filter, replay, DELETE run, comments), A's session with B's id → 404.
    - B's rows are unchanged afterwards.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.** Replay and reset lock the run row, as every run change does.
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: ledger, replay, test reset and queue API (design 4.1 items 8-12)"`.

### Task 10: Builder UI, part 1: reels grid, workflow editor, review and publish

**Files:**
- Create: `internal/web/pages.go`, `internal/web/templates/{reels,editor,review}.html`, `internal/web/static/app.js`, `internal/web/pages_test.go`
- Modify: `internal/web/templates/layout.html`, `internal/web/static/app.css`

**Interfaces:**
- Pages call `web.Service` directly, not the JSON API.
- Forms POST with the `csrf` field and redirect after the POST.
- Routes:
  - `GET /` shows the account picker, or "Connect Instagram" when there is no account;
  - `GET /accounts/{id}/reels`;
  - `GET /workflows/{id}/edit`;
  - `POST /workflows/{id}/edit`;
  - `GET /workflows/{id}/review`;
  - `POST /workflows/{id}/publish|pause|resume|unpublish`.
- Screen content follows §9.6:
  - **The reels grid:** a thumbnail, the date, the first 60 characters of the caption, and the media-id suffix (last 6 characters). The workflow status is shown on each card.
  - **The editor:**
    - the reel pinned in the header;
    - the trigger (keywords, or any comment);
    - actions 1–3, chosen from public reply, greeting, follow gate and link;
    - the follow gate's two messages inside its action;
    - the DM keyword field with "also used by: …";
    - a phone preview that `app.js` updates live from the form fields.
  - **The review page:** the validation errors from Task 8, in plain words, next to each step, with Publish disabled until they are fixed.

- [ ] **Step 1: Write the failing tests.** Use `httptest` and parse the HTML with `golang.org/x/net/html` or string checks.
  - **`TestReelsPage`:** 3 fake reels show 3 cards with the caption excerpt and the id suffix; a reel with a workflow shows its status.
  - **`TestEditor_SaveDraft`:** a POST of the form → the `draft_steps` JSON equals the expected value, and live is unchanged.
  - **`TestReview_ShowsErrors`:** a draft with no link → the page contains "add a link" and the Publish button is disabled.
  - **`TestPublishFlow`:** a valid draft is published → the status shows active.
  - **`TestTemplates_EscapeUserText`:** a caption of `<script>x</script>` is rendered escaped.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.** Use `embed.FS` for templates and static files, served at `/static/`. Keep the CSS plain and readable, with no framework.
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: builder UI reels grid, editor, review (design 9.6)"`.

### Task 11: Builder UI, part 2: ledger, test run, queue view, settings

**Files:**
- Create: `internal/web/templates/{ledger,queues,settings}.html`, `internal/web/pages_ledger_test.go`
- Modify: `internal/web/pages.go`

**Interfaces:**
- Routes:
  - `GET /workflows/{id}/ledger?contact=`; with `contact=`, this is the Test run screen (§4.1 item 8).
  - `POST /runs/{id}/replay`.
  - `POST /runs/{id}/reset`.
  - `GET /queues`.
  - `GET /settings`: the connected accounts with Connect, Disconnect and token expiry; the greeting ceiling for each account (100–750, saved to `rate_buckets.ceiling`); sign out.
  - `POST /settings/accounts/{id}/ceiling`.
- **The ledger:**
  - one row per comment with its outcome;
  - each action as sent, skipped, failed or delivery uncertain, with the error text;
  - the place in line and the estimated wait for queued runs;
  - a Replay button only where Replay is allowed.
- **The queue view:**
  - the §4.1 item 10 fields;
  - the DM fallback suggestion text "Didn't get the link? DM me <KEYWORD>" when `dm_fallback_suggested` is true.

- [ ] **Step 1: Write the failing tests.**
  - **`TestLedgerPage`:** rows for matched, repeat and no_workflow comments; a failed step shows "person unavailable" for code 551.
  - **`TestTestRunFilter`:** `?contact=` shows only that commenter, with a "Reset test commenter" button.
  - **`TestQueuesPage`:** the fallback text appears at a 25 h wait and not at 1 h.
  - **`TestSettings_Ceiling`:**
    - 800 is rejected with "at most 750".
    - 500 is saved.
    - The rate is not raised above the new ceiling.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: ledger, test run, queue view and settings pages (design 9.6)"`.

### Task 12: Meta callbacks

**Files:**
- Create: `internal/web/callbacks.go`, `internal/web/callbacks_test.go`
- Modify: `internal/web/server.go` (public routes)

**Interfaces:**
- Produces:
  - `web.ParseSignedRequest(sr string, appSecret []byte) (map[string]any, error)`:
    - the input is base64url `sig.payload`;
    - the check is HMAC-SHA256 over the payload part;
    - `algorithm` must be `HMAC-SHA256`;
    - comparison is in constant time.
  - **`POST /meta/deauth`:**
    - `user_id` → the matching `ig_accounts` row;
    - set the token to NULL and the status to `deauthorized`;
    - pause the `all` row (§9.5).
  - **`POST /meta/delete`:**
    - `user_id` → `store.DeleteContactData` for every account with that contact, plus the account's own data if the user is the account owner (token cleared, status `deauthorized`);
    - insert a `deletion_requests` row with status `done`;
    - answer `{"url": PublicURL+"/meta/delete/status/{code}", "confirmation_code": code}`, where `code` is 16 random hex characters.
  - **`GET /meta/delete/status/{code}`:** a plain page "Deletion request <code>: completed on <date>", or 404.

- [ ] **Step 1: Write the failing tests.**
  - **`TestSignedRequest`:**
    - a valid request → parsed;
    - a wrong signature, a wrong algorithm, a bad base64 or a missing dot → error.
  - **`TestDeauth`:** the token is gone and the account paused; an unknown user → 200 with no change.
  - **`TestDelete_Contact`:** the person's contact, comments, runs and ledger rows are gone in every account. The response has the URL and the code; the status page shows completed.
  - **`TestDelete_ThenQueuedRun`:** S30 still holds through the HTTP path. T4a finds no contact → Expired, and `metafake` saw no call.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: Meta deauthorize and data-deletion callbacks (design 9.5)"`.

### Task 13: Token refresh and retention jobs

**Files:**
- Create: `internal/dispatch/tokens.go`, `internal/dispatch/tokens_test.go`, `internal/retention/retention.go`, `internal/retention/retention_test.go`
- Modify: `internal/limits/limits.go` and `limits.yaml` (add `Retention`), `cmd/mc/jobs.go` (two periodic jobs and queues), `cmd/mc/run.go` (River `CompletedJobRetentionPeriod: 24h`, `CancelledJobRetentionPeriod: 24h`, `DiscardedJobRetentionPeriod: 24h`)

**Interfaces:**
- Produces:
  - `dispatch.RefreshTokens(ctx, pool, clk, acc meta.Accounts, box) error`:
    - runs every 6 h under `WithSessionLock("tokens")`;
    - for each active account with `token_expires_at < now + 7 days`: load, `RefreshToken`, save;
    - on code 190 or an unreadable token: status `token_expired`, pause the `all` row;
    - no transaction is open during the call.
  - `retention.Run(ctx, pool, clk, r limits.Retention) (Counts, error)`:
    - runs every hour under the advisory lock;
    - deletes in batches of 5,000 per statement, looping until fewer than 5,000.
  - Retention values (§4.2), in `limits.yaml` under `retention:`:
    - comment payload: 3 days;
    - comments, runs, `run_steps`, `run_events` and dead letters: 14 days;
    - contacts: 14 days after `last_run_at`, with no runs left;
    - `message_dedup`: 48 h;
    - `oauth_states`: 1 h;
    - `login_failures`: 1 day;
    - `sessions`: idle 7 days.
  - Rows are deleted only when nothing references them:
    - a run is deleted only when it is in an end state and older than 14 days by `created_at`;
    - a comment is deleted only when no run points at it;
    - `river_job` is left to River's own retention settings.

- [ ] **Step 1: Write the failing tests.**
  - **`TestRefresh_OnlyExpiringSoon`:** tokens expiring in 6 days are refreshed; tokens expiring in 30 days are not.
  - **`TestRefresh_190`:** the account is paused with status `token_expired`.
  - **`TestRetention_Table`:** for each rule, a row one second older than its age is removed and a row one second younger is kept.
  - **`TestRetention_KeepsLiveRuns`:** a Waiting run 15 days old (impossible in practice, but safe) is kept.
  - **`TestRetention_Batches`:** 12,001 old dedup rows → all deleted, in 3 statements.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: token refresh and retention jobs (design 4.2, 9.5)"`.

### Task 14: Metrics, JSON logs, alert rules

**Files:**
- Create: `internal/observe/metrics.go`, `internal/observe/log.go`, `internal/observe/metrics_test.go`, `deploy/prometheus/alerts.yml`, `deploy/prometheus/prometheus.yml`, `deploy/grafana/dashboard.json`
- Modify: `cmd/mc/run.go` (JSON slog handler, `/metrics` on the admin listener), `internal/ingest/webhook.go`, `internal/engine/stepjob.go`, `internal/dispatch/tick.go`, `internal/meta/graph/client.go` (`Observer` implementation)

**Interfaces:**
- Produces `observe.Metrics`, registered on its own `prometheus.Registry`. Names:
  - `mc_webhook_requests_total{code}`
  - `mc_webhook_duration_seconds`
  - `mc_dead_letters_total`
  - `mc_dispatcher_lag_seconds` (a gauge: the oldest due Queued run's `now − max(due_at, next_slot)`)
  - `mc_step_outcomes_total{step,outcome}`
  - `mc_send_api_messages_total`
  - `mc_delivery_uncertain_total`
  - `mc_meta_calls_total{kind,status}`
  - `mc_meta_app_usage_percent`
  - `mc_account_paused{account_id,reason}`
  - `mc_token_expires_seconds{account_id}`
  - `mc_account_resubscribed_total`
  - `mc_messages_sent_today{account_id}` (inbox guard)
- `observe.NewLogger(w io.Writer) *slog.Logger` writes JSON. The logger is used with `comment_id` and `run_id` attributes wherever those exist.
- `alerts.yml` has one rule per §9.3 alert:
  - webhook 5xx for 2 min;
  - dead letters;
  - dispatcher lag > 10 s;
  - uncertain > 0.1% of Send API messages over 1 h;
  - a token expiring within 7 days;
  - app usage > 80%;
  - an account paused;
  - an account resubscribed;
  - the inbox guard at 60,000 per day.

  The uptime probe is external and documented in Task 15.

- [ ] **Step 1: Write the failing tests.**
  - **`TestMetrics_Registered`:** every name above appears in `/metrics` output after one use.
  - **`TestWebhookMetrics`:** a signed webhook → `mc_webhook_requests_total{code="200"}` is 1.
  - **`TestAlertsFile`:**
    - parse `alerts.yml` as YAML;
    - each §9.3 alert name is present;
    - each `expr` references only metric names this package defines.
  - **`TestLogger_NoSecrets`:** logging a `graph.Config` and `config` prints no secret fields. Give those types `LogValue` methods that redact them.
- [ ] **Step 2: Run the tests and see them fail.** Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the tests.** Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -m "feat: Prometheus metrics, JSON logs, alert rules (design 9.3)"`.

### Task 15: Operator commands, Docker stack, guide and end-to-end test

**Files:**
- Create: `cmd/mc/ops.go`, `cmd/mc/ops_test.go`, `cmd/mc/e2e_test.go`, `Dockerfile`, `.dockerignore`, `compose.yaml`, `docs/docker.md`
- Modify: `cmd/mc/main.go`, `README.md`

**Interfaces:**
- **`mc resubscribe`:** runs `CheckSubscriptions` once, now (§6, §8.8).
- **`mc replay-dead-letters [--dry-run]`:**
  - sends dead letters back through T1's per-entry path;
  - for messaging entries, only those less than 48 h old;
  - deletes each one that is stored;
  - prints the counts (§8.8).
- **`Dockerfile`:**
  - a multi-stage build from `golang:1.27` to `gcr.io/distroless/static-debian12:nonroot`;
  - `CGO_ENABLED=0`;
  - entrypoint `/mc`.
- **`compose.yaml`** has these services:
  - `postgres:17` with a named volume and a healthcheck;
  - `migrate` (`mc migrate`, one-shot);
  - `app` (`mc run`; `depends_on` migrate completing successfully; healthcheck on `/healthz` through `mc healthcheck`, a tiny subcommand, because distroless has no curl; `restart: unless-stopped`; port 8080 internal only; admin `127.0.0.1:8081:8081` with `MC_ADMIN_ADDR=0.0.0.0:8081` inside);
  - `cloudflared` (a named tunnel from `TUNNEL_TOKEN`, routing only `/webhook` and `/meta/*` to `app:8080`; the ingress rules are documented);
  - `backup` (nightly `pg_dump` to `./backups`, keeping 14 days);
  - `prometheus` and `grafana` under profile `monitoring`.
  - Secrets come from an env file named in the guide, never committed.
- **`docs/docker.md`**, as numbered steps:
  1. Create the Meta app with Instagram Login. List the exact products and permissions.
  2. Set the redirect URI to `MC_ADMIN_URL/auth/instagram/callback`. If Meta refuses `http://localhost`, put the admin listener behind a Cloudflare Access hostname.
  3. Set the webhook URL and verify token, and subscribe the fields `comments`, `messages` and `messaging_postbacks`.
  4. Generate `MC_TOKEN_KEY` with `openssl rand -base64 32`.
  5. Run `docker compose up -d`, then `docker compose run --rm app admin set-password --email you@example.com`.
  6. Open `http://localhost:8081`.
  7. Restore from backup.
  8. Set Mac sleep settings.
  9. Set up an outside uptime probe on `https://<tunnel-host>/healthz`.
  10. Read the open questions to check at the first deploy: §12.2, and the Graph URLs from Global Constraints.
- **`cmd/mc` `TestEndToEnd`** (the proof that the app is usable):
  - an `httptest` fake Graph server implements every endpoint of Tasks 4–5 and records the calls;
  - `run` is started with both listeners on random ports and every base URL pointing at the fake;
  - the fake clock is not possible in `run`, so the test uses the real clock and small limits through a test `limits.yaml` (`send_api` 100/s, `private_reply` start 3600/h);
  - steps:
    1. `admin set-password`;
    2. login;
    3. connect through `/auth/instagram/start` → fake authorize → callback;
    4. create a workflow on fake reel R1 with greeting → link;
    5. publish;
    6. POST a signed comment webhook "LINK";
    7. wait up to 10 s until the fake recorded a private reply to that comment with a button whose payload is `r:<id>:greeting`;
    8. POST a signed postback webhook with that payload;
    9. wait until the fake recorded a DM with the link URL;
    10. `GET /api/runs?workflow=` shows the run Done with greeting `sent` and link `sent`.
  - Every request the fake receives goes to its own host; the test fails if any other host is dialed (a custom `DialContext` that allows only `127.0.0.1`).

- [ ] **Step 1: Write the failing tests.**
  - `TestEndToEnd` as above.
  - `TestReplayDeadLetters`: a comment entry is stored and deleted; a 49 h old messaging entry is skipped and kept; `--dry-run` changes nothing.
  - `TestResubscribeCommand`.
- [ ] **Step 2: Run the tests and see them fail.** Run `go test ./cmd/mc -run 'TestEndToEnd|TestReplayDeadLetters|TestResubscribe' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement the commands, the Dockerfile, the compose file and the guide.**
- [ ] **Step 4: Verify.**
  1. Run `go test ./... -race -count=1`. Expected: PASS.
  2. Run `docker build -t mc:dev .`. Expected: success.
  3. Run `docker compose -f compose.yaml config -q`. Expected: no output.
  4. Run `docker compose -f compose.yaml up -d postgres migrate app` with a throwaway env file in the scratchpad (dummy secrets, the `MC_GRAPH_BASE` and OAuth URLs pointing at `http://127.0.0.1:9`, so any Meta call fails fast). Expected: `curl -s localhost:8081/healthz` prints `ok`.
  5. Run `docker compose down -v`.
- [ ] **Step 5: Commit.** `git commit -m "feat: operator commands, Docker stack, guide, end-to-end test"`.

---

## Rulings made while planning

Record these in the ledger as `Ruling P1`–`P6`.

- **P1:** Google sign-in, replicas and the app-level subscription read move to slice 3. Slice 2 targets the self-host edition, which needs neither. Cost if wrong: the hosted edition starts one slice later.
- **P2:** The UI is server-rendered `html/template` over the same `web.Service` as `/api`. That means no JS toolchain, and the Go tests can check the HTML. Cost if wrong: a richer editor later needs a JS rewrite of the editor page only.
- **P3:** The OAuth callback lives on the admin listener (`MC_ADMIN_URL`), because the session cookie is there. Cost if wrong: if Meta refuses an http localhost redirect, self-hosters need an https admin hostname (documented in the guide).
- **P4:** The Graph defaults are `graph.instagram.com` at `v27.0`, because the prototype used v27.0. Every URL can be overridden. Cost if wrong: one env var at the first deploy.
- **P5:** `run_events` is a new table rather than widening `run_steps`'s unique key. Throttles and retries are events, not step results. Cost if wrong: one extra join in the ledger query.
- **P6:** The private-reply retry cap is 6 Retries, so 7 attempts in all. At the 30 s × 2ⁿ backoff capped at 10 min, that spans about 26 minutes. Cost if wrong: one `limits.yaml` value.

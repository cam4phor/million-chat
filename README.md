# million-chat

Comment-to-DM automation for Instagram reels: a person comments on a reel, gets a DM, taps a button, and gets the link. Built in Go on Postgres and River.

**Status:** slices 1 and 2 are built: the engine, the web UI and API, metrics, and the Docker stack. The design is in [docs/design.md](docs/design.md); the 34 scenarios in §8.9 are the test suite. To run it, follow the [self-host guide](docs/docker.md).

## Configuration

`mc run` reads the environment only. A missing required value stops it with a non-zero exit and a message that names the variable (never the value).

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DATABASE_URL` | yes | | Postgres connection URL (`pool_max_conns` in the URL is overridden by `MC_DB_MAX_CONNS`) |
| `MC_APP_ID` | yes | | the Meta app's Instagram Login client id (the Instagram app ID) |
| `MC_APP_SECRET` | yes | | Meta app secret: verifies webhook signatures and signs the OAuth code exchange |
| `MC_VERIFY_TOKEN` | yes | | token for Meta's webhook subscription check |
| `MC_TOKEN_KEY` | yes | | base64 of exactly 32 bytes (`openssl rand -base64 32`); encrypts stored Instagram tokens with AES-GCM. Losing it makes stored tokens unreadable |
| `MC_PUBLIC_URL` | yes | | the public listener's address as Meta reaches it, e.g. `https://mc.example.com` |
| `MC_ADDR` | no | `:8080` | public listener: `/webhook`, `/meta/*` and `/healthz` only |
| `MC_ADMIN_ADDR` | no | `127.0.0.1:8081` | admin listener: the UI, `/api`, `/auth`, `/metrics` and `/healthz`. Keep it on localhost; reach it remotely through a VPN or Cloudflare Access. `compose.yaml` sets `0.0.0.0:8081` inside the container and publishes it on the host's loopback only |
| `MC_ADMIN_URL` | no | `http://localhost:8081` | the admin UI's address as your browser reaches it; the OAuth redirect URI is this plus `/auth/instagram/callback`; `https://` makes the session cookie Secure |
| `MC_STEP_WORKERS` | no | `200` | workers per step queue, and the dispatcher's share base (design §3.2) |
| `MC_DB_MAX_CONNS` | no | `40` | database pool size, at least 4. Keep it above the periodic jobs' needs plus the busiest step queue you expect |
| `MC_LIMITS_FILE` | no | embedded defaults | path of a `limits.yaml` that overrides the rates and timings of design §9.4; any key you omit keeps its default |
| `MC_GRAPH_BASE` | no | `https://graph.instagram.com` | base URL of the Graph API |
| `MC_GRAPH_VERSION` | no | `v27.0` | Graph API version, the path segment after the base URL |
| `MC_IG_OAUTH_URL` | no | `https://www.instagram.com/oauth/authorize` | Instagram Login authorize page |
| `MC_IG_TOKEN_URL` | no | `https://api.instagram.com/oauth/access_token` | Instagram Login code-exchange endpoint |

`mc migrate` needs only `DATABASE_URL`. So does `mc admin set-password --email you@example.com`, which reads the password (at least 12 characters) from stdin: the first run creates the admin and the workspace, later runs change the password and sign out existing sessions. `GET /healthz` answers 200 while the database pings and the process is not shutting down, otherwise 503.

## Commands

| Command | Does |
|---|---|
| `mc migrate` | apply the database migrations (needs `DATABASE_URL`) |
| `mc run` | serve both listeners and run the workers |
| `mc admin set-password --email E` | create the admin or change its password (read from stdin) |
| `mc resubscribe` | run the hourly subscription check now: resubscribe dropped accounts and backfill the gap (design §8.8) |
| `mc replay-dead-letters [--dry-run]` | send dead-lettered webhook entries back through ingest: all comments, messaging entries under 48 h old; a stored one is deleted; prints the counts |
| `mc healthcheck` | exit 0 if `http://127.0.0.1:<MC_ADMIN_ADDR port>/healthz` answers 200 within 2 s, 1 otherwise (used by the compose healthcheck) |

## Contributing

We recommend [repowise](https://github.com/repowise-dev/repowise) for code search and repository docs. The index is generated per clone and not committed; only `.repowise/config.yaml` is shared.

```sh
pip install repowise
repowise init --no-prose   # build the index; no model or API key needed
repowise hook install      # re-sync the index after every commit
```

`.mcp.json` starts the repowise MCP server for Claude Code, Codex or Cursor in this folder.

# million-chat

Comment-to-DM automation for Instagram reels: a person comments on a reel, gets a DM, taps a button, and gets the link. Built in Go on Postgres and River.

**Status:** design frozen, build not started. The design is in [docs/design.md](docs/design.md); the 34 scenarios in §8.9 are the first test suite.

## Configuration

`mc run` reads the environment only. A missing required value stops it with a non-zero exit and a message that names the variable (never the value).

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DATABASE_URL` | yes | | Postgres connection URL (`pool_max_conns` in the URL is overridden by `MC_DB_MAX_CONNS`) |
| `MC_APP_SECRET` | yes | | Meta app secret, used to verify webhook signatures |
| `MC_VERIFY_TOKEN` | yes | | token for Meta's webhook subscription check |
| `MC_STEP_WORKERS` | no | `200` | workers per step queue, and the dispatcher's share base (design §3.2) |
| `MC_DB_MAX_CONNS` | no | `40` | database pool size, at least 4. Keep it above the periodic jobs' needs plus the busiest step queue you expect |
| `MC_PUBLIC_URL` | yes | | the public listener's address as Meta reaches it, e.g. `https://mc.example.com` |
| `MC_ADDR` | no | `:8080` | public listener: `/webhook`, `/meta/*` and `/healthz` only |
| `MC_ADMIN_ADDR` | no | `127.0.0.1:8081` | admin listener: the UI, `/api`, `/auth`, `/metrics` and `/healthz`. Keep it on localhost; reach it remotely through a VPN or Cloudflare Access |
| `MC_ADMIN_URL` | no | `http://localhost:8081` | the admin UI's address as your browser reaches it; `https://` makes the session cookie Secure |

`mc migrate` needs only `DATABASE_URL`. So does `mc admin set-password --email you@example.com`, which reads the password (at least 12 characters) from stdin: the first run creates the admin and the workspace, later runs change the password and sign out existing sessions. `GET /healthz` answers 200 while the database pings and the process is not shutting down, otherwise 503.

## Contributing

We recommend [repowise](https://github.com/repowise-dev/repowise) for code search and repository docs. The index is generated per clone and not committed; only `.repowise/config.yaml` is shared.

```sh
pip install repowise
repowise init --no-prose   # build the index; no model or API key needed
repowise hook install      # re-sync the index after every commit
```

`.mcp.json` starts the repowise MCP server for Claude Code, Codex or Cursor in this folder.

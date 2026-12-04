# Self-host guide (Docker Compose)

This guide runs million-chat on one machine with Docker Compose: Postgres, the app, a Cloudflare tunnel that exposes only the webhook, nightly backups and, optionally, Prometheus and Grafana. The design behind it is in [design.md](design.md) §6 and §9.

Throughout, `mc.example.com` stands for the public hostname of your tunnel and `you@example.com` for your own email. Replace both.

## What runs

| Service | What it does | Reachable at |
|---|---|---|
| `postgres` | Postgres 17 on the `pgdata` volume | compose network only |
| `migrate` | `mc migrate`, one-shot; `app` starts after it exits 0 | none |
| `app` | `mc run`: webhook ingest, workers and the admin UI | public listener `app:8080` (compose network); admin listener `http://localhost:8081` (host loopback only) |
| `cloudflared` | named tunnel; exposes only `/webhook` and `/meta/*` | `https://mc.example.com` |
| `backup` | `pg_dump` to `./backups` at start and nightly at 03:00 UTC; keeps 14 days | none |
| `prometheus`, `grafana` | profile `monitoring`, off by default | `http://localhost:9090`, `http://localhost:3000` |

## 1. Create the Meta app with Instagram Login

1. In the Meta developer dashboard, create an app of type **Business**.
2. Add the product **Instagram** and choose **API setup with Instagram login**. (Do not use the Facebook Login variant.)
3. Under the Instagram product's permissions, add exactly these three:
   - `instagram_business_basic`
   - `instagram_business_manage_messages`
   - `instagram_business_manage_comments`
4. Add your Instagram professional (Business or Creator) account as an Instagram tester or app role while the app is in development mode, and accept the invitation in the Instagram app.
5. From the app's settings, note the **Instagram app ID** (this is `MC_APP_ID`) and the **Instagram app secret** (this is `MC_APP_SECRET`).

Whether a development-mode app can serve your own account for this use is still unconfirmed (design §12.2, question 2). Check it in step 10.

## 2. Set the OAuth redirect URI

In the Instagram Login settings, add this as a valid OAuth redirect URI:

```text
<MC_ADMIN_URL>/auth/instagram/callback
```

With the default `MC_ADMIN_URL` that is `http://localhost:8081/auth/instagram/callback`.

If Meta refuses an `http://localhost` redirect, put the admin listener behind a Cloudflare Access hostname (for example `https://admin.mc.example.com`, with an Access policy that allows only you). Then set `MC_ADMIN_URL=https://admin.mc.example.com` and use that origin for the redirect URI. The session cookie is then marked Secure. Do not publish the admin listener any other way: the UI and `/api` have no protection except the login.

## 3. Set the webhook URL and verify token

In the Instagram product's webhook settings:

1. Callback URL: `https://mc.example.com/webhook`
2. Verify token: any long random string; the same value goes in `MC_VERIFY_TOKEN`.
3. Subscribe to the fields `comments`, `messages` and `messaging_postbacks`.
4. Also set the deauthorize callback to `https://mc.example.com/meta/deauth` and the data deletion request URL to `https://mc.example.com/meta/delete`.

Meta verifies the callback URL when you save it, so the stack (step 5) and the tunnel must already be running. Do the Meta webhook step after step 5 if the save is refused.

The app itself subscribes each connected account to the same three fields when you connect it, and again every hour.

### Tunnel rules

Create a named tunnel in the Cloudflare Zero Trust dashboard (Networks, Tunnels), copy its token into `TUNNEL_TOKEN`, and give it a public hostname `mc.example.com` with these ingress rules, in this order:

| # | Path | Service |
|---|---|---|
| 1 | `^/webhook$` | `http://app:8080` |
| 2 | `^/meta/.*` | `http://app:8080` |
| 3 | `^/healthz$` | `http://app:8080` |
| 4 | (catch-all) | `http_status:404` |

Rule 3 exists for the outside uptime probe (step 9); it shows only `ok`. Nothing else is reachable from the internet: the UI, `/api`, `/auth` and `/metrics` live on the admin listener only.

## 4. Create the env file

Compose reads secrets from an env file that is never committed. The default is `mc.env` next to `compose.yaml` (it is in `.gitignore`); to use another path, set `MC_ENV_FILE=/path/to/file` in your shell before every `docker compose` command.

Generate the token key and a database password:

```sh
openssl rand -base64 32   # MC_TOKEN_KEY: encrypts stored Instagram tokens
openssl rand -hex 24      # POSTGRES_PASSWORD
```

Keep a copy of `MC_TOKEN_KEY` somewhere safe. Without it, the stored tokens (and so every connected account) are unreadable after a restore.

Write `mc.env`:

```sh
POSTGRES_PASSWORD=<the database password>
DATABASE_URL=postgres://mc:<the database password>@postgres:5432/mc?sslmode=disable
MC_APP_ID=<Instagram app ID>
MC_APP_SECRET=<Instagram app secret>
MC_VERIFY_TOKEN=<the verify token from step 3>
MC_TOKEN_KEY=<output of openssl rand -base64 32>
MC_PUBLIC_URL=https://mc.example.com
TUNNEL_TOKEN=<the tunnel token>
# Only if you use a Cloudflare Access hostname for the admin UI (step 2):
# MC_ADMIN_URL=https://admin.mc.example.com
```

`MC_ADDR` and `MC_ADMIN_ADDR` are set by `compose.yaml`; do not put them in the env file. Every other setting is in the [README's configuration table](../README.md#configuration).

## 5. Start the stack and set the admin password

```sh
docker compose up -d
docker compose run --rm app admin set-password --email you@example.com
```

The second command reads the password (at least 12 characters) from standard input, one line. To keep the password out of your shell history and the process list, read it without echo and pipe it in:

```sh
read -s PW; printf '%s\n' "$PW" | docker compose run --rm -T app admin set-password --email you@example.com; unset PW
```

Check that everything is up:

```sh
docker compose ps          # app should say (healthy); migrate says Exited (0)
curl -s http://localhost:8081/healthz   # prints: ok
```

Without a tunnel token, `cloudflared` restarts in a loop. Either fill in `TUNNEL_TOKEN` or run `docker compose up -d postgres migrate app backup` for a local-only try-out.

To add monitoring: `docker compose --profile monitoring up -d`. In Grafana (`http://localhost:3000`), add a Prometheus data source at `http://prometheus:9090`, then import `deploy/grafana/dashboard.json` and choose that source. The alert rules are `deploy/prometheus/alerts.yml`.

## 6. Open the UI and connect an account

Open `http://localhost:8081`, sign in with the email and password from step 5, choose **Connect Instagram**, and approve. The account shows as active once the app has subscribed it to the webhook fields.

Then pick a reel, set a keyword and the messages, and publish. Comment the keyword from a second Instagram account to test.

Operator commands (run inside the stack):

| Command | Does |
|---|---|
| `docker compose run --rm app resubscribe` | run the hourly subscription check now |
| `docker compose run --rm app replay-dead-letters --dry-run` | count the dead letters that would be replayed |
| `docker compose run --rm app replay-dead-letters` | send dead letters back through the webhook path after a fix: all comments, and messaging entries under 48 hours old; each stored one is deleted |

## 7. Restore from backup

Backups are `./backups/mc-<UTC timestamp>.sql.gz`, written at start and every night at 03:00 UTC; files older than 14 days are deleted. Copy them off the machine as well; a backup on the same disk does not survive the disk.

To restore into a fresh database:

```sh
docker compose stop app cloudflared
docker compose exec -T postgres psql -U mc -d postgres -c 'DROP DATABASE mc' -c 'CREATE DATABASE mc OWNER mc'
gunzip -c backups/mc-<timestamp>.sql.gz | docker compose exec -T postgres psql -U mc -d mc
docker compose up -d
```

`MC_TOKEN_KEY` must be the same as when the backup was taken. After a restore, run `docker compose run --rm app resubscribe`: it resubscribes any account Meta dropped and backfills the comments of the gap.

## 8. Mac sleep settings

If the stack runs on a Mac, a sleeping Mac stops answering Meta, and Meta unsubscribes the app after about an hour of failed webhooks (the hourly check resubscribes and backfills, but comments wait until then).

- System Settings, Battery (or Energy): turn on **Prevent automatic sleeping when the display is off** and, on a laptop, keep it on power.
- Turn off **Put hard disks to sleep when possible**.
- Or run `caffeinate -s` in a terminal (or `sudo pmset -a sleep 0` once) so the Mac never sleeps on power.
- In Docker Desktop settings, turn on **Start Docker Desktop when you sign in**; the services have `restart: unless-stopped`, so they return on their own.

## 9. Outside uptime probe

Nothing inside the stack can tell you that the stack, the machine or the tunnel is down. Set up a probe from outside (an uptime service, or a cron job on another machine) that requests:

```text
https://mc.example.com/healthz
```

and alerts on anything but a 200 with the body `ok`. It answers 200 only while the process is up and its database pings, so one probe covers the tunnel, the app and Postgres. It needs tunnel rule 3 from step 3.

## 10. Check at the first deploy

Design §12.2 lists what is still open. These can only be settled against the live Meta app, so check them at the first deploy and write down the answers:

1. Which Meta limit applies to the follow check (`is_user_follow_business`)?
2. Can a development-mode app serve your own account for this use? If not, the fallback is that a separate app receives the webhooks and forwards them.
3. The exact subcode of "already has a reply".
4. Does an app-level unsubscribe show in each account's `subscribed_apps`, and does re-posting it undo the unsubscribe?
7. How soon does a sent DM show in the Conversations API? The delivery check waits 30 seconds; if Meta is slower, a delivered greeting can be sent twice.

(Questions 5 and 6 of §12.2 are about hosted pricing and a later feature; they do not affect a self-host deploy.)

Also check the Graph defaults. The app calls these unless you override them, and each is one environment variable:

| Variable | Default |
|---|---|
| `MC_GRAPH_BASE` | `https://graph.instagram.com` |
| `MC_GRAPH_VERSION` | `v27.0` |
| `MC_IG_OAUTH_URL` | `https://www.instagram.com/oauth/authorize` |
| `MC_IG_TOKEN_URL` | `https://api.instagram.com/oauth/access_token` |

The version `v27.0` is the one the prototype used. If Meta has retired it or your app is pinned to another, set `MC_GRAPH_VERSION` and run `docker compose up -d` again. If connecting an account fails at the authorize page, compare the OAuth URL with the one shown in your app's Instagram Login settings.

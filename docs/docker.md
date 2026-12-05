# Self-host guide (Docker Compose)

This guide runs million-chat on one machine with Docker Compose: Postgres, the app, a Cloudflare tunnel that exposes only the webhook, the Meta callbacks and a health probe, nightly backups and, optionally, Prometheus and Grafana. The design behind it is in [design.md](design.md) §6 and §9.

You need Docker Compose 2.24 or later (the env files below use its `path`/`required` form) and a Cloudflare account with a domain.

Throughout, `mc.example.com` stands for the public hostname of your tunnel and `you@example.com` for your own email. Replace both.

## What runs

| Service | What it does | Reachable at |
|---|---|---|
| `postgres` | Postgres 17.12 on the `pgdata` volume | compose network only |
| `migrate` | `mc migrate`, one-shot; `app` starts after it exits 0 | none |
| `app` | `mc run`: webhook ingest, workers and the admin UI | public listener `app:8080` (compose network); admin listener `http://localhost:8081` (host loopback only; reachable from the internet only if you add the Access hostname of step 2) |
| `cloudflared` | named tunnel; exposes only `/webhook`, `/meta/*` and `/healthz` (plus the admin hostname of step 2, if you add one) | `https://mc.example.com` |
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

### If Meta refuses the `http://localhost` redirect

Meta may require an HTTPS redirect URI. If the dashboard refuses `http://localhost:8081/auth/instagram/callback`, publish the admin UI on its own hostname, protected by Cloudflare Access, and use that hostname as `MC_ADMIN_URL`. This is the only way the admin listener is ever reachable from outside the machine, and the login is then not the only protection. Replace `admin.mc.example.com` with your own hostname:

1. Create the tunnel first, as in "Tunnel rules" under step 3, if you have not. In the Cloudflare Zero Trust dashboard, open it (Networks, Tunnels), then **Public Hostname**, and add `admin.mc.example.com` with service `http://app:8081`. Put this rule above the catch-all `http_status:404` rule; the webhook rules of step 3 stay as they are.
2. In Zero Trust, open Access, Applications, and add a **Self-hosted** application for `admin.mc.example.com` (the whole hostname, no path).
3. Give the application one policy with action **Allow** and an Include rule of **Emails** set to `you@example.com` only. Add no other policy, and no bypass rule. The Access login must sit in front of every path, including `/auth/instagram/callback`, which your own browser reaches after you approve in Meta.
4. In `mc.env` (step 4), set `MC_ADMIN_URL=https://admin.mc.example.com`, then run `docker compose up -d` so the app restarts with it. The session cookie is now marked Secure.
5. In the Instagram Login settings, set the valid OAuth redirect URI to `https://admin.mc.example.com/auth/instagram/callback`, and open the UI at `https://admin.mc.example.com` from now on.
6. Check it: `https://admin.mc.example.com` must show the Access login first, and only then the app's own sign-in. Check `https://mc.example.com/` still answers 404.

Notes on this setup:

- `/metrics` is on the same listener, so it is also behind Access. Prometheus reaches it inside the compose network and is not affected.
- Every request now reaches the app from cloudflared, so the per-IP login limit becomes one limit shared by everyone behind the hostname. With Access in front and only you allowed, this does not matter.
- Do not publish the admin listener any other way.

## 3. Set the webhook URL and verify token

In the Instagram product's webhook settings:

1. Callback URL: `https://mc.example.com/webhook`
2. Verify token: any long random string; the same value goes in `MC_VERIFY_TOKEN`.
3. Subscribe to the fields `comments`, `messages` and `messaging_postbacks`.
4. Also set the deauthorize callback to `https://mc.example.com/meta/deauth` and the data deletion request URL to `https://mc.example.com/meta/delete`.

Meta verifies the callback URL when you save it, so the stack (step 5) and the tunnel must already be running. If the save is refused, finish steps 4 and 5 first and then come back to this step.

The app itself subscribes each connected account to the same three fields when you connect it, and again every hour.

### Tunnel rules

Create a named tunnel in the Cloudflare Zero Trust dashboard (Networks, Tunnels), copy its token into `tunnel.env` as `TUNNEL_TOKEN`, and give it a public hostname `mc.example.com` with these ingress rules, in this order:

| # | Path | Service |
|---|---|---|
| 1 | `^/webhook$` | `http://app:8080` |
| 2 | `^/meta/.*` | `http://app:8080` |
| 3 | `^/healthz$` | `http://app:8080` |
| 4 | (catch-all) | `http_status:404` |

The admin hostname of step 2, if you add one, is a separate public hostname on this tunnel with its own rule (`http://app:8081`); it does not change these four.

Rule 3 exists for the outside uptime probe (step 9); it shows only `ok`. Through `mc.example.com` nothing else is reachable: the UI, `/api`, `/auth` and `/metrics` live on the admin listener, which reaches the internet only through the Access hostname of step 2, if you add one.

## 4. Create the env file

Compose reads secrets from three env files next to `compose.yaml`, so each service sees only its own: `mc.env` (the app and the migration), `postgres.env` (Postgres and the backup job) and `tunnel.env` (cloudflared). All three are in `.gitignore`. To use other paths, set `MC_ENV_FILE`, `MC_POSTGRES_ENV_FILE` or `MC_TUNNEL_ENV_FILE` in your shell before every `docker compose` command.

Generate the token key and a database password:

```sh
openssl rand -base64 32   # MC_TOKEN_KEY: encrypts stored Instagram tokens
openssl rand -hex 24      # POSTGRES_PASSWORD
```

Keep a copy of `MC_TOKEN_KEY` somewhere safe. Without it, the stored tokens (and so every connected account) are unreadable after a restore.

Write `postgres.env`:

```sh
POSTGRES_PASSWORD=<the database password>
```

Write `tunnel.env`:

```sh
TUNNEL_TOKEN=<the tunnel token>
```

Write `mc.env`:

```sh
DATABASE_URL=postgres://mc:<the database password>@postgres:5432/mc?sslmode=disable
MC_APP_ID=<Instagram app ID>
MC_APP_SECRET=<Instagram app secret>
MC_VERIFY_TOKEN=<the verify token from step 3>
MC_TOKEN_KEY=<output of openssl rand -base64 32>
MC_PUBLIC_URL=https://mc.example.com
# Only if Meta refused the http://localhost redirect (step 2):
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

Without a tunnel token, `cloudflared` restarts in a loop. Either fill in `tunnel.env` or run `docker compose up -d postgres migrate app backup` for a local-only try-out.

To add monitoring: `docker compose --profile monitoring up -d`. In Grafana (`http://localhost:3000`), add a Prometheus data source at `http://prometheus:9090`, then import `deploy/grafana/dashboard.json` and choose that source. The alert rules are `deploy/prometheus/alerts.yml`.

## 6. Open the UI and connect an account

Open `http://localhost:8081` (or your `MC_ADMIN_URL`, if you set one in step 2), sign in with the email and password from step 5, choose **Connect with Instagram** (or **Connect with Facebook**, below), and approve. The account shows as active once the app has subscribed it to the webhook fields.

### Connect with Facebook instead

Use **Connect with Facebook** if your Meta app has no Instagram Login (its Instagram use case offers only "Unified login" and "Facebook login"), or to send DMs through the Facebook Page linked to the Instagram account. Meta then counts those sends against the Page instead of the Instagram account. Instagram's own limits on how fast you may message people do not change.

1. In the Meta app, add the permissions `instagram_basic`, `instagram_manage_messages`, `instagram_manage_comments`, `pages_show_list`, `pages_read_engagement` and `pages_manage_metadata`.
2. In **Facebook Login for Business → Settings**, add `<MC_ADMIN_URL>/auth/facebook/callback` as a valid OAuth redirect URI.
3. In **Facebook Login for Business → Configurations**, create a configuration with a **User access token**, those permissions, and the Pages and Instagram accounts as assets. Set `MC_FB_CONFIG_ID` to its id.
4. Choose **Connect with Facebook**, sign in with the Facebook user who manages the Page, and select the Page and its Instagram account.

Every Instagram account linked to a Page you select is connected. Its token is the Page's token, which does not expire, and all its calls go to `graph.facebook.com`. Comments, messages and postbacks arrive through the app's Instagram webhook fields (step 3). The app also subscribes to the Page, which needs `pages_manage_metadata`. If your app cannot get that permission, turn on **Webhook Subscription** for the account under **Use cases → Instagram API → API setup with Unified login → Generate access tokens**; million-chat then treats the subscription as managed there and still backfills comments every hour.

An account connected with Instagram can instead link its Page later: in **Settings**, choose **Connect Facebook Page** under the account. DMs and private replies then go through the Page; public replies and follow checks keep the Instagram token.

If Meta refuses one message through the Page (code 230 or subcode 2534001), that message goes out once more, through the Instagram account. If Meta rejects the Page token itself (code 190, 10 or 200 to 299), the Page link is removed and later sends use the account's own token. A timeout is never sent twice.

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

(The numbers are those of §12.2. Questions 5 and 6 are about hosted pricing and a later feature; they do not affect a self-host deploy.)

Then two checks of your own setup:

- Does Meta accept your OAuth redirect URI? If it refuses `http://localhost`, use the Access hostname of step 2 before you try to connect.
- Deauthorize your test app once from Instagram's settings and confirm the account shows as deauthorized in the UI. If it does not, Meta's callback used an id the app did not match; reconnect and report it.

Also check the Graph defaults. The app calls these unless you override them, and each is one environment variable:

| Variable | Default |
|---|---|
| `MC_GRAPH_BASE` | `https://graph.instagram.com` |
| `MC_GRAPH_VERSION` | `v27.0` |
| `MC_IG_OAUTH_URL` | `https://www.instagram.com/oauth/authorize` |
| `MC_IG_TOKEN_URL` | `https://api.instagram.com/oauth/access_token` |
| `MC_FB_GRAPH_BASE` | `https://graph.facebook.com` |
| `MC_FB_OAUTH_URL` | `https://www.facebook.com/<MC_GRAPH_VERSION>/dialog/oauth` |
| `MC_FB_CONFIG_ID` | unset (the dialog asks for a scope) |

The version `v27.0` is the one the prototype used. If Meta has retired it or your app is pinned to another, set `MC_GRAPH_VERSION` and run `docker compose up -d` again. If connecting an account fails at the authorize page, compare the OAuth URL with the one shown in your app's Instagram Login settings.

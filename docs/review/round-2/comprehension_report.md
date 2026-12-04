# Round 2 · Stage 6 · Comprehension test (egm-comprehension)

## What this proposes
million-chat v2: a Go rewrite (one binary `mc` with roles ingest, route workers, step workers, web) on Postgres 17 + River, run under Docker Compose behind a named Cloudflare tunnel. Many workspaces, many Instagram accounts, one workflow per reel; trigger + up to 3 actions (public reply, greeting with button, optional follow gate, send link); per-comment ledger with Replay. Webhooks durable before 200; routing by account id + media id; each step's send time fixed at enqueue by reserving a slot in a per-account, per-limit rate bucket (FIFO, no slot past 6.5-day expiry). Meta error codes map to Throttle/Retry/Fail. Stress target 1M comments/day on 2 vCPU / 4 GB, reachable only spread over ≥ 56–209 accounts.

## How the existing system works, per this document
Python on one Mac, one hard-coded reel of one account (launchd args). `webhook_receiver.py` checks HMAC and appends to `events.jsonl`, answering 200 before the write. `hook_worker.py` sends greetings, public replies and links after a follow check; rate limits from error text; can double-send a link after a crash. Meta call shapes and backoff values carry over.

## Findings (0 blockers, 7 major, 10 nits)
1. MAJOR ledger defined two ways: per comment (received/matched/repeat) vs run_steps keyed by run_id; where do "repeat" and unmatched comments live? (L36, 90, 92, 180, 195, 204)
2. MAJOR "Running" state invisible if set inside T3's uncommitted transaction (L196, 206, 235–236).
3. MAJOR step numbering: trigger = step 1 vs 1–3 actions vs UI 1–4 vs position (L32, 88, 177, 180, 205, 319).
4. MAJOR no worked end-to-end example: which actions Wait, when the follow check runs, the ask button, how sub selects the branch (L12, 88, 226, 236, 255–258).
5. MAJOR "public-reply token" vs slot reservation; "token" collides with access token (L95, 245, 257).
6. MAJOR contacts.last_user_msg_at has no writer (only comments + postbacks subscribed) (L102, 178, 238).
7. MAJOR references to an internal review the reader cannot see (L3, 391, 395–396).
Nits: 8 §9.6 should be §9.7 (L33); 9 server.py never introduced; 10 `app` bucket row underspecified; 11 Retry(d) vs fixed backoff; 12 200 calls/s and 700 jobs/s not derived; 13 "greetings expire" vs "first step"; 14 Meta terms undefined; 15 §3.1 "other page" label, 36 h figure not in table; 16 account pause effects undefined; 17 full role list missing.

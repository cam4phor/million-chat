# Stage 6 · Comprehension test (egm-comprehension)

## What this proposes
v2 rewrites the prototype as a single Go binary (`mc`) backed by one Postgres 17 database and run with Docker Compose. A cloudflared tunnel delivers Meta webhooks to an ingest role, which checks the signature, stores each event durably (deduplicated) and only then answers 200. A router role matches each comment to the one live workflow for that exact (account, media_id) and creates a run. Sender workers then carry the run through up to 3 action steps (Step 1 is the trigger), using one shared `jobs` table split into per-step queues, a token bucket per account and per Meta limit, and error-code-driven outcomes. Creators sign in with Google, connect 1–n Instagram professional accounts, build workflows in a UI and watch each comment in a ledger. Compute fits on a 2 vCPU / 4 GB pod; Meta's per-account limits decide delivery speed. Open source for self-hosting plus a paid hosted edition.

## How the existing system works, per this document
The prototype (`reels/million-chat`, `3eeef61`) is Python on one Mac for one reel of one account, hard-coded in launchd arguments. `webhook_receiver.py` checks the HMAC and appends webhooks to `events.jsonl`; `hook_worker.py` reads it and sends greetings, public replies and a link after a follow check. Four flaws: 200 before write; duplicate link after crash; rate limits from error text; one reel/one account.

## Findings (0 blockers, 10 major, 10 nits)
1. MAJOR L14–17 vs L173/L303: "must fix" duplicate link, but design accepts it.
2. MAJOR L79/L220: 80/h public-reply limit has no source.
3. MAJOR L79: public-reply sampling undefined (threshold, rule, what happens to unsampled step).
4. MAJOR L88 vs §8.3/8.6: per-account isolation and FIFO not explained with shared per-step queues and claim-then-reschedule.
5. MAJOR §4.1.4, L145–146, L247: where drafts live vs live version; trigger on unversioned row.
6. MAJOR L210: Waiting expiry undefined when the commenter never sent a message.
7. MAJOR L75 vs L179: testing on own reels vs "comments by the account itself are ignored".
8. MAJOR L12/73/321: follow-check mechanism (API, limit_kind), N, fallback contradictory.
9. MAJOR L230–235: error-table scopes ambiguous; code/subcode; codes unexplained.
10. MAJOR L151/281/318: River vs custom jobs table — which is library, which is ours.
11. NIT step numbering (trigger as step 1 vs position 1–4).
12. NIT "greeting" tied to a fixed step though steps are generic.
13. NIT why 6.5 days.
14. NIT which ~4 events per comment; which webhook fields subscribed.
15. NIT "postback" defined late.
16. NIT run state machine path incomplete; ledger vocabulary vs states.
17. NIT throttle backoff reset rule.
18. NIT "watchdog" undefined.
19. NIT deauth/delete: what is deleted; in-flight runs.
20. NIT 150–500 in-flight calls not derived.

# Platform evidence from the prototype's logs (read-only, 4 Dec 2026)

Sources (read only, nothing sent): the prototype's events.jsonl (2,266 comment webhooks, 1,092 echoes, 261 postbacks, 74 messages), hook.log, errors-full.log; Instagram MCP whoami, read_conversations, list_comments.

| §12 Q | Answer | Evidence |
|---|---|---|
| 3. Comment id = DM sender id? | **Yes, same id** | 10 of 10 DM participants (read_conversations) have the same id as `from.id` in their comment webhooks; 126 messaging sender ids also appear as comment `from.id`. |
| 2. Second private reply to one comment rejected? | **Yes** | hook.log 11:18:33 and 14:05:43: code -1, subcode 253402x (truncated in log), "The comment you are trying to reply to, already has a reply." |
| 6. Code 1 after delivery? | **Yes, it happened** | One commenter: greeting returned HTTP 500 code 1 "An unknown error has occurred" (11:44:21); the retry at 14:05:43 got "already has a reply", and the person tapped that greeting's button at 17:13:03. |
| 1. Does a tap open the window? | **Observed yes** (not a controlled test) | 256 taps; 110 follow asks and 122 links sent over the Send API after taps, no window errors (e.g. the same commenter: tap 17:13:03 → ask 17:13:11 → tap 17:26:33 → link 17:26:40). |
| 7. Prototype refusals and rate | **2534001 is not a pace refusal** | 2534001 (10×) = "The thread owner has archived or deleted this conversation, or the thread does not exist" — a per-person error. 2534014 (39×) = "The requested user cannot be found". Throttling came as code 4 "Application request limit reached" (67×, 13:00–16:59) while greetings ran at 14–34/h; later hours ran 86–110/h with no code 4. x-app-usage call_count at the throttle: 25–40%. |

Also confirmed: echoes are delivered on the `messages` field (1,092 in one day), so critic M7 is real.

## What this changes in the design
1. Q3: contacts keyed by (account, ig user id). Drop `igsid`, the second unique key, the contact-merge rule, the per-person advisory lock and the §11 "link twice" row.
2. Q2: a greeting can be retried safely; "already has a reply" counts as Sent. Uncertain greetings disappear; Uncertain stays only for Send API messages (ask, link, picker).
3. Q6: code 1 / 2 on a Send API message stays Uncertain.
4. Q1: build button mode only; direct mode moves to §10 as the fallback if Meta changes behaviour. (Owner may veto.)
5. Q7: 2534001 and 2534014 → Fail the run ("person unavailable"), no ramp cut. The ramp cuts on throttle codes (4, 17, 32, 613) on the private_reply bucket. Start rate stays 200/h only as a cautious default: the prototype never sent above 110/h, so nothing above that is observed. Code 4 said "Application request limit" at low usage with one account; per-account scope stays, alert stays.

## Reference limits (moved from design §3.1 in draft 7; read 4 Dec 2026)

| Limit | Wording | Source |
|---|---|---|
| Send API, Messenger rate-limit page | "300 calls per second per Instagram Professional account" | https://developers.facebook.com/documentation/business-messaging/messenger-platform/overview/rate-limiting |
| Send API (audio, video) | "10 calls per second per Instagram professional account" | https://developers.facebook.com/docs/instagram-platform/overview/ |
| App budget | "Calls within one hour = 200 * Number of Users"; app access token calls, not messaging | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Instagram calls budget | "Calls within 24 hours = 4800 * Number of Impressions"; "excluding messaging" | https://developers.facebook.com/docs/graph-api/overview/rate-limiting/ |
| Webhook retries (generic) | failed deliveries are retried for up to 36 hours | https://developers.facebook.com/docs/graph-api/webhooks/getting-started |

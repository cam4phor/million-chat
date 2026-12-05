# Generic workflows: cards with exits

*   **Author:** Chirag Vaswani. Decisions marked **[Claude]** were made by the
    drafting agent and are waiting for the author's confirmation.
*   **Status:** Draft, revision 3 (after review round 2)
*   **Date:** 2026-12-06
*   **Base:** `master` at 4c725a4. That commit already holds the live-review
    fixes: migrations 0011 (`public_reply_queue`) and 0012
    (`refusal_streak`), a follow check that waits for a slot until the window
    closes, and a public reply that waits in a side queue.

## Overview

A million-chat workflow is a list of **cards**. A card is one action the
creator configures in the editor: a public reply, a greeting, a follow gate,
a message or a link. "Action N" is the card's position in that list, counted
from 1. In the code and the database this number is the card's **node**.

Inside the engine a card runs as one or more **steps**: a follow gate runs
as `follow_check` and `follow_ask`. The step names are listed in design.md
§8.4 (Steps, outcomes and `advance`).

Terms used below:
*   **Run**: one person's pass through a workflow (`runs` row).
*   **Ledger**: the `run_steps` rows of a run, one per step and attempt.
*   **Snapshot**: the copy of the cards a run started with (`runs.steps`).
*   **Slot**: a send allowed by the account's rate bucket for that kind of
    call (design.md §8.6, Pacing and per-account order).
*   **Replay**: the creator's "Replay" button on a Failed run.
*   **DM keyword**: a word that starts or restarts a run when a person sends
    it in a DM.
*   **Advance rows 1-5**: the five rows of the event table in
    `internal/engine/advance.go` (`Advance`).

Today the cards run in one fixed order: public reply, greeting, follow gate,
link. The engine decides that order in Go (`NextStep`, `nextFor` in
`internal/engine/steps.go` and `stepopts.go`).

This design keeps the list and adds **exits**. Each card after the greeting
may name the later card that comes next. A follow gate may send followers and
non-followers to different cards.

A **message** is a link card whose URL is empty. The editor shows it as its
own kind, "Message", but the engine runs it as a `link` step. No new engine
step, River queue or `runs.step` value is added.

The stored format stays the JSON array of cards that `workflows.draft_steps`,
`workflows.live_steps` and `runs.steps` hold today. A card may carry an
optional `exits` object. Rate buckets, run states, retry rules, tap payloads
and Meta endpoints stay as they are. `runs` and `run_steps` gain a nullable
`node` column (migration 0013).

## The Problem

1.  **The order is fixed.** `validateDraft` (`internal/web/validate.go`,
    `stepOrder`) rejects any other order. `nextFor`
    (`internal/engine/stepopts.go`) encodes the follow gate's two endings in
    Go.
2.  **No branches.** A person who does not follow can only be stopped or let
    through (`if_not_following`). The creator cannot send them something
    else, for example "No problem, here is the short version".
3.  **One card of each kind.** `configFor` (`internal/engine/stepjob.go`) and
    `OptionsFor` find a card by kind, so a workflow cannot hold two links.
4.  **Each new rule changes the engine.** Commits 336725f (four actions),
    506b9e7 (ask count, retries) and b72e324 (stop or continue) each changed
    `steps.go` or `stepopts.go`, plus `outcome.go` and the scenario tests.
5.  **A hard follow gate breaks Meta's Spam standard.** The
    [Spam Community Standard](https://transparency.meta.com/policies/community-standards/spam/)
    prohibits requiring a follow "to gain access to specific, exclusive
    content". The creator needs a way to send non-followers some content
    instead of nothing.

## Goals

*   **G1.** After the greeting, each card may name the card that follows it.
    The engine follows the exits; it does not know a fixed order.
*   **G2.** A follow gate has two exits, `follows` and `not_following`. Each
    leads to a later card or ends the run.
*   **G3.** The editor offers a "Message" card: a text-only DM, stored as a
    link card with no URL.
*   **G4.** A workflow may hold several message and link cards. The ledger
    labels each row with its card ("Action 4 · link").
*   **G5.** Every workflow stored before the upgrade, and every run in
    progress, behaves as it does today without a data migration. Existing
    scenario tests pass unchanged. The engine and web unit tests that change
    are listed in plan item 19 and item 25.
*   **G6.** The editor offers up to 8 cards (Q2). Each card after the
    greeting has "Then" selects for its exits. The page works without
    JavaScript.
*   **G7.** Publish rejects a workflow the engine cannot run, with one line
    per problem: `Action N (kind): problem` for a card, or the problem alone
    for the whole workflow.

## Non-Goals

*   **NG1.** Delay or "wait" cards.
*   **NG2.** Loops. Exits point only at later cards, so a cycle cannot be
    written.
*   **NG3.** Conditions other than "follows".
*   **NG4.** A drag-and-drop canvas. The editor stays a list of cards.
*   **NG5.** Changing anything before the greeting. An optional public reply,
    then exactly one greeting, stay fixed.
*   **NG6.** Buttons on message cards.
*   **NG7.** Fixing conversation ownership (subcode 2534037), profile-read
    consent or the standby rules from the Meta research. They are listed
    under Risks and handled in a separate change.

## Meta platform rules this design must respect

| Rule (source) | Effect on this design |
| :--- | :--- |
| After a private reply, nothing can be sent until the person responds. A tap on a button opens a 24-hour window ([Private replies](https://developers.facebook.com/docs/instagram-platform/private-replies)). | Every DM after the greeting runs only after the greeting tap or a DM. Message and link cards use the window end as their deadline, as `link` does today. |
| Plain DM text is at most 1000 bytes ([Messaging API](https://developers.facebook.com/docs/instagram-platform/instagram-api-with-instagram-login/messaging-api)). | Publish checks link text plus `" "` plus URL against 1000 bytes (UTF-8). This applies to every link card, with or without a URL. |
| Too many messages to one thread can be rate-limited; no number is given ([Rate limiting](https://developers.facebook.com/docs/messenger-platform/overview/rate-limiting)). | One path sends at most 10 DMs after the greeting: up to 5 message or link cards (8 cards minus public reply, greeting and gate) plus up to 5 asks (`MaxFollowAsks`). See Risks. |
| A DM from an app that is not the conversation's owner fails with code 100, subcode 2534037 ([Conversation routing](https://developers.facebook.com/docs/messenger-platform/instagram/features/conversation-routing)). | More cards on a path mean more sends that can fail this way. No change here (NG7). |
| Requiring a follow to unlock content breaks the Spam Community Standard. | The `not_following` exit lets the creator send something to non-followers. |

## Decisions

The author decided:
*   **Q4 (decided 2026-12-06):** a new follow gate's `not_following` exit
    starts as "End" in the editor.

Waiting for the author's confirmation **[Claude]**. Each entry names what
changes if the answer is "no".
*   **Q1:** `not_following` → End ends the run `Expired` with
    `expired_by = 'not_following'`, as `stop` does today, so a later DM
    keyword can restart it. If no: end it `Done`; rule 4 and the section 6
    table change.
*   **Q2:** the cap is 8 cards (today 4). Every CUJ uses 6 or fewer. If a
    higher cap is wanted: change `engine.MaxCards`, and the DM bound in the
    Meta table grows by one per card.
*   **Q3:** publish requires at least one link card **with a URL** reachable
    from the greeting. If no: drop that check (section 7, last workflow row).
*   **Q5:** a path that ends after a message (a link card with no URL) ends
    `Done`, and a DM keyword cannot restart it, because `LinkSent` counts
    every sent link row. If no: `LinkSent` must ignore rows of URL-less
    cards, which needs the card's config at query time (plan item 10).

## Critical User Journeys (CUJs)

### CUJ 1: A stored workflow keeps running

*   **Given**: workflow 1 was saved before the upgrade as
    `[public_reply, greeting, follow_gate {max_asks: 2}, link]` with no
    `if_not_following` key. Run 1 is `Waiting` on its greeting with
    `runs.node` NULL.
*   **When**: million-chat is upgraded and the person taps the greeting
    button.
*   **Then**: the run moves to `follow_check` as before, and `runs.node`
    stays NULL (it is set only on link cards). The editor shows four cards:
    the gate's "If they follow" is "Next action" and "If they still don't
    follow" is "End".

### CUJ 2: A different reply for people who do not follow

*   **Given**: cards:
    1.  public reply;
    2.  greeting;
    3.  follow gate, `max_asks` 2, follows → Action 4, not following →
        Action 5;
    4.  link "Full guide" `https://a.example`, Then = End;
    5.  message "No worries, here is the short version" (link, no URL);
    6.  link "Short one" `https://b.example`.
*   **When**: a non-follower comments, taps the greeting button, and taps
    "Done" on both asks without following.
*   **Then**: after the third check says no, they get card 5, then card 6,
    and never card 4. The ledger shows `link` rows labelled "Action 5 ·
    message" and "Action 6 · link". A follower gets only card 4.

### CUJ 3: Publish blocks a card nobody can reach

*   **Given**: cards 1-3 as in CUJ 2, with the gate's exits follows →
    Action 4 and not following → Action 6. Action 4 is a link with Then =
    End (`"exits": {"next": "end"}`). Action 5 is a message. Action 6 is a
    link.
*   **When**: the creator clicks Publish.
*   **Then**: publish fails with `Action 5 (message): no action leads here`,
    and the live version does not change.

### CUJ 4: DM keyword

*   **Given**: a published workflow with a DM keyword.
*   **When**: a person who never commented sends the keyword.
*   **Then**: the run starts at the card after the greeting, as
    `AfterGreeting` does today, and follows the exits from there.

### CUJ 5: Editing without JavaScript

*   **Given**: a browser with JavaScript off.
*   **When**: the creator opens the editor of a 4-card workflow, fills the
    fifth slot as a message, sets the gate's "If they still don't follow"
    to "Action 5", and saves.
*   **Then**: all 8 slots are shown (filled ones first), the save keeps 5
    cards, and the gate stores `"exits": {"not_following": 5}`.

## Technical Plan (Architecture)

### 1. Stored format

The steps column keeps its type: a `jsonb` array of `{kind, config}`. A
card after the greeting may add `exits`:

```json
[
  {"kind": "public_reply", "config": {"text": "Check your DMs"}},
  {"kind": "greeting", "config": {"text": "Hi", "button_title": "Send it"}},
  {"kind": "follow_gate", "config": {"ask_text": "Follow first", "done_title": "Done", "max_asks": 2},
   "exits": {"not_following": 5}},
  {"kind": "link", "config": {"text": "Full guide", "url": "https://a.example"}, "exits": {"next": "end"}},
  {"kind": "link", "config": {"text": "No worries, here is the short version"}},
  {"kind": "link", "config": {"text": "Short one", "url": "https://b.example"}}
]
```

*   An exit value is a card number (a JSON integer, greater than the card's
    own number and at most the card count) or the string `"end"`.
*   Exit names per kind: `link` has `next`; `follow_gate` has `follows` and
    `not_following`. Public reply and greeting have none; they always go to
    the following card.
*   A missing exit takes its default:
    *   `next` and `follows`: the following card, or end after the last card.
    *   `not_following`: the `follows` target if the config has
        `"if_not_following": "continue"`, else end.
*   **An explicit exit wins.** `if_not_following` only sets the default of a
    missing `not_following` exit.
*   The engine trusts publish validation but stays safe: an exit value that
    is not a valid target is treated as `"end"` and logged at Warn.

With these defaults every array stored today means what it means today. No
conversion and no data migration is needed (G5).

Go: `model.StepSpec` gains `Exits map[string]json.RawMessage`
(`json:"exits,omitempty"`). The exit rules are behaviour, so they live in
the engine, not in `model` (which imports nothing internal):
`internal/engine/cards.go` (plan item 2). The API body (`draft_steps`)
gains the optional `exits` field and nothing else.

### 2. Card kinds

| Kind | Steps | Exits | Exit taken | Deadline while in the card |
| :--- | :--- | :--- | :--- | :--- |
| `public_reply` (only as Action 1) | `public_reply` | none (always the following card) | after sent or failed (best effort), or at once when it moves to the public reply queue | unchanged (`PublicReplySlot`, then the side queue) |
| `greeting` (exactly one, Action 1 or 2) | `greeting`, then `delivery_check` when the result is unknown | none (always the following card) | the button is tapped, a DM arrives while it waits, or the delivery check finds it sent | private reply: comment + 6.5 days; waiting: 7 days (`ButtonLifetime`) |
| `follow_gate` (at most one) | `follow_check`, then `follow_ask` when not following, repeated | `follows`, `not_following` | see the gate rules | check: window end; waiting on an ask: 7 days |
| `link`, URL set ("Link") or empty ("Message") | `link` | `next` | after sent | window end |

**Follow gate rules.** `asks` is the number of asks sent since the latest
greeting (`followAsks`, unchanged). `max` is `max_asks` (1-5). "Same target"
means the two exits resolve to the same card number, or both to end.

0.  Entering the gate starts with a check.
1.  A check says "follows": take `follows`.
2.  A check says "not following" and `asks < max`: send an ask.
3.  An ask is tapped, or answered by DM: if `asks < max`, or the two
    targets differ, check again. Otherwise take the shared target at once,
    without a check.
4.  A check says "not following" and `asks = max`: take `not_following`.
5.  **A check that did not run never chooses a branch.** This happens when
    the window closes before a `profile_read` slot is free (`lastColumn`).
    If the two targets differ, the run ends `Expired ('deadline')`, which a
    DM keyword can restart. If they are the same, take that target, as
    `continue` does today.
6.  An ask waits more than 7 days: the run ends `Expired ('deadline')`. A
    person who walks away without tapping never reaches the `not_following`
    branch.

Taking an exit to end marks the run `Done`, except `not_following` → end,
which ends it `Expired ('not_following')` (Q1). When both exits are end,
rule 3 takes `not_following`, so the run ends `Expired ('not_following')`.

Rules 1-4 and 6 are today's behaviour for linear workflows. Rule 3's "same
target, no check" keeps today's `continue`, so `TestS02_NonFollowerGetsLink`
keeps its four Meta calls: private reply, follow check, ask, link. Rule 5
changes today's behaviour: today a check that did not run counts as "not
following" (`lastColumn`), and on a `stop` gate it hands `"!not_following"`
to `saveRun`. That value breaks `runs_step_check`, so the transaction rolls
back. Plan item 11 adds a regression test.

**Outcomes per card.** Link cards keep today's link outcome table
(`internal/meta/classify.go`, unchanged): sent → `next`; outside the window
or blocked → Fail; unknown result → Uncertain (retried when `retries` > 0);
rate limit → Throttle; PauseAccount and NotSent as today. Two outcome kinds
exist in `Apply` that no action produces today:
*   `Skip` takes `next` on a link card. On a gate step it follows rule 5. On
    `follow_check` this changes today's behaviour (today Skip goes to
    `follow_ask`); the change is deliberate.
*   `Done` keeps `markDone` (no exit).

### 3. Where the run is

*   `runs.node smallint NULL` is the card number of the run's current
    **link** card. It is NULL on every other step. Public reply, greeting
    and gate appear at most once, so their card is found by kind.
*   `currentCard(r)` is `*r.Node` when `r.Step` is `link` and `r.Node` is
    set; otherwise it is `cardOf(r.Steps, r.Step)`, the first card whose
    steps include `r.Step`. A run started before the upgrade has one link,
    so `cardOf` is unique for it.
*   `run_steps.node smallint NULL` is the card number of the row, written by
    `record` and `recordSent` from `currentCard(r)`. Their
    `ON CONFLICT DO UPDATE` also sets `node`. Old rows stay NULL and are
    labelled by kind.
*   The unique key of `run_steps` stays `(run_id, step, attempt)`.

**Entering a link card** happens in one place, `enterCard` (plan item 7).
It does two things:
1.  It sets `r.Node` to the card number.
2.  If `run_steps` already has a `link` row at the run's attempt, it raises
    `attempt` by 1, as a retry does (`newAttempt`, which also clears
    `expired_by` and `call_started_at`). No other reader of `attempt`
    changes.

Two links on one path therefore never share an attempt. `stepRetries`
starts from zero for the new card, because the raised attempt has no
`retry` row. Stored workflows hold one link, so this never fires for them.

Every other path into `Enqueue` keeps the run on the same step and card
(re-sending the greeting, the deadline rule's greeting re-enqueue, a paused
re-enqueue in `Begin`, `Replay`), so `node` stays as it is. `SetSteps`
(restart with the live cards) sets `node` to NULL.

Tap payloads stay `r:<run>:<step>`. The steps that wait for a tap (greeting,
follow ask) belong to cards that appear at most once, so the step alone
names the card.

### 4. The engine walk

One function, `walkNext`, replaces `NextStep`, `nextAfter` and `nextFor`. It
returns a `Target`: a card and its first step, or an end (`"done"` or
`"not_following"`).

*   **From the greeting card** (`greeting`, `delivery_check`, or the public
    reply before it): the following card. Waiting and the delivery check
    stay in `Apply` and are not part of the walk. So after a greeting tap
    (advance row 1), a DM (row 3) or a Send API greeting, the caller gets
    the card after the greeting, as `NextStep(greeting)` returns today.
*   **Inside the gate:** rules 0-5 above.
*   **From a link card:** its `next` exit.

`lastColumn` returns a `Target` too. `Enqueue`'s loop handles it like this:
*   when the target is an end, it calls `markDone` or
    `expire(…, "not_following")` / `expire(…, "deadline")` and returns;
*   otherwise it calls `enterCard` when the target is a link card, sets the
    step, and continues the loop.

`AfterGreeting(specs)` and `FirstStep(specs)` return a `Target`. With no
greeting, `AfterGreeting` returns card 1, as today; test fixtures rely on
that. `OptionsFor(specs, card)` and `configFor(specs, card, step)` read the
card by number. `LinkSent` stays kind-based: any sent link blocks a DM
restart, as today (Q5).

### 5. Replay

A Failed run never moves off the step that failed (`Apply`'s Fail and
Uncertain branches leave `runs.step`). So Replay runs at the run's own
place: `runs.step` and `runs.node`, with `delivery_check` replaying its
greeting. It refuses when that step's latest row, at the highest attempt,
is `sent`. Because of attempt-on-entry, the highest-attempt `link` row
always belongs to the current card.

This deletes the card-order scan in `replayStep` and the `expand` helper.
`latestRows` is unchanged. Today's scan could send the wrong branch's link
after a restart: it found an older pass's failed row first.

### 6. Restarts

Restarts (advance row 4, and a new comment in `internal/router/route.go`)
keep today's rule: only a `Failed` or `Expired` run with no link sent
restarts, with the workflow's current live cards.
*   A DM restart starts at the card after the greeting.
*   A comment restart starts at card 1.

| Path ends with | Run ends | DM keyword restarts? |
| :--- | :--- | :--- |
| a link or message sent, then End | Done | no (run is Done) |
| `not_following` → End | Expired (not_following) | yes |
| a check that did not run, targets differ (rule 5) | Expired (deadline) | yes |
| an ask left untapped for 7 days | Expired (deadline) | yes |
| a failed send | Failed | yes, if no link was sent |

### 7. Publish check

`validateDraft` returns `[]StepProblem`. `StepProblem` becomes
`{Action int; Step string; Message string}`:
*   `Action` is the 1-based card number, or 0 for the whole workflow.
*   `Step` is the editor kind of the card (`public_reply`, `greeting`,
    `follow_gate`, `message`, `link`), or `""` / `"keywords"` for workflow
    problems, as today.
*   `Message` holds only the problem text.

Renderers print `Action %d (%s): %s` with the kind's label
(`stepLabel`, which gains `message`) when `Action` > 0, and the message
alone otherwise. The `/api` 422 body gains the `action` field.

| Check | Message |
| :--- | :--- |
| 2 to 8 cards | `a workflow has 2 to 8 actions` |
| exactly one greeting | `add a greeting` / `only one greeting is allowed` |
| the greeting is Action 1 or 2 | `the greeting must be action 1 or 2` |
| a public reply only as Action 1 | `the public reply must be action 1` |
| at most one follow gate | `only one follow gate is allowed` |
| kinds after the greeting are follow_gate, message, link | `this action can't come after the greeting` |
| a kind is known | `unknown step type` (kept) |
| each exit name valid for its kind | `unknown exit "x"` |
| each exit target later than the card and at most the card count, or "end" | `"then" must point to a later action` |
| every card after the greeting is reached from the greeting | `no action leads here` |
| at least one link with a URL is reachable from the greeting (Q3) | `add a link` (workflow) |
| text plus URL fit in one DM | `text and link are at most 1000 bytes` |
| config valid for its kind (`Action.Validate`; a message is a link whose URL may be empty) | `<validator text>` |
| retries 0-5, times to ask 1-5 | kept as today |
| `if_not_following` is `stop` or `continue` | `if they don't follow must be "stop" or "continue"` (kept) |

`link.Validate` accepts an empty URL; a non-empty URL must still start with
`https://`.

### 8. Editor

The editor stays a server-rendered form (`editor.html`, `app.js`). The
labels below are used everywhere:
*   "Then" on a link or message card (`next`);
*   "If they follow" and "If they still don't follow" on the gate.

Each select offers "Next action" (value `""`), "Action K" for each later
slot, and "End" (`end`).

*   **Slots.** The page always renders 8 slots, filled ones first. Fields per
    slot `N`: `stepN_kind` (adds "Message"), the kind's config fields, and
    the exit selects `stepN_next`, `stepN_follows`, `stepN_not_following`.
    With JavaScript, empty slots after the first empty one are hidden, and
    "Add action" reveals the next one. Without JavaScript all 8 show
    (CUJ 5).
*   **Message.** "Message" saves as `kind: "link"` with no `url`. A link
    card with an empty URL loads as "Message".
*   **Saving.** Empty slots (no kind chosen) are dropped and the rest are
    renumbered. Exits are remapped to the new numbers. An exit that pointed
    at a dropped slot is treated like "Next action" and omitted. "Next
    action" is never stored: the exit is omitted.
*   **The gate.** The editor keeps writing `if_not_following` as today:
    `continue` when "If they still don't follow" is "Next action", nothing
    when it is "End". It writes a `not_following` exit only when the select
    names a card number. A loaded gate shows its explicit exit if present,
    else "Next action" for `continue` and "End" otherwise. A new gate starts
    at "End" (Q4). So a stored `continue` gate saves back unchanged.
*   **Preview.** The phone preview stays a linear list of cards. Under each
    card the server prints a caption ("then → Action 5", "then → End"; "If
    they follow → …", "If they still don't follow → …"). JavaScript only
    echoes the selected values into those captions; it does not walk the
    exits.
*   **Review page.** It lists each card with its exits and the publish
    problems for that card under it (`buildReview` groups by `Action`;
    0 is "Whole workflow").
*   **Ledger page.** A row is labelled `Action N · kind`, from
    `run_steps.node` and the run's current snapshot (`runs.steps`, which the
    ledger query adds). A link row whose card has no URL says "message".
    Rows with NULL `node` show the kind only. After a restart the snapshot
    is the new one, so old rows are labelled with the new card numbers.

## Alternatives Considered

### Alternative A: Keep the list and add more per-card flags

*   **Pros**: no format change.
*   **Cons**: each new branch is another flag, another `nextFor` case and
    more scenario tests. A flag cannot send different content to a
    different person (G2).
*   **Reason for Rejection**: three flag features in a row (commits 336725f,
    506b9e7, b72e324) each touched the engine and the scenarios.

### Alternative B: A versioned graph document with node ids

*   **Pros**: any graph shape; nodes keep ids across edits.
*   **Cons**: two read formats and a converter; a new unique key on
    `run_steps` that breaks the old binary's `ON CONFLICT` clauses; node ids
    in tap payloads.
*   **Reason for Rejection**: the array with forward exits covers the stated
    need (one branch on follow) without changing the unique key or the
    payloads.

### Alternative C: A new `message` engine step (revision 2)

*   **Pros**: a message is visibly its own step in the ledger and metrics.
*   **Cons**: a new `runs.step` CHECK value (and a migration that rewrites
    the constraint), a River queue and worker, edits to the sweeper, metrics
    and queue page, and an old binary that cannot run a `message` job after
    a rollback.
*   **Reason for Rejection**: a link already sends its text in one DM;
    an empty URL gives the same message with none of that cost.

### Alternative D: Separate `workflow_nodes` and `workflow_edges` tables

*   **Pros**: SQL can query cards and exits.
*   **Cons**: each run needs its own copy of the version it started with, so
    the tables need versioned rows; publishing copies rows instead of one
    value.
*   **Reason for Rejection** **[Claude]**: the per-run jsonb copy already
    gives each run its own version.

### Alternative E: A general workflow engine (Temporal or similar)

*   **Pros**: delays, loops and conditions exist already.
*   **Cons**: a second runtime next to River; rate buckets, deadlines and
    the 24-hour window would be rebuilt in it.
*   **Reason for Rejection** **[Claude]**: the exits replace only the "what
    is next" decision; the Meta limits stay in the engine that models them.

## Risks & Mitigations

| Risk | Impact | Mitigation |
| :--- | :--- | :--- |
| Rollback to the old binary | The old binary ignores `exits` and `node`. It finds cards by kind, so a workflow with exits or two links runs wrongly: card 6 could send card 4's URL. Linear workflows keep working; a message card sends its text plus a trailing space. | The rollback procedure in the plan: pause workflows with exits or more than one link first. Schema 13 is compatible with the old binary (two nullable columns). |
| Migration lock time | `ADD COLUMN … NULL` with no default is a catalog change, but it needs a short ACCESS EXCLUSIVE lock on `runs` and `run_steps`. | `SET lock_timeout = '1s'` then `RESET`, as in migrations 0003-0012 (design.md §9.8, Upgrades). |
| More DMs per run | Each extra card is one more `send_api` slot and one more chance of 2534037 while million-chat is not the conversation owner. | Shared bucket as today; 8-card cap; ownership fix tracked separately (NG7). |
| Many DMs to one thread are throttled | A path of up to 10 DMs sent back to back can trigger Meta's per-thread limit. A throttle pauses the account's whole `send_api` bucket, so every run waits. | The 8-card cap bounds the path. The pause is the existing throttle handling; it resumes on its own. Pacing per thread was rejected as more complex than the risk. |
| 24-hour window closes mid-path | A later card is not sent. | Cards are sent right after the tap; the card's deadline is the window end, then `Expired ('deadline')`, as for `link` today. |
| Restart rules differ by path shape | A non-follower who got the short link cannot get the full guide later. | Kept deliberately (section 6, Q5). |
| Follow check reads the profile without documented consent | A real follower can be routed to `not_following`. | Out of scope (NG7). The `not_following` exit lets the creator avoid a hard gate. |
| A check that cannot run in time | Today it counts as "not following". | Rule 5: it never chooses a branch. |
| Asks answered by DM were not counted | Today a DM answering an ask does not raise `attempt`, so `followAsks` never rises and the gate asks until the window closes. | Fixed here: advance row 3 calls `newAttempt` when the run waits on `follow_ask` (plan item 10). |

## Non-Functional Requirements

*   **Rollout**: migration 0013 adds two nullable columns. `mc` runs its
    migrations at start, before it serves traffic.
*   **Performance**: the walk is a lookup in an array of at most 8 cards.
    Publish validation is linear in cards plus exits.
*   **Snapshot size**: at most 8 cards, each bounded by its kind's caps
    (1000 bytes for link text plus URL). This is smaller than today's worst
    case per card, which has no cap on link text.

## Future Improvements

*   A message card with a button that waits for a tap. It needs card
    numbers in tap payloads.
*   Delay cards within the 24-hour window.
*   Keyword branches ("if the DM says X").
*   A canvas editor on the same format.
*   Re-entering the gate when a non-follower follows later, so they can get
    the full guide (product decision).
*   Taking `not_following` for a person who walks away before the window
    closes, instead of `Expired ('deadline')` (product decision).

## Detailed Implementation Plan

Every phase ends with `gofmt -l .` printing nothing and
`go build ./... && go vet ./... && go test ./...` passing (Postgres from
`docker compose -f compose.dev.yaml up -d`, or `TEST_DATABASE_URL`).

"Section N" below means a section of this document; "design.md §N" means
the main design.

### Phase 1: format and card helpers

#### 1. `internal/model/model.go` (Modify)

*   `StepSpec.Exits map[string]json.RawMessage` (`json:"exits,omitempty"`).
*   `Run.Node *int`; `RunStep.Node *int`.

#### 2. `internal/engine/cards.go` (Create)

*   `const MaxCards = 8`.
*   `func ExitNames(kind string) []string`.
*   `func ExitTarget(specs []model.StepSpec, card int, exit string) (target int, ok bool)`:
    the 1-based target card, or `ok = false` for end; applies the defaults
    and the "explicit exit wins" rule of section 1; an invalid value is
    end, logged at Warn.
*   `func cardSteps(kind string) []model.Step`: `greeting` → greeting,
    delivery_check; `follow_gate` → follow_check, follow_ask; else the kind.
*   `func cardOf(specs []model.StepSpec, step model.Step) int`: the first
    card whose steps include `step`; 0 when none.
*   `func currentCard(r *model.Run) int` (section 3).

#### 3. `internal/engine/cards_test.go` (Create)

*   `ExitTarget`: last card's `next` → end; a gate with no key →
    `not_following` end; with `continue` → the `follows` target; an explicit
    number; `"end"`; an explicit exit beats `continue`; a backward number →
    end.
*   `cardOf` for each layout in `scenario.DefaultSteps` and
    `scenario.ContinueSteps`, written out inline (the engine tests do not
    import `scenario`).

### Phase 2: schema

#### 4. `internal/store/migrations/0013_card_nodes.sql` (Create)

```sql
-- +goose Up
SET lock_timeout = '1s';
ALTER TABLE runs ADD COLUMN node smallint;
ALTER TABLE run_steps ADD COLUMN node smallint;
RESET lock_timeout;

-- +goose Down
SET lock_timeout = '1s';
ALTER TABLE run_steps DROP COLUMN node;
ALTER TABLE runs DROP COLUMN node;
RESET lock_timeout;
```

#### 5. `internal/store/card_nodes_test.go` (Create)

*   After `Migrate`, `information_schema.columns` lists `runs.node` and
    `run_steps.node` as nullable `smallint`. (The store package has no
    down-migration call; the Down section is checked by hand in the
    rollback verification.)

### Phase 3: engine and router

Phase 3 changes every caller of the engine functions whose signatures
change, so it builds on its own. `IfNotFollowingStop`/`Continue` and
`StepOptions.IfNotFollowing` stay; they now set the default of a missing
`not_following` exit.

#### 6. `internal/engine/steps.go` (Modify)

*   Remove `NextStep`, `nextAfter`, `expandsTo` and `firstStep`.
*   `func FirstStep(specs []model.StepSpec) (Target, bool)`: card 1.

#### 7. `internal/engine/walk.go` (Create)

*   `type Target struct { Card int; Step model.Step; End string }`; `End` is
    `""`, `"done"`, `"not_following"` or `"deadline"`.
*   `func walkNext(ctx context.Context, tx pgx.Tx, r *model.Run, cur model.Step, followed *bool) (Target, error)`:
    section 4 and the gate rules of section 2.
*   `func enterCard(ctx context.Context, tx pgx.Tx, r *model.Run, t Target) error`:
    for a link card, sets `r.Node` and applies attempt-on-entry (section 3);
    otherwise sets `r.Node = nil`.
*   `func enterTarget(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, t Target) error`:
    an end → `markDone` or `expire`; else `enterCard` then
    `Enqueue(…, t.Step)`. Replaces `enterOrStop`.

#### 8. `internal/engine/stepopts.go` (Modify)

*   `func OptionsFor(specs []model.StepSpec, card int) StepOptions`.
*   Remove `nextFor`, `enterOrStop` and `stopNotFollowing`.
*   `followAsks` unchanged.

#### 9. `internal/engine/outcome.go` (Modify)

*   `Apply`: `OptionsFor(r.Steps, currentCard(r))`.
*   `enterNext`: `walkNext` then `enterTarget`.
*   The `Skip` branch: `walkNext` with the Skip rules of section 2.
*   `record` writes `node = currentCard(r)`, also in its
    `ON CONFLICT DO UPDATE`.
*   `ApplyDeadlineRule`: the `public_reply`/`follow_check` case uses
    `lastColumn`'s `Target` through `enterTarget`.

#### 10. `internal/engine/advance.go` (Modify)

*   `enqueueNext`: `walkNext` then `enterTarget`.
*   Row 3: when `r.Step` is `follow_ask`, call `newAttempt(ctx, tx, r, nil)`
    before `enqueueNext`, as row 1 does.
*   `recordSent` writes `node`, also in its `ON CONFLICT DO UPDATE`.
*   `func AfterGreeting(specs []model.StepSpec) (Target, bool)`.
*   `EnterAfterGreeting` uses `enterTarget`.
*   `SetSteps` sets `r.Node = nil` and writes it.

#### 11. `internal/engine/enqueue.go` (Modify)

*   `func lastColumn(ctx context.Context, tx pgx.Tx, r *model.Run, step model.Step, now time.Time) (Target, error)`:
    `follow_check` applies rule 5; `public_reply` defers to the side queue
    and returns the following card.
*   `Enqueue`'s loop handles the `Target` as section 4 says.
*   `saveRun` writes `node`.

#### 12. `internal/engine/stepjob.go` (Modify)

*   `func configFor(specs []model.StepSpec, card int, step model.Step) json.RawMessage`;
    `Begin` calls it with `currentCard(r)`.
*   `runColumns` and `LockRun` read `node`.

#### 13. `internal/engine/replay.go` (Modify)

*   `replayStep`: delete the Failed-run scan (section 5); delete `expand`.
*   `CanReplay` also selects `r.node`.

#### 14. `internal/actions/link.go` (Modify)

*   `Validate`: the URL may be empty; a non-empty URL must start with
    `https://`; `text + " " + url` (or the text alone) is at most 1000
    bytes: `text and link are at most 1000 bytes`.
*   `Run`: sends `c.Text` alone when `c.URL` is empty.

#### 15. `internal/router/route.go`, `internal/router/message.go` (Modify)

*   `newRun` and `repeat` (route.go) take the `Target` from
    `engine.FirstStep` and enter it with a new exported
    `engine.EnterTarget`.
*   The greeting re-enqueue in `repeat` keeps `engine.Enqueue`.
*   message.go: `engine.AfterGreeting` returns a `Target`; the start keeps
    `engine.EnterAfterGreeting`.

#### 16. Engine and router tests (Modify / Create)

*   `steps_test.go`: delete `TestNextStep` (its cases move to
    `walk_test.go`).
*   `advance_test.go`: rewrite `TestAfterGreeting` for `(Target, bool)`;
    add an old tap `r:<run>:follow_ask` on a run with NULL `node`; add
    "two asks answered by DM reach `not_following`".
*   `stepopts_test.go`: `TestOptionsFor_Clamps` uses card numbers.
*   `walk_test.go` (Create), fixture = CUJ 2's cards:
    *   legacy linear `[public_reply, greeting, follow_gate, link]`: the same
        targets as `TestNextStep` today;
    *   check says follows → `{Card: 4, Step: link}`;
    *   not following with `asks = 2` → `{Card: 5, Step: link}`; from card 5
        → `{Card: 6, Step: link}`; from card 6 → `{End: "done"}`;
    *   from card 4 (`next: end`) → `{End: "done"}`;
    *   both exits the same card: the last ask's tap skips the check;
    *   `not_following` end → `{End: "not_following"}`;
    *   rule 5: targets differ → `{End: "deadline"}`; same → that card.
*   `enqueue_test.go`: a stop gate whose check has no slot before the
    window closes ends `Expired ('deadline')` and the transaction commits
    (regression for `"!not_following"`).
*   `stepjob_test.go`: two links on one path write rows at attempts a and
    a+1 with `node` 5 and 6; retries of the second start at 0.
*   `replay_test.go`: pass 1, a follower's card 4 fails; a DM restarts;
    pass 2, a non-follower's card 6 fails → replay sends card 6.
*   `actions_test.go`: a link with no URL sends the text alone; 1000-byte
    limit at 1000 and 1001 bytes with multi-byte text.
*   `router` tests: a new run on CUJ 2's cards; a comment restart sets
    `node` NULL.

### Phase 4: web

#### 17. `internal/web/validate.go` (Modify)

*   The checks of section 7. `maxSteps` → `engine.MaxCards`. Remove
    `stepOrder` and `stepOrderHelp`. `stepLabel` adds `"message": "message"`.
*   The editor kind of a card: `message` for a link with an empty URL.

#### 18. `internal/web/service.go` (Modify)

*   `StepProblem{Action int \`json:"action"\`; Step string \`json:"step"\`; Message string \`json:"message"\`}`.
*   `LedgerStep.Node *int` (`json:"node"`); the ledger query selects
    `run_steps.node` and `runs.steps`.

#### 19. `internal/web/pages.go`, `pages_ledger.go` (Modify)

*   `editorSlots = engine.MaxCards`. `stepKinds` adds message.
*   `slotView` gains `Next`, `Follows`, `NotFollowing string` and
    `Later []int`; `stepConfig.IfNot` stays.
*   `slotsFrom`/`parseEditor`: the Message mapping and the save rules of
    section 8 (drop empty slots, renumber, remap, omit "Next action").
*   `configFor` (web): write `if_not_following` as today; write
    `exits.not_following` only for a card number.
*   `buildReview` groups by `Action`, with 0 as "Whole workflow", and clamps
    a draft longer than `MaxCards`.
*   The ledger label `Action N · kind`; `stepWords` adds message.

#### 20. `internal/web/templates/editor.html`, `review.html`, `ledger.html`, `static/app.js` (Modify)

*   editor.html: the exit selects per slot (`data-for` lists include
    `message`); the "If they still don't follow" select replaces the
    `if_not_following` select; remove the fixed-order hint; the server
    captions under each preview card.
*   app.js: "Add action" reveals the next hidden slot; each slot shows only
    its kind's fields and selects; the preview echoes select values into the
    captions; `message` previews as text without a button.
*   review.html and ledger.html: card labels and exits.

#### 21. Web tests (Modify / Create)

*   `validate_four_test.go` → `validate_cards_test.go`: one case per row of
    the section 7 table; the positional `StepProblem` literals become keyed.
*   `api_workflows_test.go` `TestPublish_Invalid`: "five steps" and "follow
    gate after link" become valid; "out of order" rows change to the new
    messages; add a 9-card body → 422 with `action` 0; exits round-trip
    through `PUT /api/workflows/{id}`.
*   `pages_test.go`: load a `continue` gate and save it unchanged → same
    stored JSON; an exit to a dropped slot is omitted; renumbering; a
    Message slot saves as a link with no URL.

### Phase 5: scenarios and docs

#### 22. `internal/scenario/world.go`, `coverage_test.go` (Modify)

*   `RunOf` and `Ledger` return `node`.
*   The coverage bound 41 → 42, in all three places.

#### 23. `internal/scenario/s42_branch_on_follow_test.go` (Create)

*   CUJ 2's cards. A non-follower: Meta calls in order PrivateReply,
    FollowCheck, SendDM (ask), FollowCheck, SendDM (ask), FollowCheck,
    SendDM (card 5), SendDM (card 6); `run_steps.node` for the two link rows
    is 5 and 6; the run ends Done.
*   A follower: PrivateReply, FollowCheck, SendDM (card 4); link `node` 4.

#### 24. `docs/design.md`, `docs/docker.md` (Modify)

*   design.md §2.1 goal 4, §4.1 items 3, 5 and 6, §7, §8.2, §8.3, §8.4
    (the walk replaces the fixed order), §8.9 (S42), §9.6 (editor) and §13
    (log): each gets one sentence and a link to this design.
*   docker.md: the rollback procedure below.

### Rollback procedure

1.  Pause every workflow whose `live_steps` holds an `exits` key or more than
    one link card:
    `SELECT id FROM workflows WHERE live_steps::text LIKE '%"exits"%' OR (SELECT count(*) FROM jsonb_array_elements(live_steps) e WHERE e->>'kind' = 'link') > 1;`
2.  Deploy the previous image. It runs on schema 13 unchanged: it never
    reads `node`.
3.  Runs on paused workflows wait as Held. Fail or reset them from the
    ledger as needed.
4.  The `pg_dump` taken when the container starts (`docs/docker.md`) is the
    last resort.

### Verification Plan

*   **Build**: `gofmt -l .` prints nothing; `go build ./...` and
    `go vet ./...` pass.
*   **Tests**: `docker compose -f compose.dev.yaml up -d`, then
    `go test ./...`, including `./internal/scenario/...`.
*   **CUJ 1 on a local copy of the live database**:
    1.  Before the upgrade, find a run `Waiting` on its greeting:
        `SELECT id FROM runs WHERE state = 'Waiting' AND step = 'greeting' LIMIT 1;`
    2.  Upgrade, then send a signed postback to `/webhook` with `curl`. The
        body is a postback with payload `r:<run id>:greeting`, signed with
        `ingest.Sign(appSecret, body)` in the `X-Hub-Signature-256` header.
    3.  Check `SELECT step, node FROM runs WHERE id = <run id>;` returns
        `follow_check` and NULL.
*   **CUJ 2 on a test account**: publish CUJ 2's cards on a new reel. One
    test account that follows and one that does not each comment and tap.
    Check the follower gets card 4 only and the non-follower cards 5 and 6,
    and the ledger labels.
*   **Rollback**: on a copy of the database at schema 13, run the previous
    image and check that a linear workflow's run completes.

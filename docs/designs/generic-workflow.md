# Generic workflows: cards with exits

*   **Author:** Chirag Vaswani. Decisions marked **[Claude]** were made by the
    drafting agent and are waiting for the author's confirmation.
*   **Status:** Draft, revision 4 (after review round 3 of 3)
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
as `follow_check` and `follow_ask`. The step names are listed in
[design.md](../design.md) §8.4 (Steps, outcomes and `advance`).

Terms used below:
*   **Run**: one person's pass through a workflow (`runs` row).
*   **Ledger**: the `run_steps` rows of a run, one per step and attempt.
*   **Attempt**: `runs.attempt`, a counter that a retry, a tap or a restart
    raises (`newAttempt`). Ledger rows are keyed by step and attempt.
*   **Snapshot**: the copy of the cards a run uses (`runs.steps`). It is
    taken when the run starts and replaced by the live cards on a restart.
*   **Slot**: a send allowed by the account's rate bucket for that kind of
    call (design.md §8.6, Pacing and per-account order).
*   **Held**: a run whose workflow is paused; it is not dispatched.
*   **Side queue**: `public_reply_queue`, where a public reply that missed
    its slot waits while the run moves on (migration 0011).
*   **Replay**: the creator's "Replay" button on a Failed run.
*   **DM keyword**: a word that starts or restarts a run when a person sends
    it in a DM.
*   **Advance rows 1-5**: the five rows of the event table in
    `internal/engine/advance.go` (`Advance`). Row 1 is a tap on the current
    step; row 3 is a DM while the run waits for a tap; row 4 is a DM
    restart.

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
4.  **Each new ordering rule changes the engine.** Commits 336725f (four
    actions), 506b9e7 (ask count, retries) and b72e324 (stop or continue)
    each changed `steps.go` or `stepopts.go`, plus `outcome.go` and the
    scenario tests.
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
    labels each link row with its card ("Action 4 · link").
*   **G5.** Every workflow stored before the upgrade, and every run in
    progress, gives the same results as today without a data migration,
    except for the three bug fixes listed under Risks (rows "A check that
    cannot run in time", "Asks answered by DM" and "Asks after a DM
    greeting"). Existing scenario tests pass unchanged; `coverage_test.go`
    changes its bound (plan item 22). The engine and web unit tests that
    change are listed in plan items 16 and 21.
*   **G6.** The editor offers up to 8 cards (Q2). Each card after the
    greeting has selects for its exits. The page works without JavaScript.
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
    consent or the standby rules from the Meta research of 5 Dec 2026. They
    are listed under Risks and handled in a separate change.

## Meta Platform Rules This Design Must Respect

| Rule (source) | Effect on this design |
| :--- | :--- |
| After a private reply, nothing can be sent until the person responds. A tap on a button opens a 24-hour window ([Private replies](https://developers.facebook.com/docs/instagram-platform/private-replies)). | Every DM after the greeting runs only after the greeting tap or a DM. Message and link cards use the window end as their deadline, as `link` does today. |
| Plain DM text is at most 1000 bytes ([Messaging API](https://developers.facebook.com/docs/instagram-platform/instagram-api-with-instagram-login/messaging-api)). | Publish checks `text + " " + url` against 1000 bytes (UTF-8) for every link card, with or without a URL. Other text limits stay in runes (`checkText`); the unit mix is deliberate, because only the DM body is sent as plain text. |
| Too many messages to one thread can be rate-limited; no number is given ([Rate limiting](https://developers.facebook.com/docs/messenger-platform/overview/rate-limiting)). | One path sends at most 11 DMs after the greeting: up to 6 message or link cards (8 cards minus the greeting and the gate) plus up to 5 asks (`MaxFollowAsks`). See Risks. |
| A DM from an app that is not the conversation's owner fails with code 100, subcode 2534037 ([Conversation routing](https://developers.facebook.com/docs/messenger-platform/instagram/features/conversation-routing)). | More cards on a path mean more sends that can fail this way. No change here (NG7). |
| Requiring a follow to unlock content breaks the [Spam Community Standard](https://transparency.meta.com/policies/community-standards/spam/). | The `not_following` exit lets the creator send something to non-followers. |

## Decisions

The author decided:
*   **Q4 (decided 2026-12-06):** a new follow gate's "If they still don't
    follow" starts as "End" in the editor.

Waiting for the author's confirmation **[Claude]**. Each entry names what
changes if the answer is "no".
*   **Q1:** `not_following` → End ends the run `Expired` with
    `expired_by = 'not_following'`, as `stop` does today, so a later DM
    keyword can restart it. If no: end it `Done`; the end-state paragraph
    in section 2 and the section 6 table change.
*   **Q2:** the cap is 8 cards (today 4). Every CUJ uses 6 or fewer. If a
    higher cap is wanted: change `engine.MaxCards`; the DM bound in the Meta
    table grows by one per card.
*   **Q3:** publish requires at least one link card **with a URL** reachable
    from the greeting. If no: drop the `add a link` row in section 7.
*   **Q5:** `LinkSent` (`internal/engine/advance.go`) counts every `sent` or
    `uncertain` link row, so a sent message blocks a DM or comment restart
    of a Failed or Expired run, exactly as a sent link does. If no:
    `LinkSent` must ignore rows of URL-less cards, which needs the card's
    config at query time (plan item 10).
*   **Q6:** rule 5 (a check that did not run) and the two ask-count fixes
    under Risks change today's behaviour on purpose.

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
    1.  public reply "Check your DMs";
    2.  greeting "Hi", button "Send it";
    3.  follow gate, `max_asks` 2, follows → Next action (4), not following
        → Action 5;
    4.  link "Full guide" `https://a.example`, Then = End;
    5.  message "No worries, here is the short version" (link, no URL);
    6.  link "Short one" `https://b.example`.
*   **When**: a non-follower comments, taps the greeting button, and taps
    "Done" on both asks without following.
*   **Then**: after the third check says no, they get card 5, then card 6,
    and never card 4. The ledger shows rows "Action 5 · link" and "Action 6
    · link". A follower gets only card 4.

### CUJ 3: Publish blocks a card nobody can reach

*   **Given**: cards 1-3 as in CUJ 2, with the gate's exits follows →
    Action 4 and not following → Action 6. Action 4 is a link with Then =
    End (`"exits": {"next": "end"}`). Action 5 is a message. Action 6 is a
    link.
*   **When**: the creator clicks Publish.
*   **Then**: publish fails with `Action 5 (message): no action leads here`,
    and the live version does not change.

### CUJ 4: DM keyword

*   **Given**: CUJ 2's workflow, published with the DM keyword "guide".
*   **When**: a person who never commented sends "guide".
*   **Then**: the run starts at card 3 (the gate), as `AfterGreeting` does
    today, and follows the exits from there.

### CUJ 5: Editing without JavaScript

*   **Given**: CUJ 1's workflow and a browser with JavaScript off.
*   **When**: the creator fills row 5 as a message, sets the gate's "If they
    still don't follow" to "Action 5", and saves.
*   **Then**: all 8 rows are shown (filled ones first); the save keeps 5
    cards; the gate stores `"exits": {"not_following": 5}` and no
    `if_not_following`.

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
*   **A missing exit** takes its default:
    *   `next` and `follows`: the following card, or end after the last
        card.
    *   `not_following`: the following card (or end after the last card) if
        the config has `"if_not_following": "continue"`; otherwise end.
*   **An explicit exit wins.** `if_not_following` only sets the default of a
    missing `not_following` exit.
*   The engine trusts publish validation but stays safe: an exit value that
    is not a valid target is treated as `"end"` and logged at Warn. Publish
    validation checks exits itself and never calls the logging path.

Legacy gates never carry an explicit exit, so with these defaults every
array stored today means what it means today. No conversion and no data
migration is needed (G5).

Go: `model.StepSpec` gains `Exits map[string]json.RawMessage`
(`json:"exits,omitempty"`). The exit rules are behaviour, so they live in
the engine, not in `model` (which imports nothing internal):
`internal/engine/cards.go` (plan item 2). The API body (`draft_steps`)
gains the optional `exits` field and nothing else.

### 2. Card kinds

| Kind | Steps | Exits | Exit taken | Deadline while in the card |
| :--- | :--- | :--- | :--- | :--- |
| `public_reply` (only as Action 1) | `public_reply` | none (always the following card) | after sent or failed (best effort), or at once when it moves to the side queue | unchanged (`PublicReplySlot`, then the side queue) |
| `greeting` (exactly one, Action 1 or 2) | `greeting`, then `delivery_check` when the result is unknown | none (always the following card) | the button is tapped, a DM arrives while it waits, or the delivery check finds it sent | private reply: comment + 6.5 days; waiting: 7 days (`ButtonLifetime`) |
| `follow_gate` (at most one) | `follow_check`, then `follow_ask` when not following, repeated | `follows`, `not_following` | see the gate rules | check: window end; waiting on an ask: 7 days |
| `link`, URL set ("Link") or empty ("Message") | `link` | `next` | after sent | window end |

**Follow gate rules.** `asks` is the number of asks sent since the latest
greeting (`followAsks`). `max` is `max_asks` (1-5). "Same target" means the
two exits resolve to the same card number, or both to end.

0.  Entering the gate starts with a check.
1.  A check says "follows": take `follows`.
2.  A check says "not following", or did not run, and `asks < max`: send an
    ask (today's behaviour).
3.  An ask is tapped, or answered by DM: if `asks < max`, or the two
    targets differ, check again. Otherwise take the shared target at once,
    without a check.
4.  A check says "not following" and `asks = max`: take `not_following`.
5.  **[Claude] A check that did not run never chooses a branch.** This
    happens when the window closes before a `profile_read` slot is free
    (`lastColumn`). With `asks = max`: if the two targets differ, the run
    ends `Expired ('deadline')`, which a DM keyword can restart; if they are
    the same, take that target, as a `continue` gate does today.
6.  An ask waits more than 7 days: the run ends `Expired ('deadline')`. A
    person who walks away without tapping never reaches the `not_following`
    branch.

**Ends.** Taking an exit to end marks the run `Done`, except
`not_following` → end, which ends it `Expired ('not_following')` (Q1). When
both exits are end, rules 3 and 5 take `not_following`, so the run ends
`Expired ('not_following')`.

Rules 0-4 and 6 are today's behaviour for linear workflows, and rule 5 with
`asks < max` falls under rule 2, as today. So `TestS02_NonFollowerGetsLink`
keeps its four Meta calls: private reply, follow check, ask, link. The only
change is rule 5 with `asks = max` on a `stop` gate: today `lastColumn`
hands `"!not_following"` to `saveRun`; that value breaks `runs_step_check`
(the CHECK on `runs.step` in `0001_init.sql`), so the transaction rolls
back. Plan item 16 adds a regression test.

**Outcomes per card.** Link cards keep today's link outcome table
(`internal/meta/classify.go`, unchanged): sent → `next`; outside the window
or blocked → Fail; unknown result → Uncertain (retried when `retries` > 0);
rate limit → Throttle; PauseAccount and NotSent as today. Two outcome kinds
exist in `Apply` that no action produces today:
*   `Skip` leaves the card by its first exit: `next` on a link, `follows` on
    the gate. This is today's "Skip moves on" (`stepjob_test.go`).
*   `Done` keeps `markDone` (no exit).

### 3. Where the run is

*   `runs.node smallint NULL` is the card number of the run's current
    **link** card. It is NULL on every other step. Public reply, greeting
    and gate appear at most once, so their card is found by kind.
*   `currentCard(r)` is `*r.Node` when `r.Step` is `link` and `r.Node` names
    a link card of `r.Steps`. Otherwise it is `cardOf(r.Steps, r.Step)`, the
    first card whose steps include `r.Step`. A `node` that is out of range
    or not a link card falls back to `cardOf` and is logged at Warn. A run
    started before the upgrade has one link, so `cardOf` is unique for it.
*   `run_steps.node smallint NULL` is the card number of the row, written by
    `record` and `recordSent` from `currentCard(r)`. Their
    `ON CONFLICT DO UPDATE` also sets `node`. A `cardOf` result of 0 (no
    card) is written as NULL. The side queue's ledger INSERT
    (`publicreplyqueue.go`) does not go through `record`; its rows stay
    NULL and are labelled by kind. Old rows stay NULL too.
*   The unique key of `run_steps` stays `(run_id, step, attempt)`.

**Entering a card** happens in one place, `enterCard` (plan item 7). It runs
for every target that is not an end:
*   for a link card, it sets `r.Node` to the card number and applies
    **attempt-on-entry**: if `run_steps` already has a `link` row at the
    run's attempt, it raises `attempt` by 1 with `newAttempt` (which also
    clears `expired_by` and `call_started_at`);
*   for any other card, it sets `r.Node = nil`.

Two links on one path therefore never share an attempt. `stepRetries`
starts from zero for the new card, because the raised attempt has no
`retry` row. Stored workflows hold one link, so attempt-on-entry never
fires for them.

Every other path into `Enqueue` keeps the run on the same step and card
(re-sending the greeting, the deadline rule's greeting re-enqueue, a paused
re-enqueue in `Begin`, `Replay`), so `node` stays as it is. `SetSteps`
(restart with the live cards) sets `node` to NULL.

Tap payloads stay `r:<run>:<step>`. The steps that wait for a tap (greeting,
follow ask) belong to cards that appear at most once, so the step alone
names the card.

### 4. The engine walk

One pure function decides what comes next. It replaces `NextStep`,
`nextAfter` and `nextFor`:

```go
// Event is why the run leaves its current step.
type Event int

const (
	EvDone         Event = iota // the step finished: sent, tapped, answered by DM, found sent, or the public reply failed or moved to the side queue
	EvFollows                   // a check says "follows"
	EvNotFollowing              // a check says "not following"
	EvNoCheck                   // a check did not run (lastColumn)
	EvAskAnswered               // an ask was tapped or answered by DM
	EvSkip                      // the Skip outcome
)

type Target struct {
	Card int        // 1-based; 0 when End is set
	Step model.Step // the card's first step
	End  string     // "", "done", "not_following" or "deadline"
}

func nextCard(specs []model.StepSpec, card int, step model.Step, ev Event, asks int) Target
```

*   **Public reply and greeting** (`public_reply`, `greeting`,
    `delivery_check`) with `EvDone` or `EvSkip`: the following card. So
    after the public reply the run enters the greeting, and after a
    greeting tap (advance row 1), a DM (row 3) or a Send API greeting the
    run enters the card after the greeting, as `NextStep(greeting)` does
    today. Waiting and the delivery check stay in `Apply` and are not part
    of the walk.
*   **The gate**: rules 0-4 above with `EvFollows`, `EvNotFollowing` and
    `EvAskAnswered`; rule 5 with `EvNoCheck`; `EvSkip` takes `follows`.
*   **A link card**: its `next` exit, for `EvDone` and `EvSkip`.

`walkNext(ctx, tx, r, ev) (Target, error)` is the Tx wrapper: it reads
`asks` with `followAsks` when `r.Step` is a gate step, then calls
`nextCard(r.Steps, currentCard(r), r.Step, ev, asks)`.

| Caller | Event |
| :--- | :--- |
| `Apply` Next on public reply, greeting, delivery check, link | `EvDone` |
| `Apply` Next on `follow_check` | `EvFollows` if `o.Followed` is true, else `EvNotFollowing` (nil means "not following", as today) |
| `Apply` Skip | `EvSkip` |
| `Apply` Fail or Uncertain on the public reply | `EvDone` |
| `enqueueNext` (advance rows 1 and 3) on the greeting | `EvDone` |
| `enqueueNext` on `follow_ask` | `EvAskAnswered` |
| `lastColumn` on `follow_check` | `EvNoCheck` |
| `lastColumn` on `public_reply` (after the side-queue insert) | `EvDone` |

`EnterTarget(ctx, tx, clk, r, t)` (exported, plan item 7) acts on a
`Target`:
*   an end: `saveRun` first, so `runs.step` records where the run ended,
    then `markDone` (`"done"`) or `expire(…, t.End)` (`"not_following"`,
    `"deadline"`);
*   otherwise: `enterCard`, then `Enqueue(…, t.Step)`.

`lastColumn` returns a `Target`; `Enqueue`'s loop hands an end to the same
end branch and otherwise calls `enterCard`, sets the step and continues.

`AfterGreeting(specs)` and `FirstStep(specs)` return `(Target, bool)`. With
no greeting, `AfterGreeting` returns card 1, as today; test fixtures rely on
that. `OptionsFor(specs, card)` and `configFor(specs, card, step)` read the
card by number. `LinkSent` stays kind-based (Q5).

### 5. Replay

A Failed run stays on the step that failed: `Apply`'s Fail and Uncertain
branches do not change `runs.step`. So Replay runs at the run's own place,
`runs.step` and `runs.node`, with `delivery_check` replaying its greeting.

It refuses when the run's row for that step **at `runs.attempt`** is
`sent`. Every outcome writes at the current attempt, so this row belongs to
the current card. When no row exists at that attempt (for example a card
entered with a raised attempt and swept before it ran), Replay is accepted.

This deletes the card-order scan in `replayStep` and the `expand` helper;
`latestRows` is replaced by a single-row query, and the `Replay` doc
comment changes. With branches, the scan would have picked an older pass's
failed row before the current one.

### 6. Restarts

Restarts (advance row 4, and a new comment in `internal/router/route.go`)
keep today's rule: only a `Failed` or `Expired` run with no `sent` or
`uncertain` link row (`LinkSent`) restarts, with the workflow's current live
cards.
*   A DM restart starts at the card after the greeting. It does not resend
    the greeting, so `asks` keeps its count: a person who reached
    `asks = max` gets one check and then `not_following`, as today.
*   A comment restart starts at card 1.

"No link sent" below means no link or message row of the run is `sent` or
`uncertain`.

| Path ends with | Run ends | DM keyword restarts? |
| :--- | :--- | :--- |
| a link or message sent, then End | Done | no (run is Done) |
| End with no link or message sent (for example `follows` → End) | Done | no (run is Done) |
| `not_following` → End | Expired (not_following) | yes, if no link sent |
| a check that did not run, targets differ (rule 5) | Expired (deadline) | yes, if no link sent |
| an ask left untapped for 7 days | Expired (deadline) | yes, if no link sent |
| a failed send | Failed | yes, if no link sent |

### 7. Publish check

`validateDraft` returns `[]StepProblem`:

```go
type StepProblem struct {
	Action  int    `json:"action"`  // 1-based card number; 0 for the whole workflow
	Step    string `json:"step"`    // the card's editor kind, or as listed below
	Message string `json:"message"` // the problem text only
}
```

*   A card's `Step` is its editor kind: `public_reply`, `greeting`,
    `follow_gate`, `message` (a link with an empty URL), `link`, or the
    unknown kind as written.
*   Workflow problems keep today's `Step` values: `""` for the card count,
    `greeting` for `add a greeting`, `link` for `add a link`, `keywords`,
    `dm_keyword`.
*   Renderers print `Action %d (%s): %s` with the kind's label (`stepLabel`,
    which gains `message`) when `Action` > 0, and the message alone
    otherwise.

**Order:** the workflow rows of the table in table order, then each card in
order with its rows in table order, then keywords, then the DM keyword.

**Workflow rows** (`Action` 0):

| Check | Step | Message |
| :--- | :--- | :--- |
| 2 to 8 cards | `""` | `a workflow has 2 to 8 actions` |
| a greeting exists | `greeting` | `add a greeting` |
| a link with a URL is reachable from the greeting, or exists when there is no single greeting (Q3) | `link` | `add a link` |

**Card rows.** Rows marked * run only when the draft has exactly one
greeting.

| Check | Message |
| :--- | :--- |
| a kind is known (the card's other rows are skipped) | `unknown step type` (kept) |
| at most one greeting (on the second and later) | `only one greeting is allowed` |
| * the greeting is Action 1 or 2 | `the greeting must be action 1 or 2` |
| a public reply only as Action 1 | `the public reply must be action 1` |
| * nothing but a public reply comes before the greeting | `this action can't come before the greeting` |
| at most one follow gate (on the second and later) | `only one follow gate is allowed` |
| each exit name valid for its kind | `unknown exit "x"` |
| each exit target later than the card and at most the card count, or "end" | `this exit must point to a later action` |
| * every card after the greeting is reached from the greeting | `no action leads here` |
| config valid for its kind (`Action.Validate`) | the validator's text, e.g. `link must start with https://`, `message text is required`, `text and link are at most 1000 bytes` |
| retries 0-5, times to ask 1-5 | kept as today |
| `if_not_following` is `stop` or `continue` | `if they don't follow must be "stop" or "continue"` (kept) |

`link.Validate`:
*   an empty URL is allowed; then the text is required (`checkText`:
    `message text is required`);
*   a non-empty URL must start with `https://` (kept);
*   `text + " " + url` is at most 1000 bytes: `text and link are at most
    1000 bytes`.

`TestPublish_Invalid` (`internal/web/api_workflows_test.go`) after this
change, as `{action, step, message}`; its local `problem` type gains
`Action`. Rows not listed only gain their card number.

| Row | Expected problems |
| :--- | :--- |
| no steps `[]` | `{0, "", "a workflow has 2 to 8 actions"}`, `{0, greeting, add a greeting}`, `{0, link, add a link}` |
| no greeting `[link]` | `{0, "", "a workflow has 2 to 8 actions"}`, `{0, greeting, add a greeting}` |
| no link `[greeting]` | `{0, "", "a workflow has 2 to 8 actions"}`, `{0, link, add a link}` |
| five steps `[pub, greet, gate, link, link]` | moves to `TestPublish_ValidKeywordAndStepCombos` (now valid) |
| link before greeting `[link, greeting]` | `{0, link, add a link}`, `{1, link, this action can't come before the greeting}` |
| public reply after greeting `[greet, pub, link]` | `{2, public_reply, the public reply must be action 1}` |
| follow gate after link `[greet, link, gate]` | moves to the valid combos (now valid) |
| two greetings `[greet, greet, link]` | `{2, greeting, only one greeting is allowed}` |
| unknown kind `[greet, carrier_pigeon, link]` | `{2, carrier_pigeon, unknown step type}` |
| every error at once `[link ftp]` | `{0, "", "a workflow has 2 to 8 actions"}`, `{0, greeting, add a greeting}`, `{1, link, link must start with https://}`, then the keyword and DM-keyword rows as today |

### 8. Editor

The editor stays a server-rendered form (`editor.html`, `app.js`). Its
positions are called **rows** (row N holds Action N). The exit selects are
labelled:
*   "Then" on a link or message card (`next`);
*   "If they follow" (`follows`) and "If they still don't follow"
    (`not_following`) on the gate.

Each select offers "Next action" (value `""`), "Action K" for each later
row, and "End" (`end`).

*   **Rows.** The page always renders 8 rows, filled ones first. Fields per
    row `N`: `stepN_kind` (adds "Message"), the kind's config fields, and
    the exit selects `stepN_next`, `stepN_follows`, `stepN_not_following`.
    With JavaScript, empty rows after the first empty one are hidden, and
    "Add action" reveals the next one. Without JavaScript all 8 show
    (CUJ 5). A stored draft longer than 8 cards (possible only through the
    API) shows its first 8 and a notice at the top: "This draft has N
    actions; the editor shows 8. Publish will refuse it."
*   **Message.** "Message" saves as `kind: "link"` with no `url`. A link
    card with an empty URL loads as "Message".
*   **Saving** (`parseEditor`, which already drops empty rows): rows with
    no kind are dropped and the rest are renumbered; exits are remapped to
    the new numbers. `parseEditor` builds `StepSpec.Exits` from the
    selects:
    *   "Next action" is never stored: the exit is omitted;
    *   an exit that pointed at a dropped row is treated as "Next action";
    *   `not_following` is stored as `exits.not_following` only when it
        names a card number. "Next action" writes
        `"if_not_following": "continue"`; "End", or a missing field, writes
        nothing.
*   **Loading the gate**: an explicit `not_following` exit shows that card;
    otherwise `continue` shows "Next action" and anything else "End". A new
    gate starts at "End" (Q4). A stored `continue` gate saves back
    unchanged.
*   **Preview.** The phone preview stays a linear list of cards. Under each
    card a caption names its exits: "Then → Action 5" or "Then → End"; on
    the gate "If they follow → Action 4 · If they still don't follow →
    Action 5". The server renders the captions for the no-JavaScript page.
    `app.js` `render()` rebuilds the whole preview, captions included, from
    the current field and select values: "Next action" prints the following
    card's number, or "End" after the last card.
*   **Review page.** It lists each card with its exits and the publish
    problems for that card under it. `buildReview` groups by `Action`; the
    `Action` 0 problems are grouped by `Step` under "Whole workflow", so
    keyword and DM-keyword rows stay apart as today.
*   **Ledger page.** A `link` row with a `node` is labelled `Action N ·
    link`. Every other row shows its step, as today. No snapshot is read.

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
*   **Reason for Rejection**: a link already sends its text in one DM; an
    empty URL gives the same message with none of that cost.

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
| Rollback to the old binary | The old binary ignores `exits` and `node`. It finds cards by kind, so a run whose snapshot has exits or two links runs wrongly: card 6 could send card 4's URL. Linear workflows keep working; a message card sends its text plus a trailing space. | The rollback procedure in the plan. Schema 13 is compatible with the old binary (two nullable columns). |
| Migration lock time | `ADD COLUMN … NULL` with no default is a catalog change, but it needs a short ACCESS EXCLUSIVE lock on `runs` and `run_steps`. | `SET lock_timeout = '1s'` then `RESET`, as in migrations 0003-0009 (design.md §9.8, Upgrades). |
| More DMs per run | Each extra card is one more `send_api` slot and one more chance of 2534037 while million-chat is not the conversation owner. | Shared bucket as today; 8-card cap; ownership fix tracked separately (NG7). |
| Many DMs to one thread are throttled | A path of up to 11 DMs queued back to back can trigger Meta's per-thread limit. A throttle pauses the account's whole `send_api` bucket for `ThrottleBackoff`, so every run waits. | **[Claude]** The 8-card cap bounds the path. The pause is the existing throttle handling and ends on its own. Pacing per thread was rejected: it needs a per-contact schedule next to the per-account bucket, for a risk Meta gives no number for. |
| 24-hour window closes mid-path | A later card is not sent. | Cards are queued right after the tap; the card's deadline is the window end, then `Expired ('deadline')`, as for `link` today. |
| Restart rules differ by path shape | A non-follower who got the short link cannot get the full guide later. | Kept deliberately (section 6, Q5). |
| Follow check reads the profile without documented consent | A real follower can be routed to `not_following`. | Out of scope (NG7). The `not_following` exit lets the creator avoid a hard gate. |
| A check that cannot run in time | Today, with `asks = max` on a `stop` gate, the transaction fails on `runs_step_check` and rolls back. | Rule 5 (Q6). |
| Asks answered by DM | Today a DM answering an ask does not raise `attempt`, so the ask row is overwritten and the count stays at 1; with `max_asks` ≥ 2 the gate asks until the window closes. | Advance row 3 calls `newAttempt` whenever it advances (Q6). |
| Asks after a DM greeting | Today, after a DM answering the greeting or a Send API greeting, the first ask shares the greeting's attempt and is not counted, so a person can get `max_asks + 1` asks. | `followAsks` counts asks at `attempt >=` the latest greeting's attempt (Q6). |

## Non-Functional Requirements

*   **Rollout**: migration 0013 adds two nullable columns. The one-shot
    `migrate` service in `compose.yaml` runs it before the app starts.
*   **Performance**: the walk is a lookup in an array of at most 8 cards.
    Publish validation is linear in cards plus exits.
*   **Snapshot size**: at most 8 cards; a link card's text plus URL is at
    most 1000 bytes.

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
the main design. All paths are relative to the repository root.

### Phase 1: format and card helpers

#### 1. `internal/model/model.go` (Modify)

*   Add `StepSpec.Exits map[string]json.RawMessage`
    (`json:"exits,omitempty"`).
*   Add `Run.Node *int` and `RunStep.Node *int`.

#### 2. `internal/engine/cards.go` (Create)

*   `const MaxCards = 8`.
*   `func ExitNames(kind string) []string`: `["next"]` for `link`,
    `["follows", "not_following"]` for `follow_gate`, nil otherwise.
*   `func ExitTarget(specs []model.StepSpec, card int, exit string) (target int, ok bool)`:
    the 1-based target card, or `ok = false` for end; applies the defaults
    and the "explicit exit wins" rule of section 1; an invalid value is end,
    logged at Warn.
*   `func ExitValue(raw json.RawMessage, card, count int) (target int, end bool, valid bool)`:
    parses one exit without logging; used by `ExitTarget` and by publish.
*   `func cardSteps(kind string) []model.Step`: `greeting` → greeting,
    delivery_check; `follow_gate` → follow_check, follow_ask; else the
    kind. Replaces `expandsTo` and the replay `expand`.
*   `func cardOf(specs []model.StepSpec, step model.Step) int`: the first
    card whose steps include `step`; 0 when none.
*   `func currentCard(r *model.Run) int` (section 3).

#### 3. `internal/engine/cards_test.go` (Create, package `engine`)

*   `ExitTarget` on literal arrays:
    *   the last card's `next` → end;
    *   a gate with no key → `not_following` end;
    *   a gate with `continue` → `not_following` = the following card;
    *   an explicit number; `"end"`;
    *   an explicit `not_following` beats `continue`;
    *   a backward number → end.
*   `cardOf` on the layouts of `scenario.DefaultSteps` and
    `scenario.ContinueSteps`, written out inline: greeting → 1 or 2 by
    layout; `delivery_check` → the greeting's card; `follow_ask` → the
    gate's card; a missing kind → 0.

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
    `run_steps.node` as nullable `smallint`. The Down section is run in the
    rollback verification.

### Phase 3: engine and router

Phase 3 changes every caller of the engine functions whose signatures
change, so it builds on its own. `IfNotFollowingStop`,
`IfNotFollowingContinue` and `StepOptions.IfNotFollowing` stay; they now set
the default of a missing `not_following` exit.

#### 6. `internal/engine/steps.go` (Modify)

*   Remove `NextStep`, `nextAfter`, `expandsTo` and `firstStep`.
*   `func FirstStep(specs []model.StepSpec) (Target, bool)`: card 1 and its
    first step; false for an empty array.

#### 7. `internal/engine/walk.go` (Create)

*   `Event`, `Target` and `nextCard` as in section 4.
*   `func walkNext(ctx context.Context, tx pgx.Tx, r *model.Run, ev Event) (Target, error)`.
*   `func enterCard(ctx context.Context, tx pgx.Tx, r *model.Run, t Target) error`
    (section 3).
*   `func EnterTarget(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, t Target) error`
    (section 4). Replaces `enterOrStop`.

#### 8. `internal/engine/stepopts.go` (Modify)

*   `func OptionsFor(specs []model.StepSpec, card int) StepOptions`.
*   Remove `nextFor`, `enterOrStop` and `stopNotFollowing`.
*   `followAsks`: `attempt >=` the latest greeting attempt (was `>`).

#### 9. `internal/engine/outcome.go` (Modify)

*   `Apply` calls `OptionsFor(r.Steps, currentCard(r))`.
*   `enterNext(ctx, tx, clk, r, ev Event)` calls `walkNext` then
    `EnterTarget`; its callers pass the events of the section 4 table.
*   The `Skip` branch calls `enterNext(…, EvSkip)`.
*   `record` writes `node` (section 3), also in its `ON CONFLICT DO UPDATE`.
*   `ApplyDeadlineRule`: the `public_reply`/`follow_check` case passes
    `lastColumn`'s `Target` to `EnterTarget`.

#### 10. `internal/engine/advance.go` (Modify)

*   `enqueueNext` calls `walkNext` (event per the section 4 table) then
    `EnterTarget`.
*   Advance row 3 (a DM while Waiting) calls `newAttempt(ctx, tx, r, nil)`
    before `enqueueNext`, as row 1 does.
*   `recordSent` writes `node`, also in its `ON CONFLICT DO UPDATE`.
*   `func AfterGreeting(specs []model.StepSpec) (Target, bool)`.
*   `EnterAfterGreeting` uses `EnterTarget`.
*   `SetSteps` sets `r.Node = nil` and writes it.
*   `LinkSent` is unchanged (Q5).

#### 11. `internal/engine/enqueue.go` (Modify)

*   `func lastColumn(ctx context.Context, tx pgx.Tx, r *model.Run, step model.Step, now time.Time) (Target, error)`:
    `follow_check` calls `walkNext(…, EvNoCheck)`; `public_reply` inserts
    into the side queue, then `walkNext(…, EvDone)`.
*   `Enqueue`'s loop handles the `Target` as section 4 says.
*   `saveRun` writes `node`.

#### 12. `internal/engine/stepjob.go` (Modify)

*   `func configFor(specs []model.StepSpec, card int, step model.Step) json.RawMessage`;
    `Begin` calls it with `currentCard(r)`.
*   `runColumns` and `LockRun` read `node`.

#### 13. `internal/engine/replay.go` (Modify)

*   `replayStep` returns `runs.step` (greeting for `delivery_check`); delete
    the Failed-run scan and `expand`.
*   Replace `latestRows` with `rowAt(ctx, q, runID, step, attempt) (string, error)`;
    `replayTarget` refuses when it returns `sent`.
*   `CanReplay` also selects `r.node` and `r.attempt`.
*   Update the `Replay` doc comment.

#### 14. `internal/actions/link.go` (Modify)

*   `Validate` as in section 7.
*   `Run` sends `c.Text` alone when `c.URL` is empty.

#### 15. `internal/router/route.go`, `internal/router/message.go` (Modify)

*   `newRun` and `repeat` (route.go) take the `Target` from
    `engine.FirstStep` and enter it with `engine.EnterTarget`. The greeting
    re-enqueue in `repeat` keeps `engine.Enqueue`.
*   message.go: `engine.AfterGreeting` returns a `Target`; `newDMRun`
    stores `start.Step`; the start keeps `engine.EnterAfterGreeting`.

#### 16. Engine, actions and route tests (Modify / Create)

*   `internal/engine/advance_test.go` (Modify):
    *   `fixture.load` scans `node`;
    *   rewrite `TestAfterGreeting` for `(Target, bool)`;
    *   an old tap `r:<run>:follow_ask` on a run with NULL `node`, on
        `scenario.DefaultSteps`'s layout → the run is Queued on
        `follow_check`, `node` NULL;
    *   `max_asks` 2, two asks answered by DM → the third check's "not
        following" ends the run `Expired ('not_following')`;
    *   `max_asks` 1, the greeting answered by DM → exactly one ask is sent;
        the same through a Send API greeting.
*   `internal/engine/steps_test.go` (Modify): delete `TestNextStep` (its
    cases move to `walk_test.go`).
*   `internal/engine/stepopts_test.go` (Modify): `TestOptionsFor_Clamps`
    passes card numbers.
*   `internal/engine/walk_test.go` (Create, package `engine`; `nextCard` is
    pure, so no database):
    *   **Legacy** `[public_reply, greeting, follow_gate, link]`, no
        `if_not_following`: public reply `EvDone` → {2, greeting}; greeting
        `EvDone` → {3, follow_check}; `EvFollows` → {4, link};
        `EvNotFollowing` with asks 0 → {3, follow_ask}; `EvAskAnswered`
        with asks 1 of 1 → {3, follow_check}; `EvNotFollowing` with asks 1
        of 1 → `{End: "not_following"}`; link `EvDone` → `{End: "done"}`.
    *   **Legacy with `continue`**: `EvAskAnswered` with asks 1 of 1 → {4,
        link} (no check); `EvNoCheck` with asks 1 of 1 → {4, link}.
    *   **CUJ 2**: `EvFollows` → {4, link}; `EvNotFollowing` with asks 2 of
        2 → {5, link}; card 5 `EvDone` → {6, link}; card 6 `EvDone` →
        `{End: "done"}`; card 4 `EvDone` → `{End: "done"}`;
        `EvAskAnswered` with asks 2 of 2 → {3, follow_check} (targets
        differ); `EvNoCheck` with asks 2 of 2 → `{End: "deadline"}`;
        `EvNoCheck` with asks 1 of 2 → {3, follow_ask}; gate `EvSkip` →
        {4, link}.
    *   **Both exits Action 4**: `EvAskAnswered` with asks 2 of 2 → {4,
        link} without a check.
*   `internal/engine/enqueue_test.go` (Modify): a `stop` gate at asks =
    max whose check has no slot before the window closes → the run is
    `Expired ('deadline')` with `runs.step = follow_check`, the transaction
    commits, and `Replay` accepts it. The existing no-slot tests (asks <
    max → `follow_ask`) pass unchanged.
*   `internal/engine/stepjob_test.go` (Modify): on CUJ 2's cards, two links
    on one path write rows at attempts a and a+1 with `node` 5 and 6;
    retries of the second start at 0. "Skip moves on" passes unchanged.
*   `internal/engine/replay_test.go` (Modify), one run on CUJ 2's cards:
    *   card 5 sent, card 6 Failed → Replay sends card 6;
    *   card 5 sent, the run entered card 6 at a raised attempt and was
        swept with no row → Replay is accepted and sends card 6.
*   `internal/actions/actions_test.go` (Modify):
    *   invert the empty-URL case (`:187`) and the "link empty" row
        (`:220`): an empty URL with text is valid; with empty text it fails
        `message text is required`;
    *   a link with no URL sends the text alone;
    *   `text + " " + url` of exactly 1000 bytes (multi-byte text) is
        valid; 1001 bytes fails `text and link are at most 1000 bytes`.
*   `internal/scenario/route_test.go` and `route_repeat_test.go` (Modify):
    a new run on CUJ 2's cards starts at card 1 with `node` NULL; a comment
    restart sets `node` to NULL.

### Phase 4: web

#### 17. `internal/web/validate.go` (Modify)

*   Implement section 7. `maxSteps` → `engine.MaxCards`. Remove `stepOrder`
    and `stepOrderHelp`. `stepLabel` adds `"message": "message"`.
*   Add `editorKind(s model.StepSpec) string`: `message` for a link with an
    empty URL, else the kind.

#### 18. `internal/web/service.go` (Modify)

*   `StepProblem` as in section 7.
*   Add `LedgerStep.Node *int` (`json:"node"`); the ledger query selects
    `run_steps.node`.

#### 19. `internal/web/pages.go`, `internal/web/pages_ledger.go` (Modify)

*   Set `editorSlots = engine.MaxCards`; `stepKinds` adds message.
*   Replace `slotView.IfNotFollowing` with `Next`, `Follows`, `NotFollowing
    string` (select values: `""`, `"end"` or a card number) and add
    `Later []int` (the card numbers after this row, for the select
    options).
*   `slotsFrom` maps a link with an empty URL to Message and loads the exit
    selects (section 8); it shows the first 8 cards of a longer draft and
    sets the notice.
*   `parseEditor` builds `StepSpec.Exits` and remaps them (section 8).
*   The web `configFor` writes `if_not_following` from `NotFollowing` as
    section 8 says; it no longer reads `IfNotFollowing`.
*   `buildReview` groups by `Action`, then by `Step` for `Action` 0.
*   The ledger label `Action N · link`; `stepWords` adds message.

#### 20. `internal/web/templates/editor.html`, `review.html`, `ledger.html`, `internal/web/static/app.js` (Modify)

*   editor.html: render the exit selects per row (`data-for` lists include
    `message`); replace the `if_not_following` select with "If they still
    don't follow"; remove the fixed-order hint; render the captions under
    each preview card.
*   app.js: "Add action" reveals the next hidden row; each row shows only
    its kind's fields and selects; `render()` rebuilds the preview with
    captions (section 8); a message previews as text without a button.
*   review.html and ledger.html: show the card labels and exits.

#### 21. Web tests (Modify / Create)

*   `internal/web/validate_four_test.go` → `validate_cards_test.go`: one
    case per row of the section 7 tables; the positional `StepProblem`
    literals become keyed; the 4-slot assertion (`:21-23`) becomes 8.
*   `internal/web/api_workflows_test.go`: `TestPublish_Invalid` as the
    section 7 table; the two newly valid rows join
    `TestPublish_ValidKeywordAndStepCombos`; a 9-card body → 422 with
    `{0, "", "a workflow has 2 to 8 actions"}`; exits round-trip through
    `PUT /api/workflows/{id}`.
*   `internal/web/pages_test.go`:
    *   `TestEditor_FollowGateSave` keeps its expected JSON (Next action →
        `continue`, End → no key);
    *   load a `continue` gate and save it unchanged → identical stored
        JSON;
    *   a POST without `stepN_not_following` stores no key (End);
    *   an exit to a dropped row is omitted, and a `not_following` to a
        dropped row writes `continue`;
    *   renumbering after a dropped middle row;
    *   a Message row saves as a link with no URL.

### Phase 5: scenarios and docs

#### 22. `internal/scenario/world.go`, `internal/scenario/coverage_test.go` (Modify)

*   `runColumns`, `RunOf` and `Ledger` read and return `node`.
*   Raise the coverage bound 41 → 42 everywhere it appears (the comment on
    line 82, the loop on line 105, and twice in the log line on line 116).

#### 23. `internal/scenario/s42_branch_on_follow_test.go` (Create)

*   CUJ 2's cards. A non-follower: Meta calls in order PublicReply,
    PrivateReply, FollowCheck, SendDM (ask), FollowCheck, SendDM (ask),
    FollowCheck, SendDM (card 5), SendDM (card 6); `run_steps.node` of the
    two link rows is 5 and 6; the run ends Done.
*   A follower: PublicReply, PrivateReply, FollowCheck, SendDM (card 4);
    the link row's `node` is 4; the run ends Done.

#### 24. `docs/design.md`, `docs/docker.md` (Modify)

*   design.md §2.1 (Goals) goal 4, §4.1 (Functional) items 3, 5 and 6, §7
    (Data model), §8.2, §8.3, §8.4 (the walk replaces the fixed order), §8.9
    (S42), §9.6 (Builder UI) and §13 (Decisions log): each gets one sentence
    and a link to this design.
*   docker.md: the rollback procedure below.

### Rollback procedure

1.  List the workflows whose live cards, or whose unfinished runs'
    snapshots, hold exits or more than one link card:

    ```sql
    SELECT id FROM workflows
    WHERE jsonb_path_exists(live_steps, '$[*].exits')
       OR jsonb_array_length(jsonb_path_query_array(live_steps, '$[*] ? (@.kind == "link")')) > 1
       OR id IN (SELECT workflow_id FROM runs
                 WHERE state NOT IN ('Done', 'Failed', 'Expired')
                   AND (jsonb_path_exists(steps, '$[*].exits')
                        OR jsonb_array_length(jsonb_path_query_array(steps, '$[*] ? (@.kind == "link")')) > 1));
    ```
2.  Pause each one with the editor's Pause button (`Service.PauseWorkflow`).
    Queued runs become Held. Waiting runs stay Waiting until a tap.
3.  Deploy the previous image. It must start and serve against schema 13:
    it never reads `node`, and goose ignores versions that exist only in
    the database.
4.  Leave the listed workflows paused until the new image is deployed
    again. If a paused workflow must run on the old image, republish it as
    a linear workflow with one link; its Held runs keep their branched
    snapshot, so reset them ("reset test commenter") rather than resume
    them.
5.  The nightly `pg_dump` from the `backup` service (`docs/docker.md`) is
    the last resort.

### Verification Plan

The per-phase gate above covers build, format and tests. In addition:

*   **CUJ 1 on a copy of the live database.** A copy holds real tokens, so
    nothing may reach Graph:
    1.  Before the upgrade, find a run `Waiting` on its greeting and pause
        its workflow:
        `SELECT id, workflow_id FROM runs WHERE state = 'Waiting' AND step = 'greeting' LIMIT 1;`
    2.  Upgrade, then post a signed tap to `/webhook`:

        ```sh
        BODY='{"object":"instagram","entry":[{"id":"<ig account id>","time":0,"messaging":[{"sender":{"id":"<contact ig id>"},"recipient":{"id":"<ig account id>"},"timestamp":0,"postback":{"mid":"verify-1","title":"Send it","payload":"r:<run id>:greeting"}}]}]}'
        SIG=$(printf '%s' "$BODY" | openssl dgst -sha256 -hmac "$APP_SECRET" | sed 's/^.* //')
        curl -s -X POST "$BASE/webhook" -H "Content-Type: application/json" \
          -H "X-Hub-Signature-256: sha256=$SIG" --data "$BODY"
        ```
    3.  `SELECT state, step, node FROM runs WHERE id = <run id>;` returns
        `Held`, `follow_check`, NULL. The run is Held because its workflow
        is paused, so the follow check is not dispatched.
*   **CUJ 2 on test accounts**: publish CUJ 2's cards on a new reel (never
    on the three prototype reels). One test account that follows and one
    that does not each comment and tap. The follower gets card 4 only; the
    non-follower gets cards 5 and 6; the ledger shows "Action 5 · link" and
    "Action 6 · link".
*   **Rollback**: on a scratch copy of the database at schema 13:
    1.  run the previous image with the Meta app settings removed; it
        starts without running a migration and `/healthz` returns 200;
    2.  run `go run github.com/pressly/goose/v3/cmd/goose@v3.30.2 -dir internal/store/migrations postgres "$SCRATCH_URL" down`
        once; `runs.node` and `run_steps.node` are gone; `up` adds them
        again.

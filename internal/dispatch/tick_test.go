package dispatch_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/million-chat/mc/internal/dispatch"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/scenario"
	"github.com/million-chat/mc/internal/store"
)

const stepWorkers = 200

// queue inserts n Queued private-reply greetings for acct's workflow wf, each
// with its own contact and comment. Run g (1..n) was commented and created at
// created(g). It returns the run ids in g order.
func queue(t *testing.T, w *scenario.World, acct, wf int64, prefix string, n int, created func(g int) time.Time) []int64 {
	t.Helper()
	ids := make([]int64, 0, n)
	for g := 1; g <= n; g++ {
		at := created(g)
		var id int64
		err := w.Pool.QueryRow(w.Ctx, `
			WITH c AS (INSERT INTO contacts (ig_account_id, ig_user_id) VALUES ($1, $3 || $4::text) RETURNING id),
			     cm AS (INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, commented_at, received_at, outcome)
			            SELECT 'c_' || $3 || $4::text, $1, 'm', id, $5, $5, 'matched' FROM c RETURNING comment_id, contact_id)
			INSERT INTO runs (workflow_id, comment_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
			SELECT $2, cm.comment_id, w.live_steps, $1, cm.contact_id, 'comment', 'Queued', 'greeting', 'private_reply', $5, $5
			FROM cm, workflows w WHERE w.id = $2 RETURNING runs.id`, acct, wf, prefix, strconv.Itoa(g), at).Scan(&id)
		if err != nil {
			t.Fatalf("queue: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

// queueMany inserts n runs like queue, in one statement, created an hour ago.
func queueMany(t *testing.T, w *scenario.World, acct, wf int64, prefix string, n int) {
	t.Helper()
	at := w.Clock.Now().Add(-time.Hour)
	if _, err := w.Pool.Exec(w.Ctx, `
		WITH c AS (INSERT INTO contacts (ig_account_id, ig_user_id)
		           SELECT $1, $3 || g FROM generate_series(1, $4::int) g RETURNING id, ig_user_id),
		     cm AS (INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, commented_at, received_at, outcome)
		            SELECT 'c_' || ig_user_id, $1, 'm', id, $5, $5, 'matched' FROM c RETURNING comment_id, contact_id)
		INSERT INTO runs (workflow_id, comment_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $2, cm.comment_id, w.live_steps, $1, cm.contact_id, 'comment', 'Queued', 'greeting', 'private_reply', $5, $5
		FROM cm, workflows w WHERE w.id = $2`, acct, wf, prefix, n, at); err != nil {
		t.Fatalf("queueMany: %v", err)
	}
}

func tick(t *testing.T, w *scenario.World) {
	t.Helper()
	if err := dispatch.Tick(w.Ctx, w.Pool, w.Clock, w.River, stepWorkers); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

// dispatched returns the ids of the account's Dispatched runs.
func dispatched(t *testing.T, w *scenario.World, acct int64) []int64 {
	t.Helper()
	rows, err := w.Pool.Query(w.Ctx, `SELECT id FROM runs WHERE ig_account_id = $1 AND state = 'Dispatched' ORDER BY id`, acct)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// jobRuns returns the run ids of the available greeting jobs.
func jobRuns(t *testing.T, w *scenario.World) []int64 {
	t.Helper()
	res, err := w.River.JobList(w.Ctx, river.NewJobListParams().Kinds("greeting").
		States(rivertype.JobStateAvailable).First(1000))
	if err != nil {
		t.Fatal(err)
	}
	var out []int64
	for _, j := range res.Jobs {
		var a engine.GreetingArgs
		if err := json.Unmarshal(j.EncodedArgs, &a); err != nil {
			t.Fatal(err)
		}
		out = append(out, a.RunID)
	}
	return out
}

func setup(t *testing.T) (*scenario.World, int64, int64) {
	t.Helper()
	w := scenario.New(t)
	acct := w.Account("acct")
	wf, _ := w.Reel(acct, scenario.ReelOpts{})
	return w, acct, wf
}

func TestTick_FIFOPerAccount(t *testing.T) {
	w, acct, wf := setup(t)
	// Higher g = older: created_at order is the reverse of id order.
	ids := queue(t, w, acct, wf, "p", 5, func(g int) time.Time { return w.Clock.Now().Add(-time.Duration(g) * time.Minute) })
	var order []int64
	for range 5 {
		tick(t, w)
		got := dispatched(t, w, acct)
		if len(got) != 1 {
			t.Fatalf("dispatched = %v, want one run per tick at 200/h", got)
		}
		order = append(order, got[0])
		if _, err := w.Pool.Exec(w.Ctx, `UPDATE runs SET state = 'Done' WHERE id = $1`, got[0]); err != nil {
			t.Fatal(err)
		}
		w.Clock.Advance(18 * time.Second) // one slot at 200/h
	}
	for i := range order {
		if want := ids[len(ids)-1-i]; order[i] != want {
			t.Fatalf("release order = %v, want oldest first %v reversed", order, ids)
		}
	}
}

func TestTick_IdleBucketReleasesOne(t *testing.T) {
	w, acct, wf := setup(t)
	now := w.Clock.Now()
	if _, err := w.Pool.Exec(w.Ctx, `UPDATE rate_buckets SET next_slot = $2 WHERE ig_account_id = $1`, acct, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	queueMany(t, w, acct, wf, "p", 300)
	tick(t, w)
	if got := dispatched(t, w, acct); len(got) != 1 {
		t.Fatalf("dispatched %d runs, want 1", len(got))
	}
	if got := jobRuns(t, w); len(got) != 1 {
		t.Fatalf("greeting jobs = %v, want 1", got)
	}
	var next time.Time
	var released int
	if err := w.Pool.QueryRow(w.Ctx, `SELECT next_slot, hour_released FROM rate_buckets
		WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, acct).Scan(&next, &released); err != nil {
		t.Fatal(err)
	}
	// R29: the clamp is one tick (1 s), so the slot after now − 1 s is 17 s ahead.
	if want := now.Add(17 * time.Second); !next.Equal(want) || released != 1 {
		t.Fatalf("next_slot = %v, hour_released = %d; want %v, 1", next, released, want)
	}

	// The next slot is 17 s away: nothing more until then.
	w.Clock.Advance(16 * time.Second)
	tick(t, w)
	if got := dispatched(t, w, acct); len(got) != 1 {
		t.Fatalf("after 16 s: dispatched %d, want 1", len(got))
	}
	w.Clock.Advance(time.Second)
	tick(t, w)
	if got := dispatched(t, w, acct); len(got) != 2 {
		t.Fatalf("after 17 s: dispatched %d, want 2", len(got))
	}
}

// queueLinks inserts n Queued link steps on send_api (window open) for acct.
func queueLinks(t *testing.T, w *scenario.World, acct, wf int64, n int) {
	t.Helper()
	now := w.Clock.Now()
	if _, err := w.Pool.Exec(w.Ctx, `
		WITH c AS (INSERT INTO contacts (ig_account_id, ig_user_id, window_until)
		           SELECT $1, 'l' || g, $4 FROM generate_series(1, $3::int) g RETURNING id)
		INSERT INTO runs (workflow_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $2, w.live_steps, $1, c.id, 'comment', 'Queued', 'link', 'send_api', $5, $5
		FROM c, workflows w WHERE w.id = $2`, acct, wf, n, now.Add(engine.WindowMargin), now.Add(-time.Minute)); err != nil {
		t.Fatalf("queueLinks: %v", err)
	}
}

// TestTick_FastBucket (R29): an idle send_api bucket (100/s) releases about
// one second of runs per tick, bounded by the share.
func TestTick_FastBucket(t *testing.T) {
	t.Run("about 100 a second", func(t *testing.T) {
		w, acct, wf := setup(t)
		if _, err := w.Pool.Exec(w.Ctx, `UPDATE rate_buckets SET next_slot = $2 WHERE ig_account_id = $1`,
			acct, w.Clock.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		queueLinks(t, w, acct, wf, 300)
		tick(t, w)
		// Slots every 10 ms in [now − 1 s, now]: 101.
		if got := dispatched(t, w, acct); len(got) != 101 {
			t.Fatalf("first tick: dispatched %d, want 101", len(got))
		}
		if _, err := w.Pool.Exec(w.Ctx, `UPDATE runs SET state = 'Done' WHERE state = 'Dispatched'`); err != nil {
			t.Fatal(err)
		}
		w.Clock.Advance(time.Second)
		tick(t, w)
		if got := dispatched(t, w, acct); len(got) != 100 {
			t.Fatalf("next second: dispatched %d, want 100", len(got))
		}
	})
	t.Run("bounded by the share", func(t *testing.T) {
		w, acct, wf := setup(t)
		queueLinks(t, w, acct, wf, 300)
		w.Clock.Advance(time.Second) // next_slot = now − 1 s
		if err := dispatch.Tick(w.Ctx, w.Pool, w.Clock, w.River, 50); err != nil {
			t.Fatal(err)
		}
		if got := dispatched(t, w, acct); len(got) != 50 {
			t.Fatalf("dispatched %d, want 50 (share of 50 step workers)", len(got))
		}
	})
}

func TestTick_Isolation(t *testing.T) {
	w, a, wfA := setup(t)
	b := w.Account("other")
	wfB, _ := w.Reel(b, scenario.ReelOpts{})
	queueMany(t, w, a, wfA, "a", 10_000)
	idsB := queue(t, w, b, wfB, "b", 1, func(int) time.Time { return w.Clock.Now() })
	tick(t, w)
	if got := dispatched(t, w, b); len(got) != 1 || got[0] != idsB[0] {
		t.Fatalf("account B dispatched = %v, want %v", got, idsB)
	}
	if got := dispatched(t, w, a); len(got) != 1 {
		t.Fatalf("account A dispatched %d, want 1", len(got))
	}
}

func TestTick_SkipsPastDeadline(t *testing.T) {
	w, acct, wf := setup(t)
	now := w.Clock.Now()
	// The older comment is 7 days old: past the 6.5-day greeting deadline.
	ids := queue(t, w, acct, wf, "p", 2, func(g int) time.Time {
		if g == 1 {
			return now.Add(-7 * 24 * time.Hour)
		}
		return now.Add(-time.Minute)
	})
	tick(t, w)
	if got := dispatched(t, w, acct); len(got) != 1 || got[0] != ids[1] {
		t.Fatalf("dispatched = %v, want only %d", got, ids[1])
	}
	var state string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT state FROM runs WHERE id = $1`, ids[0]).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "Queued" {
		t.Fatalf("past-deadline run state = %s, want Queued (left for the sweeper)", state)
	}
}

func TestTick_ShareOfStepWorkers(t *testing.T) {
	w, acct, wf := setup(t)
	queue(t, w, acct, wf, "p", 2, func(g int) time.Time { return w.Clock.Now().Add(-time.Duration(g) * time.Minute) })
	if _, err := w.Pool.Exec(w.Ctx, `UPDATE runs SET state = 'Calling' WHERE id = (SELECT min(id) FROM runs)`); err != nil {
		t.Fatal(err)
	}
	// One account with backlog and one step worker: the call in progress uses
	// the whole share.
	if err := dispatch.Tick(w.Ctx, w.Pool, w.Clock, w.River, 1); err != nil {
		t.Fatal(err)
	}
	if got := dispatched(t, w, acct); len(got) != 0 {
		t.Fatalf("dispatched = %v, want none (share used)", got)
	}
	// Two step workers: one call in progress leaves room for one more.
	if err := dispatch.Tick(w.Ctx, w.Pool, w.Clock, w.River, 2); err != nil {
		t.Fatal(err)
	}
	if got := dispatched(t, w, acct); len(got) != 1 {
		t.Fatalf("dispatched = %v, want one", got)
	}
}

// bucket is the private_reply row's ramp state.
type bucket struct {
	rate          float64
	busyClean     int
	backoff       int
	throttled     bool
	holdUntil     *time.Time
	hourStartedAt *time.Time
}

func readBucket(t *testing.T, w *scenario.World, acct int64) bucket {
	t.Helper()
	var b bucket
	if err := w.Pool.QueryRow(w.Ctx, `SELECT rate, busy_clean_hours, backoff_level, hour_throttled, ramp_hold_until, hour_started_at
		FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, acct).
		Scan(&b.rate, &b.busyClean, &b.backoff, &b.throttled, &b.holdUntil, &b.hourStartedAt); err != nil {
		t.Fatal(err)
	}
	return b
}

func inTx(t *testing.T, w *scenario.World, fn func(tx pgx.Tx) error) {
	t.Helper()
	if err := store.InTx(w.Ctx, w.Pool, fn); err != nil {
		t.Fatal(err)
	}
}

// busyHour makes the current hour of acct's private_reply bucket busy (full
// rate released, backlog left) and rolls it an hour later.
func busyHour(t *testing.T, w *scenario.World, acct int64) {
	t.Helper()
	if _, err := w.Pool.Exec(w.Ctx, `UPDATE rate_buckets SET hour_started_at = $2, hour_released = ceil(rate), hour_backlog_left = true
		WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, acct, w.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	w.Clock.Advance(time.Hour)
	inTx(t, w, func(tx pgx.Tx) error { return dispatch.RampHour(w.Ctx, tx, w.Clock) })
}

func throttle(t *testing.T, w *scenario.World, acct int64) {
	t.Helper()
	inTx(t, w, func(tx pgx.Tx) error {
		return engine.PauseBucket(w.Ctx, tx, w.Clock, acct, model.LimitPrivateReply, model.Outcome{Kind: "Throttle", Code: 4})
	})
}

func TestRamp(t *testing.T) {
	t.Run("24 busy clean hours add 50/h", func(t *testing.T) {
		w, acct, _ := setup(t)
		for i := 1; i <= 23; i++ {
			busyHour(t, w, acct)
		}
		if b := readBucket(t, w, acct); b.rate != 200 || b.busyClean != 23 {
			t.Fatalf("after 23 h: %+v, want 200/h, 23", b)
		}
		busyHour(t, w, acct)
		if b := readBucket(t, w, acct); b.rate != 250 || b.busyClean != 24 {
			t.Fatalf("after 24 h: %+v, want 250/h, 24", b)
		}
	})
	t.Run("idle, throttled or not-full hours do not count", func(t *testing.T) {
		w, acct, _ := setup(t)
		for _, set := range []string{
			`hour_released = 0, hour_backlog_left = false`,                                // idle
			`hour_released = ceil(rate), hour_backlog_left = false`,                       // emptied the line
			`hour_released = ceil(rate) - 1, hour_backlog_left = true`,                    // below full rate
			`hour_released = ceil(rate), hour_backlog_left = true, hour_throttled = true`, // throttled
		} {
			if _, err := w.Pool.Exec(w.Ctx, `UPDATE rate_buckets SET hour_started_at = $2, `+set+`
				WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, acct, w.Clock.Now()); err != nil {
				t.Fatal(err)
			}
			w.Clock.Advance(time.Hour)
			inTx(t, w, func(tx pgx.Tx) error { return dispatch.RampHour(w.Ctx, tx, w.Clock) })
			if b := readBucket(t, w, acct); b.busyClean != 0 {
				t.Fatalf("%s: busy_clean_hours = %d, want 0", set, b.busyClean)
			}
		}
	})
	t.Run("hour rolls only after an hour", func(t *testing.T) {
		w, acct, _ := setup(t)
		inTx(t, w, func(tx pgx.Tx) error { return dispatch.RampHour(w.Ctx, tx, w.Clock) })
		start := readBucket(t, w, acct).hourStartedAt
		if start == nil || !start.Equal(w.Clock.Now()) {
			t.Fatalf("hour_started_at = %v, want now", start)
		}
		w.Clock.Advance(59 * time.Minute)
		inTx(t, w, func(tx pgx.Tx) error { return dispatch.RampHour(w.Ctx, tx, w.Clock) })
		if got := readBucket(t, w, acct).hourStartedAt; !got.Equal(*start) {
			t.Fatalf("hour_started_at moved to %v before the hour ended", got)
		}
	})
	t.Run("a throttle halves the rate, resets and holds 24 h", func(t *testing.T) {
		w, acct, _ := setup(t)
		for range 24 {
			busyHour(t, w, acct)
		}
		for range 3 {
			busyHour(t, w, acct)
		}
		throttle(t, w, acct)
		now := w.Clock.Now()
		b := readBucket(t, w, acct)
		if b.rate != 125 || b.busyClean != 0 || !b.throttled || b.holdUntil == nil || !b.holdUntil.Equal(now.Add(24*time.Hour)) {
			t.Fatalf("after throttle: %+v, want 125/h, 0, throttled, hold %v", b, now.Add(24*time.Hour))
		}
		// The throttled hour neither counts nor resets the backoff.
		w.Clock.Advance(time.Hour)
		inTx(t, w, func(tx pgx.Tx) error { return dispatch.RampHour(w.Ctx, tx, w.Clock) })
		if b := readBucket(t, w, acct); b.busyClean != 0 || b.backoff != 1 || b.throttled {
			t.Fatalf("after the throttled hour: %+v, want 0 busy, backoff 1, flag cleared", b)
		}
		// The next clean hour resets the backoff.
		busyHour(t, w, acct)
		if b := readBucket(t, w, acct); b.busyClean != 1 || b.backoff != 0 {
			t.Fatalf("after a clean hour: %+v, want 1 busy, backoff 0", b)
		}
	})
	t.Run("never below 100/h", func(t *testing.T) {
		w, acct, _ := setup(t)
		throttle(t, w, acct) // 200 → 100
		w.Clock.Advance(engine.ThrottleBackoff)
		throttle(t, w, acct) // 100 → 50, floor 100
		if b := readBucket(t, w, acct); b.rate != float64(engine.PrivateReplyFloorHour) || b.backoff != 2 {
			t.Fatalf("%+v, want 100/h, backoff 2", b)
		}
	})
	// R30: calls already in flight that return a throttle after the first one
	// do not cut the ramp again.
	t.Run("two throttles in the same second cut once", func(t *testing.T) {
		w, acct, _ := setup(t)
		throttle(t, w, acct)
		throttle(t, w, acct)
		if b := readBucket(t, w, acct); b.rate != 100 || b.backoff != 1 {
			t.Fatalf("%+v, want 100/h, backoff 1", b)
		}
	})
	t.Run("no climb while the rate is held", func(t *testing.T) {
		w, acct, _ := setup(t)
		if _, err := w.Pool.Exec(w.Ctx, `UPDATE rate_buckets SET busy_clean_hours = 23, ramp_hold_until = $2
			WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, acct, w.Clock.Now().Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		busyHour(t, w, acct)
		if b := readBucket(t, w, acct); b.rate != 200 || b.busyClean != 24 {
			t.Fatalf("held: %+v, want 200/h, 24", b)
		}
	})
	t.Run("never above the ceiling, never above 750/h", func(t *testing.T) {
		w, acct, _ := setup(t)
		for _, c := range []struct{ rate, ceiling, want float64 }{{230, 260, 260}, {720, 900, 750}} {
			if _, err := w.Pool.Exec(w.Ctx, `UPDATE rate_buckets SET rate = $2, ceiling = $3, busy_clean_hours = 23
				WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, acct, c.rate, c.ceiling); err != nil {
				t.Fatal(err)
			}
			busyHour(t, w, acct)
			if b := readBucket(t, w, acct); b.rate != c.want {
				t.Fatalf("rate %v ceiling %v: got %v, want %v", c.rate, c.ceiling, b.rate, c.want)
			}
		}
	})
	t.Run("Tick counts releases and rolls the hour", func(t *testing.T) {
		w, acct, wf := setup(t)
		queueMany(t, w, acct, wf, "p", 300)
		// One tick per 18 s slot: 200 releases in the hour.
		for range 200 {
			tick(t, w)
			if _, err := w.Pool.Exec(w.Ctx, `UPDATE runs SET state = 'Done' WHERE state = 'Dispatched'`); err != nil {
				t.Fatal(err)
			}
			w.Clock.Advance(18 * time.Second)
		}
		tick(t, w) // rolls the busy hour
		if b := readBucket(t, w, acct); b.busyClean != 1 {
			t.Fatalf("after a busy hour of ticks: %+v, want busy_clean_hours 1", b)
		}
	})
}

// TestSweep_ExpiredGreetingLeavesTheDispatcher: a Queued greeting past its
// deadline is counted by the dispatcher (it takes a share of the step workers)
// until Sweep expires it; then it is not.
func TestSweep_ExpiredGreetingLeavesTheDispatcher(t *testing.T) {
	setupTwo := func(t *testing.T) (w *scenario.World, a, b int64) {
		w, a, wfA := setup(t)
		b = w.Account("other")
		wfB, _ := w.Reel(b, scenario.ReelOpts{})
		queue(t, w, a, wfA, "old", 1, func(int) time.Time { return w.Clock.Now().Add(-7 * 24 * time.Hour) })
		queueLinks(t, w, b, wfB, 300)
		w.Clock.Advance(time.Second) // next_slot = now − 1 s
		return w, a, b
	}
	t.Run("before the sweep it takes half the workers", func(t *testing.T) {
		w, _, b := setupTwo(t)
		if err := dispatch.Tick(w.Ctx, w.Pool, w.Clock, w.River, 50); err != nil {
			t.Fatal(err)
		}
		if got := dispatched(t, w, b); len(got) != 25 {
			t.Fatalf("dispatched %d, want 25 (shared with the stale greeting's account)", len(got))
		}
	})
	t.Run("after the sweep it is Expired and not counted", func(t *testing.T) {
		w, a, b := setupTwo(t)
		if err := dispatch.Sweep(w.Ctx, w.Pool, w.Clock); err != nil {
			t.Fatal(err)
		}
		var state, by string
		if err := w.Pool.QueryRow(w.Ctx, `SELECT state, expired_by FROM runs WHERE ig_account_id = $1`, a).Scan(&state, &by); err != nil {
			t.Fatal(err)
		}
		if state != "Expired" || by != "deadline" {
			t.Fatalf("stale greeting: %s/%s, want Expired/deadline", state, by)
		}
		if err := dispatch.Tick(w.Ctx, w.Pool, w.Clock, w.River, 50); err != nil {
			t.Fatal(err)
		}
		if got := dispatched(t, w, b); len(got) != 50 {
			t.Fatalf("dispatched %d, want 50 (whole share)", len(got))
		}
	})
}

// TestSweep_HoldsTheLock: a sweep does nothing while another session holds
// the sweeper lock.
func TestSweep_HoldsTheLock(t *testing.T) {
	w, acct, wf := setup(t)
	ids := queue(t, w, acct, wf, "old", 1, func(int) time.Time { return w.Clock.Now().Add(-7 * 24 * time.Hour) })
	inTx(t, w, func(tx pgx.Tx) error {
		if _, err := tx.Exec(w.Ctx, `SELECT pg_advisory_xact_lock(hashtext('sweeper'))`); err != nil {
			return err
		}
		// Sweep runs on other connections of the pool.
		if err := dispatch.Sweep(w.Ctx, w.Pool, w.Clock); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	var state string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT state FROM runs WHERE id = $1`, ids[0]).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "Queued" {
		t.Fatalf("state = %s, want Queued (lock held elsewhere)", state)
	}
}

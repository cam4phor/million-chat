package main

import (
	"context"
	"time"

	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"testing"

	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/limits"
	"github.com/million-chat/mc/internal/meta/graph"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store/storetest"
)

// TestWire: every step kind has a worker and a queue, and route, picker and
// the three periodic kinds have workers. A worker is "registered" if adding
// another for the same kind is refused.
func TestWire(t *testing.T) {
	pool := storetest.MigratedDB(t)
	cfg := config{StepWorkers: 7}
	_, workers, err := wire(pool, cfg, clock.System{}, metafake.New(), metafake.New(), nil, limits.Default().Retention)
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{"route", "picker", "dispatcher", "sweeper", "subscription", "tokens", "retention"}
	for _, s := range stepQueues {
		kinds = append(kinds, string(s))
	}
	if len(stepQueues) != 6 {
		t.Fatalf("stepQueues has %d kinds, want 6", len(stepQueues))
	}
	for k, err := range probes(workers) {
		if err == nil {
			t.Errorf("no worker registered for kind %q", k)
		}
	}
	qs := queueConfig(cfg)
	for _, k := range kinds {
		if _, ok := qs[k]; !ok {
			t.Errorf("no queue for kind %q", k)
		}
	}
	for _, s := range []model.Step{model.StepPublicReply, model.StepGreeting, model.StepDeliveryCheck,
		model.StepFollowCheck, model.StepFollowAsk, model.StepLink} {
		if qs[string(s)].MaxWorkers != 7 {
			t.Errorf("queue %s: MaxWorkers %d, want 7 (MC_STEP_WORKERS)", s, qs[string(s)].MaxWorkers)
		}
	}
}

// One probe args type per kind: registering a second worker for a kind is
// refused, which shows the first is there.
type p_route struct{}

func (p_route) Kind() string { return "route" }

type p_picker struct{}

func (p_picker) Kind() string { return "picker" }

type p_dispatcher struct{}

func (p_dispatcher) Kind() string { return "dispatcher" }

type p_sweeper struct{}

func (p_sweeper) Kind() string { return "sweeper" }

type p_subscription struct{}

func (p_subscription) Kind() string { return "subscription" }

type p_tokens struct{}

func (p_tokens) Kind() string { return "tokens" }

type p_retention struct{}

func (p_retention) Kind() string { return "retention" }

type p_public_reply struct{}

func (p_public_reply) Kind() string { return "public_reply" }

type p_greeting struct{}

func (p_greeting) Kind() string { return "greeting" }

type p_delivery_check struct{}

func (p_delivery_check) Kind() string { return "delivery_check" }

type p_follow_check struct{}

func (p_follow_check) Kind() string { return "follow_check" }

type p_follow_ask struct{}

func (p_follow_ask) Kind() string { return "follow_ask" }

type p_link struct{}

func (p_link) Kind() string { return "link" }

type probe[T river.JobArgs] struct{ river.WorkerDefaults[T] }

func (probe[T]) Work(context.Context, *river.Job[T]) error { return nil }

func probes(w *river.Workers) map[string]error {
	return map[string]error{
		"route":          river.AddWorkerSafely[p_route](w, probe[p_route]{}),
		"picker":         river.AddWorkerSafely[p_picker](w, probe[p_picker]{}),
		"dispatcher":     river.AddWorkerSafely[p_dispatcher](w, probe[p_dispatcher]{}),
		"sweeper":        river.AddWorkerSafely[p_sweeper](w, probe[p_sweeper]{}),
		"subscription":   river.AddWorkerSafely[p_subscription](w, probe[p_subscription]{}),
		"tokens":         river.AddWorkerSafely[p_tokens](w, probe[p_tokens]{}),
		"retention":      river.AddWorkerSafely[p_retention](w, probe[p_retention]{}),
		"public_reply":   river.AddWorkerSafely[p_public_reply](w, probe[p_public_reply]{}),
		"greeting":       river.AddWorkerSafely[p_greeting](w, probe[p_greeting]{}),
		"delivery_check": river.AddWorkerSafely[p_delivery_check](w, probe[p_delivery_check]{}),
		"follow_check":   river.AddWorkerSafely[p_follow_check](w, probe[p_follow_check]{}),
		"follow_ask":     river.AddWorkerSafely[p_follow_ask](w, probe[p_follow_ask]{}),
		"link":           river.AddWorkerSafely[p_link](w, probe[p_link]{}),
	}
}

// A periodic job is not inserted again while one of its kind waits or runs.
func TestPeriodicJobsAreUnique(t *testing.T) {
	pool := storetest.MigratedDB(t)
	riv, _, err := wire(pool, config{StepWorkers: 1}, clock.System{}, metafake.New(), metafake.New(), nil, limits.Default().Retention)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []river.JobArgs{dispatcherArgs{}, sweeperArgs{}, subscriptionArgs{}, tokensArgs{}, retentionArgs{}} {
		first, err := riv.Insert(t.Context(), args, nil)
		if err != nil {
			t.Fatalf("%s: first insert: %v", args.Kind(), err)
		}
		second, err := riv.Insert(t.Context(), args, nil)
		if err != nil {
			t.Fatalf("%s: second insert: %v", args.Kind(), err)
		}
		if first.UniqueSkippedAsDuplicate || !second.UniqueSkippedAsDuplicate {
			t.Errorf("%s: skipped first=%v second=%v, want false, true", args.Kind(), first.UniqueSkippedAsDuplicate, second.UniqueSkippedAsDuplicate)
		}
	}
}

type blockArgs struct{}

func (blockArgs) Kind() string { return "block" }

type blockWorker struct {
	river.WorkerDefaults[blockArgs]
	started chan struct{}
	release chan struct{}
	ctxErr  chan error
}

func (w blockWorker) Work(ctx context.Context, _ *river.Job[blockArgs]) error {
	close(w.started)
	<-w.release
	w.ctxErr <- ctx.Err()
	return nil
}

// Cancelling the signal context must not cancel a running job: the soft stop
// lets it finish.
func TestStartRiver_SignalDoesNotCancelRunningJob(t *testing.T) {
	pool := storetest.MigratedDB(t)
	w := blockWorker{started: make(chan struct{}), release: make(chan struct{}), ctxErr: make(chan error, 1)}
	workers := river.NewWorkers()
	river.AddWorker(workers, w)
	riv, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues: map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}}, Workers: workers,
	})
	if err != nil {
		t.Fatal(err)
	}
	signalCtx, signal := context.WithCancel(t.Context())
	if err := startRiver(signalCtx, riv); err != nil {
		t.Fatal(err)
	}
	if _, err := riv.Insert(t.Context(), blockArgs{}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.started:
	case <-time.After(10 * time.Second):
		t.Fatal("job never started")
	}
	signal() // SIGTERM arrives
	time.Sleep(300 * time.Millisecond)
	close(w.release)
	select {
	case err := <-w.ctxErr:
		if err != nil {
			t.Fatalf("running job's context was cancelled by the signal: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("job never finished")
	}
	stop, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := riv.Stop(stop); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// dbTokens hands the graph client the account's ig_user_id and its decrypted
// token, read with the clock's time.
func TestDBTokens(t *testing.T) {
	pool := storetest.MigratedDB(t)
	ctx := context.Background()
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	var acct int64
	if err := pool.QueryRow(ctx, `WITH u AS (INSERT INTO users (email) VALUES ('t@example.test') RETURNING id),
		w AS (INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id)
		INSERT INTO ig_accounts (workspace_id, ig_user_id, token_enc, token_expires_at)
		SELECT id, '17841', $1, $2 FROM w RETURNING id`, box.Seal([]byte("TOK-1")), testNow.Add(time.Hour)).Scan(&acct); err != nil {
		t.Fatal(err)
	}
	ts := dbTokens{pool: pool, box: box, clk: clock.System{}}
	cr, err := ts.Token(ctx, acct)
	if err != nil || cr != (graph.Cred{IGUserID: "17841", Token: "TOK-1"}) {
		t.Fatalf("Token = %+v, %v", cr, err)
	}
	if _, err := ts.Token(ctx, acct+999); err == nil {
		t.Fatal("unknown account: want an error")
	}

	// A Facebook Login account: the Page token, Graph host and Page come along.
	if _, err := pool.Exec(ctx, `UPDATE ig_accounts SET login_kind = 'facebook', page_id = 'PG1' WHERE id = $1`, acct); err != nil {
		t.Fatal(err)
	}
	cr, err = ts.Token(ctx, acct)
	if err != nil || cr != (graph.Cred{IGUserID: "17841", Token: "TOK-1", Facebook: true, PageID: "PG1"}) {
		t.Fatalf("facebook Token = %+v, %v", cr, err)
	}
}

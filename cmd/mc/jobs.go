package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/dispatch"
	"github.com/million-chat/mc/internal/meta"
)

// The three periodic jobs (design §6, §8.5, §8.6, §8.8). Each worker calls
// the dispatch function, which takes its own advisory lock (§5.3), so with N
// replicas only one does the work and the others return at once.
// MaxAttempts is 1: the next period is the retry.

type dispatcherArgs struct{}

func (dispatcherArgs) Kind() string { return "dispatcher" }
func (dispatcherArgs) InsertOpts() river.InsertOpts {
	return periodicOpts("dispatcher")
}

type sweeperArgs struct{}

func (sweeperArgs) Kind() string { return "sweeper" }
func (sweeperArgs) InsertOpts() river.InsertOpts {
	return periodicOpts("sweeper")
}

type subscriptionArgs struct{}

func (subscriptionArgs) Kind() string { return "subscription" }
func (subscriptionArgs) InsertOpts() river.InsertOpts {
	return periodicOpts("subscription")
}

// The river client the dispatch functions insert jobs through is the one
// running these workers; it is set after the client is built.
type periodicDeps struct {
	pool        *pgxpool.Pool
	clk         clock.Clock
	meta        meta.Meta
	stepWorkers int
	riv         func() *river.Client[pgx.Tx]
}

type dispatcherWorker struct {
	river.WorkerDefaults[dispatcherArgs]
	d *periodicDeps
}

func (w dispatcherWorker) Work(ctx context.Context, _ *river.Job[dispatcherArgs]) error {
	return dispatch.Dispatch(ctx, w.d.pool, w.d.clk, w.d.riv(), w.d.stepWorkers)
}

func (dispatcherWorker) Timeout(*river.Job[dispatcherArgs]) time.Duration { return 30 * time.Second }

type sweeperWorker struct {
	river.WorkerDefaults[sweeperArgs]
	d *periodicDeps
}

func (w sweeperWorker) Work(ctx context.Context, _ *river.Job[sweeperArgs]) error {
	return dispatch.Sweep(ctx, w.d.pool, w.d.clk)
}

func (sweeperWorker) Timeout(*river.Job[sweeperArgs]) time.Duration { return 5 * time.Minute }

type subscriptionWorker struct {
	river.WorkerDefaults[subscriptionArgs]
	d *periodicDeps
}

func (w subscriptionWorker) Work(ctx context.Context, _ *river.Job[subscriptionArgs]) error {
	return dispatch.CheckSubscriptions(ctx, w.d.pool, w.d.clk, w.d.meta, w.d.riv())
}

func (subscriptionWorker) Timeout(*river.Job[subscriptionArgs]) time.Duration {
	return 30 * time.Minute
}

func periodicJobs() []*river.PeriodicJob {
	every := func(d time.Duration, args river.JobArgs) *river.PeriodicJob {
		return river.NewPeriodicJob(river.PeriodicInterval(d),
			func() (river.JobArgs, *river.InsertOpts) { return args, nil },
			&river.PeriodicJobOpts{RunOnStart: true})
	}
	return []*river.PeriodicJob{
		every(time.Second, dispatcherArgs{}),
		every(time.Minute, sweeperArgs{}),
		every(time.Hour, subscriptionArgs{}),
	}
}

// periodicOpts: one attempt, and no new job while one of the kind is waiting
// or running, so a slow tick cannot pile up a backlog of ticks.
func periodicOpts(queue string) river.InsertOpts {
	return river.InsertOpts{Queue: queue, MaxAttempts: 1, UniqueOpts: river.UniqueOpts{
		ByArgs: true,
		ByState: []rivertype.JobState{rivertype.JobStatePending, rivertype.JobStateAvailable, rivertype.JobStateRunning,
			rivertype.JobStateScheduled, rivertype.JobStateRetryable},
	}}
}

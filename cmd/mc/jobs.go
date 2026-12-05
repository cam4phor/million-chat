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
	"github.com/million-chat/mc/internal/limits"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/observe"
	"github.com/million-chat/mc/internal/retention"
	"github.com/million-chat/mc/internal/secret"
)

// The five periodic jobs (design §4.2, §6, §8.5, §8.6, §8.8, §9.5). Each worker calls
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

type tokensArgs struct{}

func (tokensArgs) Kind() string { return "tokens" }
func (tokensArgs) InsertOpts() river.InsertOpts {
	return periodicOpts("tokens")
}

type retentionArgs struct{}

func (retentionArgs) Kind() string { return "retention" }
func (retentionArgs) InsertOpts() river.InsertOpts {
	return periodicOpts("retention")
}

// The river client the dispatch functions insert jobs through is the one
// running these workers; it is set after the client is built.
type periodicDeps struct {
	pool        *pgxpool.Pool
	clk         clock.Clock
	meta        meta.Meta
	accounts    meta.Accounts
	box         *secret.Box
	retention   limits.Retention
	stepWorkers int
	metrics     *observe.Metrics // optional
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
	return dispatch.CheckSubscriptions(ctx, w.d.pool, w.d.clk, resubscribeCounter{Meta: w.d.meta, m: w.d.metrics}, w.d.riv())
}

func (subscriptionWorker) Timeout(*river.Job[subscriptionArgs]) time.Duration {
	return 30 * time.Minute
}

type tokensWorker struct {
	river.WorkerDefaults[tokensArgs]
	d *periodicDeps
}

func (w tokensWorker) Work(ctx context.Context, _ *river.Job[tokensArgs]) error {
	return dispatch.RefreshTokens(ctx, w.d.pool, w.d.clk, w.d.accounts, w.d.box)
}

func (tokensWorker) Timeout(*river.Job[tokensArgs]) time.Duration { return 30 * time.Minute }

// retentionWorker holds a session lock (no Meta call, so it could be
// transaction-level too) while retention.Run works in batches, each its own
// transaction.
type retentionWorker struct {
	river.WorkerDefaults[retentionArgs]
	d *periodicDeps
}

func (w retentionWorker) Work(ctx context.Context, _ *river.Job[retentionArgs]) error {
	_, err := dispatch.WithSessionLock(ctx, w.d.pool, dispatch.LockRetention, func(ctx context.Context) error {
		_, err := retention.Run(ctx, w.d.pool, w.d.clk, w.d.retention)
		return err
	})
	return err
}

func (retentionWorker) Timeout(*river.Job[retentionArgs]) time.Duration { return 30 * time.Minute }

func periodicJobs() []*river.PeriodicJob {
	every := func(d time.Duration, args river.JobArgs) *river.PeriodicJob {
		return river.NewPeriodicJob(river.PeriodicInterval(d),
			func() (river.JobArgs, *river.InsertOpts) { return args, nil },
			&river.PeriodicJobOpts{RunOnStart: true})
	}
	return []*river.PeriodicJob{
		every(time.Second, dispatcherArgs{}),
		every(time.Minute, sweeperArgs{}),
		every(30*time.Minute, subscriptionArgs{}), // also reconciles missed comments

		every(6*time.Hour, tokensArgs{}),
		every(time.Hour, retentionArgs{}),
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

// resubscribeCounter counts Subscribe calls that succeed. Only the hourly
// subscription check uses it, and it calls Subscribe only when Meta reports
// the app dropped, so each count is a resubscribe.
type resubscribeCounter struct {
	meta.Meta
	m *observe.Metrics
}

func (r resubscribeCounter) Subscribe(ctx context.Context, acct int64) error {
	err := r.Meta.Subscribe(ctx, acct)
	if err == nil {
		r.m.Resubscribed()
	}
	return err
}

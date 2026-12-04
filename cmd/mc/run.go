package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/million-chat/mc/internal/actions"
	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/limits"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/graph"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/router"
	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store"
)

// stepQueues is one River queue per step kind (R3).
var stepQueues = []model.Step{
	model.StepPublicReply, model.StepGreeting, model.StepDeliveryCheck,
	model.StepFollowCheck, model.StepFollowAsk, model.StepLink,
}

// queueConfig is the queue per job kind: route, picker, the three periodic
// kinds, and one per step kind with MC_STEP_WORKERS workers.
func queueConfig(cfg config) map[string]river.QueueConfig {
	queues := map[string]river.QueueConfig{
		"route":        {MaxWorkers: 10},
		"picker":       {MaxWorkers: 5},
		"dispatcher":   {MaxWorkers: 1},
		"sweeper":      {MaxWorkers: 1},
		"subscription": {MaxWorkers: 1},
	}
	for _, s := range stepQueues {
		queues[string(s)] = river.QueueConfig{MaxWorkers: cfg.StepWorkers}
	}
	return queues
}

// wire builds the River client with its workers and queues. The route
// worker needs the client, so it is registered after it. The Workers value
// is returned so a test can check what is registered.
func wire(pool *pgxpool.Pool, cfg config, clk clock.Clock, m meta.Meta) (*river.Client[pgx.Tx], *river.Workers, error) {
	deps := &periodicDeps{pool: pool, clk: clk, meta: m, stepWorkers: cfg.StepWorkers}

	workers := river.NewWorkers()
	engine.AddStepWorkers(workers, pool, clk, func(s model.Step) engine.Action { return actions.New(m).ForStep(s) })
	river.AddWorker(workers, actions.NewPickerWorker(pool, m, clk))
	river.AddWorker(workers, dispatcherWorker{d: deps})
	river.AddWorker(workers, sweeperWorker{d: deps})
	river.AddWorker(workers, subscriptionWorker{d: deps})

	riv, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:       queueConfig(cfg),
		Workers:      workers,
		PeriodicJobs: periodicJobs(),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("river client: %w", err)
	}
	deps.riv = func() *river.Client[pgx.Tx] { return riv }
	if err := river.AddWorkerSafely(workers, router.NewRouteWorker(pool, clk, riv)); err != nil {
		return nil, nil, fmt.Errorf("register route worker: %w", err)
	}
	return riv, workers, nil
}

// run is `mc run`: ingest and worker in one process (design §6). It returns
// when ctx is cancelled (SIGINT or SIGTERM) after a graceful stop.
//
// Shutdown order: /healthz turns 503 (a load balancer stops sending), the
// HTTP server drains (no webhook can insert on a stopped client), River stops
// softly (running jobs finish) and is cancelled if that takes too long, then
// the pool closes.
func run(ctx context.Context, cfg config) error {
	lim := limits.Default()
	if cfg.LimitsFile != "" {
		var err error
		if lim, err = limits.Load(cfg.LimitsFile); err != nil {
			return err
		}
	}
	limits.Apply(lim)

	pool, err := store.OpenSized(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()

	clk := clock.System{}
	box, err := secret.NewBox(cfg.TokenKey)
	if err != nil {
		return fmt.Errorf("token key: %w", err)
	}
	gc := graph.New(graph.Config{
		GraphBase: cfg.GraphBase, Version: cfg.GraphVersion,
		AppID: cfg.AppID, AppSecret: cfg.AppSecret, OAuthURL: cfg.IGOAuthURL, TokenURL: cfg.IGTokenURL,
		Now: clk.Now,
	}, dbTokens{pool: pool, box: box, clk: clk}, graph.NopObserver{}) // Task 14 swaps in the metrics observer
	// gc is also the meta.Accounts the connect routes will use (Task 6).
	var _ meta.Accounts = gc
	riv, _, err := wire(pool, cfg, clk, gc)
	if err != nil {
		return err
	}

	var draining atomic.Bool
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", healthz(pool, &draining))
	mux.Handle("/webhook", ingest.NewHandler(ingest.Config{AppSecret: []byte(cfg.AppSecret), VerifyToken: cfg.VerifyToken}, pool, clk, riv))
	srv := &http.Server{Addr: cfg.Addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	if err := startRiver(ctx, riv); err != nil {
		return fmt.Errorf("start river: %w", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("mc run: started", "addr", cfg.Addr, "step_workers", cfg.StepWorkers, "db_max_conns", cfg.DBMaxConns)

	var runErr error
	select {
	case <-ctx.Done():
		slog.Info("mc run: shutting down")
	case runErr = <-serveErr:
	}

	draining.Store(true)
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(stopCtx); err != nil {
		runErr = errors.Join(runErr, err)
	}
	riverCtx, cancelRiver := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelRiver()
	if err := riv.Stop(riverCtx); err != nil {
		slog.Error("mc run: river soft stop timed out, cancelling jobs", "err", err)
		cancelCtx, cancelCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelCancel()
		if err := riv.StopAndCancel(cancelCtx); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}
	return runErr
}

// startRiver starts the client on a context that survives ctx's
// cancellation: River cancels running jobs when the context given to Start
// is cancelled, which would make the soft stop in run a hard stop. The
// client is stopped only through Stop and StopAndCancel.
func startRiver(ctx context.Context, riv *river.Client[pgx.Tx]) error {
	return riv.Start(context.WithoutCancel(ctx))
}

// healthz answers 200 when the pool pings, 503 otherwise or while draining.
func healthz(pool *pgxpool.Pool, draining *atomic.Bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if draining.Load() {
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
}

// signalContext is cancelled by SIGINT or SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// dbTokens is the graph client's TokenSource: the account's ig_user_id and its
// decrypted token, read from the database on every call.
type dbTokens struct {
	pool *pgxpool.Pool
	box  *secret.Box
	clk  clock.Clock
}

func (d dbTokens) Token(ctx context.Context, acct int64) (string, string, error) {
	var igUserID string
	if err := d.pool.QueryRow(ctx, `SELECT ig_user_id FROM ig_accounts WHERE id = $1`, acct).Scan(&igUserID); err != nil {
		return "", "", fmt.Errorf("load account %d: %w", acct, err)
	}
	token, _, err := store.LoadToken(ctx, d.pool, d.box, acct, d.clk.Now())
	if err != nil {
		return "", "", err
	}
	return igUserID, token, nil
}

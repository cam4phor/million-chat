package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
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
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/router"
	"github.com/million-chat/mc/internal/store"
)

// stepQueues is one River queue per step kind (R3).
var stepQueues = []model.Step{
	model.StepPublicReply, model.StepGreeting, model.StepDeliveryCheck,
	model.StepFollowCheck, model.StepFollowAsk, model.StepLink,
}

// run is `mc run`: ingest and worker in one process (design §6). It returns
// when ctx is cancelled (SIGINT or SIGTERM) after a graceful stop.
func run(ctx context.Context, cfg config) error {
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	clk := clock.System{}
	m := stubMeta{}
	deps := &periodicDeps{pool: pool, clk: clk, meta: m, stepWorkers: cfg.StepWorkers}

	workers := river.NewWorkers()
	engine.AddStepWorkers(workers, pool, clk, func(s model.Step) engine.Action { return actions.New(m).ForStep(s) })
	river.AddWorker(workers, actions.NewPickerWorker(pool, m, clk))
	river.AddWorker(workers, dispatcherWorker{d: deps})
	river.AddWorker(workers, sweeperWorker{d: deps})
	river.AddWorker(workers, subscriptionWorker{d: deps})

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
	riv, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:       queues,
		Workers:      workers,
		PeriodicJobs: periodicJobs(),
	})
	if err != nil {
		return fmt.Errorf("river client: %w", err)
	}
	deps.riv = func() *river.Client[pgx.Tx] { return riv }
	// The route worker inserts picker jobs through the client; it must be
	// registered after the client exists.
	if err := river.AddWorkerSafely(workers, router.NewRouteWorker(pool, clk, riv)); err != nil {
		return fmt.Errorf("register route worker: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", healthz(pool))
	mux.Handle("/webhook", ingest.NewHandler(ingest.Config{AppSecret: []byte(cfg.AppSecret), VerifyToken: cfg.VerifyToken}, pool, clk, riv))
	srv := &http.Server{Addr: cfg.Addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	if err := riv.Start(ctx); err != nil {
		return fmt.Errorf("start river: %w", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("mc run: started", "addr", cfg.Addr, "step_workers", cfg.StepWorkers)

	var runErr error
	select {
	case <-ctx.Done():
		slog.Info("mc run: shutting down")
	case runErr = <-serveErr:
	}

	// River first (soft stop: running jobs finish), then HTTP.
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := riv.Stop(stopCtx); err != nil {
		slog.Error("mc run: river stop", "err", err)
		runErr = errors.Join(runErr, err)
	}
	if err := srv.Shutdown(stopCtx); err != nil {
		runErr = errors.Join(runErr, err)
	}
	return runErr
}

// healthz answers 200 when the pool pings, 503 otherwise.
func healthz(pool *pgxpool.Pool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

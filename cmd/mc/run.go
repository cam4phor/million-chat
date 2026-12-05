package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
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
	"github.com/million-chat/mc/internal/limits"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/graph"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/observe"
	"github.com/million-chat/mc/internal/router"
	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/web"
)

// gaugeInterval is how often the state gauges are refreshed.
const gaugeInterval = 30 * time.Second

// riverJobRetention is how long River keeps a finished job (design §4.2).
const riverJobRetention = 24 * time.Hour

// stepQueues is one River queue per step kind (R3).
var stepQueues = []model.Step{
	model.StepPublicReply, model.StepGreeting, model.StepDeliveryCheck,
	model.StepFollowCheck, model.StepFollowAsk, model.StepLink,
}

// queueConfig is the queue per job kind: route, picker, the five periodic
// kinds, and one per step kind with MC_STEP_WORKERS workers.
func queueConfig(cfg config) map[string]river.QueueConfig {
	queues := map[string]river.QueueConfig{
		"route":        {MaxWorkers: 10},
		"picker":       {MaxWorkers: 5},
		"dispatcher":   {MaxWorkers: 1},
		"sweeper":      {MaxWorkers: 1},
		"subscription": {MaxWorkers: 1},
		"tokens":       {MaxWorkers: 1},
		"retention":    {MaxWorkers: 1},
	}
	for _, s := range stepQueues {
		queues[string(s)] = river.QueueConfig{MaxWorkers: cfg.StepWorkers}
	}
	return queues
}

// wire builds the River client with its workers and queues. The route
// worker needs the client, so it is registered after it. The Workers value
// is returned so a test can check what is registered.
func wire(pool *pgxpool.Pool, cfg config, clk clock.Clock, m meta.Meta, acc meta.Accounts, box *secret.Box, ret limits.Retention, mx ...*observe.Metrics) (*river.Client[pgx.Tx], *river.Workers, error) {
	var metrics *observe.Metrics // optional: the variadic keeps existing callers unchanged
	if len(mx) > 0 {
		metrics = mx[0]
	}
	deps := &periodicDeps{pool: pool, clk: clk, meta: m, accounts: acc, box: box, retention: ret, stepWorkers: cfg.StepWorkers, metrics: metrics}

	workers := river.NewWorkers()
	engine.AddStepWorkers(workers, pool, clk, func(s model.Step) engine.Action { return actions.New(m).ForStep(s) },
		engine.WithObserver(metrics))
	river.AddWorker(workers, actions.NewPickerWorker(pool, m, clk))
	river.AddWorker(workers, dispatcherWorker{d: deps})
	river.AddWorker(workers, sweeperWorker{d: deps})
	river.AddWorker(workers, subscriptionWorker{d: deps})
	river.AddWorker(workers, tokensWorker{d: deps})
	river.AddWorker(workers, retentionWorker{d: deps})

	riv, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:       queueConfig(cfg),
		Workers:      workers,
		PeriodicJobs: periodicJobs(),
		// The river_job table is cleaned by River itself (design §4.2).
		CompletedJobRetentionPeriod: riverJobRetention,
		CancelledJobRetentionPeriod: riverJobRetention,
		DiscardedJobRetentionPeriod: riverJobRetention,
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

// run is `mc run`: ingest and worker in one process (design §6). It binds
// the public (MC_ADDR) and admin (MC_ADMIN_ADDR) listeners and hands them to
// runWith.
func run(ctx context.Context, cfg config) error {
	publicLn, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen MC_ADDR: %w", err)
	}
	adminLn, err := net.Listen("tcp", cfg.AdminAddr)
	if err != nil {
		publicLn.Close()
		return fmt.Errorf("listen MC_ADMIN_ADDR: %w", err)
	}
	return runWith(ctx, cfg, publicLn, adminLn, runOpts{})
}

// runOpts are what a test may swap in; the zero value is production.
type runOpts struct {
	Clock clock.Clock // nil: the system clock
}

// webConfig is the web layer's share of cfg. Cookies are Secure when the
// admin UI is reached over https.
func webConfig(cfg config) web.Config {
	return web.Config{
		AppSecret: cfg.AppSecret, VerifyToken: cfg.VerifyToken,
		AdminURL: cfg.AdminURL, PublicURL: cfg.PublicURL,
		Secure: strings.HasPrefix(cfg.AdminURL, "https://"),
	}
}

// runWith serves on the given listeners until ctx is cancelled (SIGINT or
// SIGTERM), then stops gracefully. It owns and closes both listeners.
//
// Shutdown order: /healthz turns 503 on both listeners (a load balancer
// stops sending), both HTTP servers drain (no webhook can insert on a stopped
// client), River stops softly (running jobs finish) and is cancelled if that
// takes too long, then the pool closes.
func runWith(ctx context.Context, cfg config, publicLn, adminLn net.Listener, opts runOpts) error {
	defer publicLn.Close()
	defer adminLn.Close()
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
	if err := store.SyncBucketRates(ctx, pool); err != nil { // a changed limits file reaches connected accounts
		return err
	}

	var clk clock.Clock = clock.System{}
	if opts.Clock != nil {
		clk = opts.Clock
	}
	box, err := secret.NewBox(cfg.TokenKey)
	if err != nil {
		return fmt.Errorf("token key: %w", err)
	}
	metrics := observe.New()
	gc := graph.New(graphConfig(cfg, clk), dbTokens{pool: pool, box: box, clk: clk}, metrics) // a nil-safe *observe.Metrics
	riv, _, err := wire(pool, cfg, clk, gc, gc, box, lim.Retention, metrics)
	if err != nil {
		return err
	}

	var draining atomic.Bool
	deps := web.Deps{Pool: pool, Clock: clk, River: riv, Meta: gc, Accounts: gc, Pages: gc, Box: box, Cfg: webConfig(cfg), Draining: &draining, Metrics: metrics}
	servers := []*http.Server{
		{Handler: web.PublicHandler(deps), ReadHeaderTimeout: 10 * time.Second},
		{Handler: web.AdminHandler(deps), ReadHeaderTimeout: 10 * time.Second},
	}
	listeners := []net.Listener{publicLn, adminLn}

	if err := startRiver(ctx, riv); err != nil {
		return fmt.Errorf("start river: %w", err)
	}
	// State gauges come from Postgres every 30 s, one short query at a time.
	gaugeCtx, stopGauges := context.WithCancel(context.WithoutCancel(ctx))
	gaugesDone := make(chan struct{})
	go func() { defer close(gaugesDone); metrics.RunGauges(gaugeCtx, pool, clk.Now, gaugeInterval) }()
	defer func() { stopGauges(); <-gaugesDone }()
	serveErr := make(chan error, len(servers))
	for i, srv := range servers {
		go func() { serveErr <- srv.Serve(listeners[i]) }()
	}
	slog.Info("mc run: started", "public_addr", publicLn.Addr().String(), "admin_addr", adminLn.Addr().String(),
		"step_workers", cfg.StepWorkers, "db_max_conns", cfg.DBMaxConns)

	var runErr error
	select {
	case <-ctx.Done():
		slog.Info("mc run: shutting down")
	case runErr = <-serveErr:
	}

	draining.Store(true)
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	shutdownErrs := make([]error, len(servers))
	for i, srv := range servers {
		wg.Go(func() { shutdownErrs[i] = srv.Shutdown(stopCtx) })
	}
	wg.Wait()
	runErr = errors.Join(append([]error{runErr}, shutdownErrs...)...)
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

// signalContext is cancelled by SIGINT or SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// dbTokens is the graph client's TokenSource: the account's ig_user_id, login
// kind, Page and decrypted token, read from the database on every call.
type dbTokens struct {
	pool *pgxpool.Pool
	box  *secret.Box
	clk  clock.Clock
}

func (d dbTokens) Token(ctx context.Context, acct int64) (graph.Cred, error) {
	var cr graph.Cred
	var kind string
	if err := d.pool.QueryRow(ctx, `SELECT ig_user_id, login_kind, COALESCE(page_id, '') FROM ig_accounts WHERE id = $1`, acct).
		Scan(&cr.IGUserID, &kind, &cr.PageID); err != nil {
		return graph.Cred{}, fmt.Errorf("load account %d: %w", acct, err)
	}
	token, _, err := store.LoadToken(ctx, d.pool, d.box, acct, d.clk.Now())
	if err != nil {
		return graph.Cred{}, err
	}
	cr.Token, cr.Facebook = token, kind == "facebook"
	return cr, nil
}

// PageToken is the account's linked Facebook Page and its token, or
// store.ErrNoPageToken.
func (d dbTokens) PageToken(ctx context.Context, acct int64) (string, string, error) {
	return store.LoadPageToken(ctx, d.pool, d.box, acct)
}

// DropPageToken unlinks the account's Page.
func (d dbTokens) DropPageToken(ctx context.Context, acct int64) error {
	return store.ClearPageToken(ctx, d.pool, acct)
}

// graphConfig is the Graph client's settings from the run config.
func graphConfig(cfg config, clk clock.Clock) graph.Config {
	return graph.Config{
		GraphBase: cfg.GraphBase, Version: cfg.GraphVersion,
		AppID: cfg.AppID, AppSecret: cfg.AppSecret, OAuthURL: cfg.IGOAuthURL, TokenURL: cfg.IGTokenURL,
		FBGraphBase: cfg.FBGraphBase, FBOAuthURL: cfg.FBOAuthURL, FBConfigID: cfg.FBConfigID,
		Now: clk.Now,
	}
}

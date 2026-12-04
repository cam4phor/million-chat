package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/dispatch"
	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/graph"
	"github.com/million-chat/mc/internal/secret"
)

// Operator commands (design §8.8, §9.2): `mc resubscribe`,
// `mc replay-dead-letters [--dry-run]` and `mc healthcheck`.

// messagingMaxAge: a dead-lettered messaging entry older than this is not
// replayed, because the 24 h reply window it opened has long closed (§8.8).
const messagingMaxAge = 48 * time.Hour

// healthTimeout bounds `mc healthcheck`.
const healthTimeout = 2 * time.Second

// insertOnly is a River client that can insert jobs but runs none: the
// operator commands queue route jobs for the running `mc run` to work.
func insertOnly(pool *pgxpool.Pool) (*river.Client[pgx.Tx], error) {
	return river.NewClient(riverpgxv5.New(pool), &river.Config{})
}

// resubscribe is `mc resubscribe`: the hourly subscription check, once, now.
func resubscribe(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, m meta.Meta, riv *river.Client[pgx.Tx], out io.Writer) error {
	if err := dispatch.CheckSubscriptions(ctx, pool, clk, m, riv); err != nil {
		return err
	}
	fmt.Fprintln(out, "subscription check done")
	return nil
}

// runResubscribe opens the Graph client the way `mc run` does and runs resubscribe.
func runResubscribe(ctx context.Context, pool *pgxpool.Pool, cfg config, out io.Writer) error {
	box, err := secret.NewBox(cfg.TokenKey)
	if err != nil {
		return fmt.Errorf("token key: %w", err)
	}
	clk := clock.System{}
	gc := graph.New(graph.Config{
		GraphBase: cfg.GraphBase, Version: cfg.GraphVersion,
		AppID: cfg.AppID, AppSecret: cfg.AppSecret, OAuthURL: cfg.IGOAuthURL, TokenURL: cfg.IGTokenURL,
		Now: clk.Now,
	}, dbTokens{pool: pool, box: box, clk: clk}, nil)
	riv, err := insertOnly(pool)
	if err != nil {
		return err
	}
	return resubscribe(ctx, pool, clk, gc, riv, out)
}

type deadLetter struct {
	id         int64
	payload    json.RawMessage
	receivedAt time.Time
}

// replayDeadLetters is `mc replay-dead-letters [--dry-run]`. Each dead letter
// goes back through T1's per-entry path in its own transaction; one that is
// stored is deleted. A messaging entry received 48 h ago or more is skipped
// and kept, and so is a payload that is not an entry (an unparseable body).
// An entry that fails again is kept. With dryRun the same path runs and each
// transaction is rolled back, so nothing changes. It prints the counts.
func replayDeadLetters(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, riv *river.Client[pgx.Tx], dryRun bool, out io.Writer) error {
	rows, err := pool.Query(ctx, `SELECT id, payload, received_at FROM dead_letters ORDER BY id`)
	if err != nil {
		return err
	}
	letters, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (deadLetter, error) {
		var d deadLetter
		return d, r.Scan(&d.id, &d.payload, &d.receivedAt)
	})
	if err != nil {
		return err
	}
	now := clk.Now()
	var replayed, skipped, failed int
	for _, d := range letters {
		if !replayable(d, now) {
			skipped++
			continue
		}
		if err := replayOne(ctx, pool, riv, d, now, dryRun); err != nil {
			fmt.Fprintf(out, "dead letter %d: %v\n", d.id, err)
			failed++
			continue
		}
		replayed++
	}
	prefix := ""
	if dryRun {
		prefix = "dry run: "
	}
	fmt.Fprintf(out, "%sreplayed %d, skipped %d, failed %d\n", prefix, replayed, skipped, failed)
	if failed > 0 {
		return fmt.Errorf("%d dead letter(s) failed", failed)
	}
	return nil
}

// replayable reports whether d is an entry object and, if it holds
// messaging items, is under messagingMaxAge old.
func replayable(d deadLetter, now time.Time) bool {
	var e struct {
		Messaging []json.RawMessage `json:"messaging"`
	}
	if json.Unmarshal(d.payload, &e) != nil {
		return false // a JSON string (a whole unparseable body) or another non-entry
	}
	return len(e.Messaging) == 0 || now.Sub(d.receivedAt) < messagingMaxAge
}

func replayOne(ctx context.Context, pool *pgxpool.Pool, riv *river.Client[pgx.Tx], d deadLetter, now time.Time, dryRun bool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := ingest.StoreEntry(ctx, tx, riv, d.payload, now); err != nil {
		return err
	}
	if dryRun {
		return nil // the deferred rollback undoes it
	}
	if _, err := tx.Exec(ctx, `DELETE FROM dead_letters WHERE id = $1`, d.id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// healthURL is the admin listener's base URL as seen from inside the
// container: MC_ADMIN_ADDR's port on 127.0.0.1 (8081 when unset).
func healthURL(adminAddr string) string {
	port := "8081"
	if _, p, err := net.SplitHostPort(adminAddr); err == nil && p != "" {
		port = p
	}
	return "http://127.0.0.1:" + port
}

// healthcheck is `mc healthcheck`: nil on a 200 from base/healthz within
// timeout. A distroless image has no curl, so the compose healthcheck uses it.
func healthcheck(base string, timeout time.Duration) error {
	c := &http.Client{Timeout: timeout}
	resp, err := c.Get(base + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("healthz answered " + resp.Status)
	}
	return nil
}

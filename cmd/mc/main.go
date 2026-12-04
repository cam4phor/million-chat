// Command mc runs the comment-to-DM engine.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/observe"
	"github.com/million-chat/mc/internal/store"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: mc migrate | mc run | mc admin set-password --email E")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "migrate":
		if err := migrate(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, "mc migrate:", err)
			os.Exit(1)
		}
	case "run":
		cfg, err := loadConfig(os.Getenv)
		if err != nil {
			fmt.Fprintln(os.Stderr, "mc run:", err)
			os.Exit(1)
		}
		slog.SetDefault(observe.NewLogger(os.Stderr))
		ctx, stop := signalContext()
		defer stop()
		if err := run(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "mc run:", err)
			os.Exit(1)
		}
	case "admin":
		if err := withDB(context.Background(), func(ctx context.Context, pool *pgxpool.Pool) error {
			return admin(ctx, pool, os.Args[2:], os.Stdin)
		}); err != nil {
			fmt.Fprintln(os.Stderr, "mc admin:", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

func migrate(ctx context.Context) error {
	return withDB(ctx, store.Migrate)
}

// withDB runs fn on a pool opened from DATABASE_URL, the only setting
// `mc migrate` and `mc admin` need.
func withDB(ctx context.Context, fn func(context.Context, *pgxpool.Pool) error) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return fmt.Errorf("DATABASE_URL is not set")
	}
	pool, err := store.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	return fn(ctx, pool)
}

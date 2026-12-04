// Command mc runs the comment-to-DM engine.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/million-chat/mc/internal/store"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: mc migrate | mc run")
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
		ctx, stop := signalContext()
		defer stop()
		if err := run(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "mc run:", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

func migrate(ctx context.Context) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return fmt.Errorf("DATABASE_URL is not set")
	}
	pool, err := store.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	return store.Migrate(ctx, pool)
}

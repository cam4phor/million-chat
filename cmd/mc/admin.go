package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/web"
)

// admin is `mc admin set-password --email E`: the password is read from
// stdin (one line), so it never appears in the process list or shell history.
func admin(ctx context.Context, pool *pgxpool.Pool, args []string, stdin io.Reader) error {
	if len(args) == 0 || args[0] != "set-password" {
		return errors.New("usage: mc admin set-password --email you@example.com < password")
	}
	fs := flag.NewFlagSet("set-password", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	email := fs.String("email", "", "the admin's email")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *email == "" {
		return errors.New("--email is required")
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read password from stdin: %w", err)
	}
	password := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	return web.SetPassword(ctx, pool, *email, password)
}

// Package retention is the hourly data-retention job (design §4.2): it
// removes rows past their age and nulls comment payloads, in batches.
package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/limits"
)

// BatchSize is the most rows one statement touches; a table is worked until
// a statement touches fewer.
const BatchSize = 5000

// Counts is the rows each rule touched in one Run. Statements counts the
// statements run per rule, the last of which touched fewer than BatchSize.
type Counts struct {
	CommentPayloads int // payloads set to NULL
	OAuthStates     int
	Sessions        int
	LoginFailures   int
	MessageDedup    int
	DeadLetters     int
	RunEvents       int // run_events older than their age; those of deleted runs go with the run
	Runs            int // run_steps and their run_events cascade with these
	Comments        int
	Contacts        int

	Statements map[string]int
}

// A rule is one batched statement. Its SQL takes $1 = cutoff and $2 = batch
// size and selects the rows to touch as ctid values in a subquery. Rules run
// in this order so that nothing a later rule needs is gone and no foreign key
// blocks: runs go before the comments and contacts they point at.
type rule struct {
	name string
	age  func(limits.Retention) time.Duration
	sql  string
	into func(*Counts) *int
}

// del is the batched DELETE of the rows of table that match where.
func del(table, where string) string {
	return fmt.Sprintf(`DELETE FROM %[1]s WHERE ctid = ANY(ARRAY(SELECT ctid FROM %[1]s WHERE %[2]s LIMIT $2))`, table, where)
}

var rules = []rule{
	{"comment_payload", func(l limits.Retention) time.Duration { return l.CommentPayload },
		`UPDATE comments SET payload = NULL WHERE ctid = ANY(ARRAY(
			SELECT ctid FROM comments WHERE payload IS NOT NULL AND received_at < $1 LIMIT $2))`,
		func(c *Counts) *int { return &c.CommentPayloads }},
	{"oauth_states", func(l limits.Retention) time.Duration { return l.OAuthStates },
		del("oauth_states", "created_at < $1"), func(c *Counts) *int { return &c.OAuthStates }},
	{"sessions", func(l limits.Retention) time.Duration { return l.SessionsIdle },
		del("sessions", "last_seen_at < $1"), func(c *Counts) *int { return &c.Sessions }},
	{"login_failures", func(l limits.Retention) time.Duration { return l.LoginFailures },
		del("login_failures", "at < $1"), func(c *Counts) *int { return &c.LoginFailures }},
	{"message_dedup", func(l limits.Retention) time.Duration { return l.MessageDedup },
		del("message_dedup", "seen_at < $1"), func(c *Counts) *int { return &c.MessageDedup }},
	{"dead_letters", func(l limits.Retention) time.Duration { return l.DeadLetters },
		del("dead_letters", "received_at < $1"), func(c *Counts) *int { return &c.DeadLetters }},
	// Events of a run that is kept still go at their own age, so a very
	// long-lived run cannot grow without bound.
	{"run_events", func(l limits.Retention) time.Duration { return l.RunEvents },
		del("run_events", "at < $1"), func(c *Counts) *int { return &c.RunEvents }},
	// Only a run in an end state is ever deleted, whatever its age.
	{"runs", func(l limits.Retention) time.Duration { return l.Runs },
		del("runs", "state IN ('Done', 'Failed', 'Expired') AND created_at < $1"), func(c *Counts) *int { return &c.Runs }},
	{"comments", func(l limits.Retention) time.Duration { return l.Comments },
		del("comments", `received_at < $1 AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.comment_id = comments.comment_id)`),
		func(c *Counts) *int { return &c.Comments }},
	// A contact goes only when no run and no comment is left and it has been
	// idle (last run or open window, whichever is later) since the cutoff. One
	// that never had either date is idle for ever.
	{"contacts", func(l limits.Retention) time.Duration { return l.Contacts },
		del("contacts", `COALESCE(GREATEST(last_run_at, window_until), '-infinity') < $1
			AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.contact_id = contacts.id)
			AND NOT EXISTS (SELECT 1 FROM comments m WHERE m.contact_id = contacts.id)`),
		func(c *Counts) *int { return &c.Contacts }},
}

// Run applies every rule once, in batches of BatchSize with each statement in
// its own transaction, and returns and logs the rows touched. It does not
// take the advisory lock; the caller does (design §5.3).
func Run(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, r limits.Retention) (Counts, error) {
	now := clk.Now()
	c := Counts{Statements: map[string]int{}}
	// A failed rule is logged and joined, and the next rule still runs: one
	// broken table must not keep other personal data past its age.
	var errs []error
	for _, ru := range rules {
		cutoff := now.Add(-ru.age(r))
		for {
			tag, err := pool.Exec(ctx, ru.sql, cutoff, BatchSize)
			if err != nil {
				slog.Error("retention: rule failed", "rule", ru.name, "err", err)
				errs = append(errs, fmt.Errorf("retention: %s: %w", ru.name, err))
				break
			}
			c.Statements[ru.name]++
			n := int(tag.RowsAffected())
			*ru.into(&c) += n
			if n < BatchSize {
				break
			}
		}
	}
	slog.Info("retention: done", "comment_payloads", c.CommentPayloads, "oauth_states", c.OAuthStates,
		"sessions", c.Sessions, "login_failures", c.LoginFailures, "message_dedup", c.MessageDedup,
		"dead_letters", c.DeadLetters, "run_events", c.RunEvents, "runs", c.Runs,
		"comments", c.Comments, "contacts", c.Contacts)
	return c, errors.Join(errs...)
}

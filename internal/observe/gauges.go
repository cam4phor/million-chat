package observe

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PausedAccount is an account under an account-wide pause.
type PausedAccount struct {
	Account int64
	Reason  string // code_190, code_368 or unknown
}

// Snapshot is the state the gauges show, read from Postgres.
type Snapshot struct {
	DispatcherLag float64
	Paused        []PausedAccount
	TokenExpires  map[int64]float64 // seconds, by internal account id
	SentToday     map[int64]int
}

// SetSnapshot replaces the state gauges; accounts missing from s disappear
// (a lifted pause leaves no stale series).
func (m *Metrics) SetSnapshot(s Snapshot) {
	if m == nil {
		return
	}
	m.lag.Set(s.DispatcherLag)
	m.paused.Reset()
	for _, p := range s.Paused {
		m.paused.WithLabelValues(strconv.FormatInt(p.Account, 10), p.Reason).Set(1)
	}
	m.tokenExpires.Reset()
	for id, v := range s.TokenExpires {
		m.tokenExpires.WithLabelValues(strconv.FormatInt(id, 10)).Set(v)
	}
	m.sentToday.Reset()
	for id, v := range s.SentToday {
		m.sentToday.WithLabelValues(strconv.FormatInt(id, 10)).Set(float64(v))
	}
}

// QuerySnapshot reads the gauges' state with four short single-statement
// reads and no transaction.
func QuerySnapshot(ctx context.Context, pool *pgxpool.Pool, now time.Time) (Snapshot, error) {
	s := Snapshot{TokenExpires: map[int64]float64{}, SentToday: map[int64]int{}}

	// The oldest due Queued run on a bucket no pause covers.
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(max(EXTRACT(EPOCH FROM ($1::timestamptz - GREATEST(r.due_at, b.next_slot)))), 0)
		FROM runs r JOIN rate_buckets b ON b.ig_account_id = r.ig_account_id AND b.limit_kind = r.limit_kind
		WHERE r.state = 'Queued' AND r.due_at <= $1
		  AND NOT EXISTS (SELECT 1 FROM rate_buckets p WHERE p.ig_account_id = r.ig_account_id
		                  AND p.limit_kind IN (r.limit_kind, 'all') AND p.paused_until > $1)`, now).Scan(&s.DispatcherLag); err != nil {
		return s, fmt.Errorf("observe: dispatcher lag: %w", err)
	}
	if s.DispatcherLag < 0 {
		s.DispatcherLag = 0
	}

	rows, err := pool.Query(ctx, `
		SELECT b.ig_account_id, COALESCE((SELECT 'code_' || e.code FROM run_events e JOIN runs r ON r.id = e.run_id
			WHERE r.ig_account_id = b.ig_account_id AND e.kind = 'pause_account'
			ORDER BY e.at DESC, e.id DESC LIMIT 1), 'unknown')
		FROM rate_buckets b WHERE b.limit_kind = 'all' AND b.paused_until > $1 ORDER BY 1`, now)
	if err != nil {
		return s, fmt.Errorf("observe: paused: %w", err)
	}
	if s.Paused, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (p PausedAccount, err error) {
		err = r.Scan(&p.Account, &p.Reason)
		return
	}); err != nil {
		return s, fmt.Errorf("observe: paused: %w", err)
	}

	rows, err = pool.Query(ctx, `SELECT id, EXTRACT(EPOCH FROM (token_expires_at - $1::timestamptz))::float8
		FROM ig_accounts WHERE status = 'active' AND token_expires_at IS NOT NULL`, now)
	if err != nil {
		return s, fmt.Errorf("observe: tokens: %w", err)
	}
	for rows.Next() {
		var id int64
		var secs float64
		if err := rows.Scan(&id, &secs); err != nil {
			rows.Close()
			return s, err
		}
		s.TokenExpires[id] = secs
	}
	if err := rows.Err(); err != nil {
		return s, fmt.Errorf("observe: tokens: %w", err)
	}

	midnight := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	rows, err = pool.Query(ctx, `
		SELECT r.ig_account_id, count(*) FROM run_steps s JOIN runs r ON r.id = s.run_id
		WHERE s.state = 'sent' AND s.step IN ('public_reply', 'greeting', 'follow_ask', 'link') AND s.done_at >= $1
		GROUP BY 1`, midnight)
	if err != nil {
		return s, fmt.Errorf("observe: sent today: %w", err)
	}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return s, err
		}
		s.SentToday[id] = n
	}
	return s, rows.Err()
}

// RunGauges refreshes the state gauges every interval until ctx is done.
func (m *Metrics) RunGauges(ctx context.Context, pool *pgxpool.Pool, now func() time.Time, interval time.Duration) {
	if m == nil {
		return
	}
	for {
		s, err := QuerySnapshot(ctx, pool, now())
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Error("observe: gauge refresh failed", "err", err)
		} else {
			m.SetSnapshot(s)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

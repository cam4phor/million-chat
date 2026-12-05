package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BucketRates are the per-hour rates the rate_buckets rows get (design §8.6).
// limits.Apply sets Rates from the limits file (store cannot import engine);
// the defaults copy engine/limits.go and a test checks they agree.
type BucketRates struct {
	PrivateReplyStart, PrivateReplyCeiling float64
	SendAPI, CommentReply, ProfileRead     float64
	ConvRead                               float64
}

// Rates is what CreateBuckets and SyncBucketRates use.
var Rates = BucketRates{
	PrivateReplyStart: 110, PrivateReplyCeiling: 750,
	SendAPI: 100 * 3600, CommentReply: 120, ProfileRead: 200, ConvRead: 2 * 3600,
}

// fixed are the buckets whose rate is the configured one and nothing else:
// no ramp, no throttle cut and no dashboard setting changes them.
func (r BucketRates) fixed() []struct {
	kind string
	rate float64
} {
	return []struct {
		kind string
		rate float64
	}{
		{"send_api", r.SendAPI},
		{"comment_reply", r.CommentReply},
		{"profile_read", r.ProfileRead},
		{"conv_read", r.ConvRead},
	}
}

// CreateBuckets creates the six rate_buckets rows of a newly connected
// account (design §8.6) from Rates: rates per hour, next_slot = now. It does
// nothing for rows that exist. now comes from the caller because no SQL calls
// now().
func CreateBuckets(ctx context.Context, tx pgx.Tx, acct int64, now time.Time) error {
	type bucket struct {
		kind          string
		rate, ceiling float64
	}
	buckets := []bucket{{"private_reply", Rates.PrivateReplyStart, Rates.PrivateReplyCeiling}}
	for _, f := range Rates.fixed() {
		buckets = append(buckets, bucket{f.kind, f.rate, f.rate})
	}
	buckets = append(buckets, bucket{"all", 0, 0}) // account-wide pause row only
	for _, b := range buckets {
		if _, err := tx.Exec(ctx, `
			INSERT INTO rate_buckets (ig_account_id, limit_kind, rate, ceiling, next_slot)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, acct, b.kind, b.rate, b.ceiling, now); err != nil {
			return fmt.Errorf("store: create bucket %s for account %d: %w", b.kind, acct, err)
		}
	}
	return nil
}

// SyncBucketRates moves the fixed-rate buckets of every connected account to
// Rates, so a changed limits file takes effect on the next start. The
// greeting bucket is left alone: its rate ramps and is cut by throttles, and
// its ceiling is set in the dashboard.
func SyncBucketRates(ctx context.Context, pool *pgxpool.Pool) error {
	for _, f := range Rates.fixed() {
		if _, err := pool.Exec(ctx, `UPDATE rate_buckets SET rate = $2, ceiling = $2
			WHERE limit_kind = $1 AND (rate <> $2 OR ceiling <> $2)`, f.kind, f.rate); err != nil {
			return fmt.Errorf("store: sync bucket %s: %w", f.kind, err)
		}
	}
	return nil
}

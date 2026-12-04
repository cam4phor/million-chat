package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// CreateBuckets creates the six rate_buckets rows of a newly connected
// account (design §8.6): rates per hour, next_slot = now. It does nothing for
// rows that exist. The values copy engine/limits.go (store cannot import
// engine); a test checks they agree. now comes from the caller because no SQL
// calls now().
func CreateBuckets(ctx context.Context, tx pgx.Tx, acct int64, now time.Time) error {
	buckets := []struct {
		kind          string
		rate, ceiling float64
	}{
		{"private_reply", 200, 750},
		{"send_api", 100 * 3600, 100 * 3600},
		{"comment_reply", 80, 80},
		{"profile_read", 200, 200},
		{"conv_read", 2 * 3600, 2 * 3600},
		{"all", 0, 0}, // account-wide pause row only
	}
	for _, b := range buckets {
		if _, err := tx.Exec(ctx, `
			INSERT INTO rate_buckets (ig_account_id, limit_kind, rate, ceiling, next_slot)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, acct, b.kind, b.rate, b.ceiling, now); err != nil {
			return fmt.Errorf("store: create bucket %s for account %d: %w", b.kind, acct, err)
		}
	}
	return nil
}

package dispatch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/engine"
)

// RampHour rolls the hour of every bucket whose hour has ended (design §8.6
// Greeting ramp, R28d). A private_reply hour that released at its full rate,
// still had backlog and got no throttle is a busy clean hour:
// busy_clean_hours + 1, and every 24 of them the rate rises by 50/h, up to the
// bucket's ceiling and never above 750/h, unless a throttle holds the rate.
// Any hour without a throttle resets the bucket's backoff. A bucket that has
// no hour yet starts one now.
func RampHour(ctx context.Context, tx pgx.Tx, clk clock.Clock) error {
	now := clk.Now()
	_, err := tx.Exec(ctx, `
		WITH h AS (
			SELECT ig_account_id, limit_kind,
			       limit_kind = 'private_reply' AND hour_started_at IS NOT NULL
			       AND hour_released >= rate AND hour_backlog_left AND NOT hour_throttled AS busy
			FROM rate_buckets
			WHERE limit_kind <> 'all' AND (hour_started_at IS NULL OR hour_started_at + interval '1 hour' <= $1)
			FOR UPDATE
		)
		UPDATE rate_buckets b SET
			busy_clean_hours = b.busy_clean_hours + h.busy::int,
			rate = CASE WHEN h.busy AND (b.busy_clean_hours + 1) % 24 = 0
			                 AND (b.ramp_hold_until IS NULL OR b.ramp_hold_until <= $1)
			            THEN GREATEST(b.rate, LEAST(b.rate + $2, b.ceiling, $3)) ELSE b.rate END,
			backoff_level = CASE WHEN b.hour_throttled THEN b.backoff_level ELSE 0 END,
			hour_started_at = $1, hour_released = 0, hour_backlog_left = false, hour_throttled = false
		FROM h
		WHERE b.ig_account_id = h.ig_account_id AND b.limit_kind = h.limit_kind`,
		now, engine.PrivateReplyRampPerHour, engine.PrivateReplyCeilingHour)
	if err != nil {
		return fmt.Errorf("dispatch: ramp hour: %w", err)
	}
	return nil
}

package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/model"
)

// First DMs refused in a row (review item 3, 6 Dec 2026). On 3 Dec the live
// account had every first DM refused with 100/2534001 for 26 minutes, cause
// unconfirmed, while replies to taps kept working. A single refusal can be
// about one person, so the first RefusalStreak−1 fail their runs as before.
// From the RefusalStreak-th in a row the private_reply bucket pauses
// RefusalPause, doubling with each further refusal up to RefusalPauseMax, and
// the refused run stays Queued. A sent first DM ends the streak.
var (
	RefusalStreak   = 3
	RefusalPause    = 15 * time.Minute
	RefusalPauseMax = time.Hour
)

func isRefusal(o model.Outcome) bool {
	return o.Kind == "Fail" && o.Code == 100 && o.Subcode == 2534001
}

// countRefusal updates acct's refusal streak for a first-DM outcome. It
// reports whether the outcome is a refusal that paused first DMs.
func countRefusal(ctx context.Context, tx pgx.Tx, acct int64, o model.Outcome, now time.Time) (bool, error) {
	switch {
	case o.Kind == "Next":
		if _, err := tx.Exec(ctx, `UPDATE rate_buckets SET refusal_streak = 0
			WHERE ig_account_id = $1 AND limit_kind = 'private_reply' AND refusal_streak <> 0`, acct); err != nil {
			return false, fmt.Errorf("refusal: reset account %d: %w", acct, err)
		}
		return false, nil
	case !isRefusal(o):
		return false, nil
	}
	var streak int
	err := tx.QueryRow(ctx, `UPDATE rate_buckets SET refusal_streak = refusal_streak + 1,
			paused_until = CASE WHEN refusal_streak + 1 >= $3 THEN GREATEST(paused_until,
				$2::timestamptz + make_interval(secs => LEAST($4 * power(2, refusal_streak + 1 - $3), $5))) ELSE paused_until END
		WHERE ig_account_id = $1 AND limit_kind = 'private_reply'
		RETURNING refusal_streak`, acct, now, RefusalStreak, RefusalPause.Seconds(), RefusalPauseMax.Seconds()).Scan(&streak)
	if err != nil {
		return false, fmt.Errorf("refusal: count account %d: %w", acct, err)
	}
	return streak >= RefusalStreak, nil
}

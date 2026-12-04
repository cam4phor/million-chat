package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// DeleteContactData removes one person's data from an account (design §9.5,
// Meta's data-deletion callback): their comments, the contact, and through
// the contact's foreign keys their runs and ledger rows. Comments not yet
// routed have no contact_id; they are found by the commenter id in the
// stored payload. T4a then finds no run or no contact, so nothing more is
// sent.
func DeleteContactData(ctx context.Context, tx pgx.Tx, acct int64, igUserID string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM comments WHERE ig_account_id = $1 AND (
		contact_id IN (SELECT id FROM contacts WHERE ig_account_id = $1 AND ig_user_id = $2)
		OR payload->'from'->>'id' = $2)`, acct, igUserID); err != nil {
		return fmt.Errorf("store: delete contact comments (account %d): %w", acct, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM contacts WHERE ig_account_id = $1 AND ig_user_id = $2`,
		acct, igUserID); err != nil {
		return fmt.Errorf("store: delete contact (account %d): %w", acct, err)
	}
	return nil
}

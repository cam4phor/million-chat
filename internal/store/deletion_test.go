package store_test

import (
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/store/storetest"
)

// A failed deletion's error reaches the log; it must not carry the
// requester's Instagram user id (only internal ids are logged).
func TestDeleteContactData_ErrorHasNoInstagramID(t *testing.T) {
	ctx := t.Context()
	pool := storetest.MigratedDB(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil { // a closed tx fails every statement
		t.Fatal(err)
	}
	err = store.DeleteContactData(ctx, tx, 1, "17841400000000000")
	if err == nil {
		t.Fatal("want an error from a closed transaction")
	}
	if strings.Contains(err.Error(), "17841400000000000") {
		t.Fatalf("error leaks the Instagram user id: %v", err)
	}
}

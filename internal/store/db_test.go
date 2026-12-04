package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/store"
)

// A malformed URL fails without echoing any part of it (the password).
func TestOpen_BadURLDoesNotLeakPassword(t *testing.T) {
	for _, url := range []string{
		"postgres://u:hunter2secret@host:notaport/db",
		"postgres://u:hunter2secret@host/db?sslmode=bogus%zz",
	} {
		_, err := store.Open(context.Background(), url)
		if err == nil {
			t.Fatalf("%q: want an error", url)
		}
		if strings.Contains(err.Error(), "hunter2secret") {
			t.Errorf("error leaks the password: %v", err)
		}
	}
}

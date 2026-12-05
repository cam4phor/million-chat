package main

import (
	"context"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/million-chat/mc/internal/store/storetest"
)

func TestAdminSetPassword(t *testing.T) {
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	args := []string{"set-password", "--email", "Owner@Example.com"}

	hashOf := func() (int64, string) {
		var id int64
		var hash string
		if err := pool.QueryRow(ctx, `SELECT id, password_hash FROM users WHERE email = 'owner@example.com'`).Scan(&id, &hash); err != nil {
			t.Fatal(err)
		}
		return id, hash
	}
	counts := func() (users, workspaces int) {
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM workspaces)`).Scan(&users, &workspaces); err != nil {
			t.Fatal(err)
		}
		return
	}

	if err := admin(ctx, pool, args, strings.NewReader("first password 1\n")); err != nil {
		t.Fatal(err)
	}
	if u, w := counts(); u != 1 || w != 1 {
		t.Fatalf("after the first run: %d users, %d workspaces, want 1 and 1", u, w)
	}
	id, hash := hashOf()
	if cost, _ := bcrypt.Cost([]byte(hash)); cost != 12 {
		t.Errorf("bcrypt cost = %d, want 12", cost)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("first password 1")) != nil {
		t.Fatal("hash does not match the first password (trailing newline not trimmed?)")
	}
	var owner int64
	if err := pool.QueryRow(ctx, `SELECT owner_id FROM workspaces`).Scan(&owner); err != nil || owner != id {
		t.Fatalf("workspace owner = %d (%v), want %d", owner, err, id)
	}

	if err := admin(ctx, pool, args, strings.NewReader("second password 2\r\n")); err != nil {
		t.Fatal(err)
	}
	if u, w := counts(); u != 1 || w != 1 {
		t.Fatalf("after the second run: %d users, %d workspaces, want 1 and 1", u, w)
	}
	id2, hash2 := hashOf()
	if id2 != id || bcrypt.CompareHashAndPassword([]byte(hash2), []byte("second password 2")) != nil {
		t.Fatal("second run did not change only the hash")
	}

	err := admin(ctx, pool, args, strings.NewReader("short pw 11\n"))
	if err == nil || !strings.Contains(err.Error(), "12") {
		t.Fatalf("11-character password: err = %v, want an error naming the minimum", err)
	}
	if _, hash3 := hashOf(); hash3 != hash2 {
		t.Error("a refused password changed the hash")
	}

	if err := admin(ctx, pool, []string{"set-password"}, strings.NewReader("long enough password\n")); err == nil || !strings.Contains(err.Error(), "--email") {
		t.Fatalf("no --email: err = %v", err)
	}
}

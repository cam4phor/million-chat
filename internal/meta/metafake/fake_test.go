package metafake_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
)

var _ meta.Meta = (*metafake.Fake)(nil)

func TestFake_ScriptFollowsDelivered(t *testing.T) {
	ctx := context.Background()
	f := metafake.New()
	boom := &meta.GraphError{Code: 1}
	f.Script(metafake.KindSendDM, "u1", boom, nil)

	if _, err := f.SendDM(ctx, 1, "u1", meta.Message{Text: "a"}); err != boom {
		t.Fatalf("first scripted call err = %v, want %v", err, boom)
	}
	if _, err := f.SendDM(ctx, 1, "u1", meta.Message{Text: "b"}); err != nil {
		t.Fatalf("second scripted call err = %v, want nil", err)
	}
	if _, err := f.SendDM(ctx, 1, "u1", meta.Message{Text: "c"}); err != nil {
		t.Fatalf("unscripted call err = %v, want nil", err)
	}
	if _, err := f.SendDM(ctx, 1, "u2", meta.Message{}); err != nil {
		t.Fatalf("other person err = %v", err)
	}

	f.Script(metafake.KindPrivateReply, "u3", boom)
	f.Commenter("c9", "u3")
	if _, err := f.PrivateReply(ctx, 1, "c9", meta.Message{Text: "hi", Buttons: []meta.Button{{Title: "Go", Payload: "r:1:greeting"}}}); err != boom {
		t.Fatalf("private reply to u3's comment err = %v, want scripted", err)
	}

	if ok, _ := f.FollowCheck(ctx, 1, "u1"); !ok {
		t.Fatal("FollowCheck default = false, want true")
	}
	f.SetFollows("u1", false)
	if ok, _ := f.FollowCheck(ctx, 1, "u1"); ok {
		t.Fatal("FollowCheck after SetFollows(false) = true")
	}

	f.MarkDelivered("u1", "hello")
	texts, err := f.RecentOutgoing(ctx, 1, "u1", time.Time{})
	if err != nil || len(texts) != 1 || texts[0] != "hello" {
		t.Fatalf("RecentOutgoing = %v, %v", texts, err)
	}

	calls := f.Calls()
	if len(calls) != 8 {
		t.Fatalf("calls = %d, want 8: %+v", len(calls), calls)
	}
	if c := calls[4]; c.Kind != metafake.KindPrivateReply || c.IGUserID != "u3" || c.CommentID != "c9" || c.Text != "hi" || len(c.Buttons) != 1 {
		t.Fatalf("private reply call recorded as %+v", c)
	}
	calls[0].Text = "mutated"
	if f.Calls()[0].Text != "a" {
		t.Fatal("Calls() does not return a copy")
	}
}

func TestRecentOutgoingHonoursSince(t *testing.T) {
	f := metafake.New()
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	f.MarkDeliveredAt("u1", "hello", at)
	if got, _ := f.RecentOutgoing(context.Background(), 1, "u1", at.Add(-time.Second)); len(got) != 1 {
		t.Fatalf("since before delivery: %v, want hello", got)
	}
	if got, _ := f.RecentOutgoing(context.Background(), 1, "u1", at.Add(time.Second)); len(got) != 0 {
		t.Fatalf("since after delivery: %v, want none", got)
	}
}

func TestFake_Accounts(t *testing.T) {
	f := metafake.New()
	ctx := t.Context()
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	f.SetExchange(meta.TokenGrant{Token: "long", ExpiresAt: exp})
	f.SetRefresh(meta.TokenGrant{Token: "fresh", ExpiresAt: exp})
	f.SetProfile(meta.Profile{IGUserID: "u1", Username: "shop"})
	f.SetReelPages(1, metafake.ReelPage{Reels: []meta.Reel{{ID: "a"}}}, metafake.ReelPage{Reels: []meta.Reel{{ID: "b"}}})

	if g, err := f.ExchangeCode(ctx, "C", "r"); err != nil || g.Token != "long" {
		t.Fatalf("ExchangeCode = %+v, %v", g, err)
	}
	if g, err := f.RefreshToken(ctx, "old"); err != nil || g.Token != "fresh" {
		t.Fatalf("RefreshToken = %+v, %v", g, err)
	}
	if p, err := f.Me(ctx, "tok"); err != nil || p.Username != "shop" {
		t.Fatalf("Me = %+v, %v", p, err)
	}
	r1, next, _ := f.ListReels(ctx, 1, "")
	r2, last, _ := f.ListReels(ctx, 1, next)
	if r1[0].ID != "a" || next == "" || r2[0].ID != "b" || last != "" {
		t.Fatalf("pages = %v %q %v %q", r1, next, r2, last)
	}

	boom := errors.New("boom")
	f.Script(metafake.KindMe, "", boom)
	if _, err := f.Me(ctx, "t2"); err != boom {
		t.Fatalf("scripted Me err = %v", err)
	}
	var kinds []metafake.CallKind
	for _, c := range f.Calls() {
		kinds = append(kinds, c.Kind)
	}
	want := []metafake.CallKind{metafake.KindExchangeCode, metafake.KindRefreshToken, metafake.KindMe, metafake.KindListReels, metafake.KindListReels, metafake.KindMe}
	if !slices.Equal(kinds, want) {
		t.Fatalf("calls = %v", kinds)
	}
}

package actions_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/actions"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

const (
	acct   = int64(7)
	person = "ig-person"
)

func run(limit model.LimitKind) *model.Run {
	cid := "c-1"
	started := time.Unix(1000, 0)
	return &model.Run{ID: 42, IGAccountID: acct, CommentID: &cid, LimitKind: limit,
		ContactIGUserID: person, CallStartedAt: &started}
}

func setup(step model.Step) (*metafake.Fake, actions.Action) {
	f := metafake.New()
	f.Commenter("c-1", person)
	return f, actions.New(f).ForStep(step)
}

func cfg(s string) json.RawMessage { return json.RawMessage(s) }

const greetingCfg = `{"text":"Hi!","button_title":"Send me the link"}`

func TestGreetingPrivateReplyWithButton(t *testing.T) {
	f, a := setup(model.StepGreeting)
	out := a.Run(context.Background(), run(model.LimitPrivateReply), cfg(greetingCfg))
	if out.Kind != "Next" {
		t.Fatalf("outcome %+v", out)
	}
	c := f.Calls()
	if len(c) != 1 || c[0].Kind != metafake.KindPrivateReply || c[0].CommentID != "c-1" || c[0].Text != "Hi!" {
		t.Fatalf("calls %+v", c)
	}
	want := []meta.Button{{Title: "Send me the link", Payload: "r:42:greeting"}}
	if len(c[0].Buttons) != 1 || c[0].Buttons[0] != want[0] {
		t.Fatalf("buttons %+v", c[0].Buttons)
	}
	if a.Kind() != "greeting" || a.Limit() != model.LimitPrivateReply || !a.WaitsForTap() {
		t.Fatal("kind/limit/waits")
	}
}

func TestGreetingWindowOpenSendsDMWithoutButton(t *testing.T) {
	f, a := setup(model.StepGreeting)
	out := a.Run(context.Background(), run(model.LimitSendAPI), cfg(greetingCfg))
	c := f.Calls()
	if out.Kind != "Next" || len(c) != 1 || c[0].Kind != metafake.KindSendDM || c[0].IGUserID != person ||
		c[0].Text != "Hi!" || len(c[0].Buttons) != 0 {
		t.Fatalf("out %+v calls %+v", out, c)
	}
}

func TestGreetingErrors(t *testing.T) {
	f, a := setup(model.StepGreeting)
	f.Script(metafake.KindPrivateReply, person, &meta.GraphError{HTTPStatus: 400, Code: 4})
	if out := a.Run(context.Background(), run(model.LimitPrivateReply), cfg(greetingCfg)); out.Kind != "Throttle" {
		t.Fatalf("private reply throttle: %+v", out)
	}
	f.Script(metafake.KindPrivateReply, person, &meta.GraphError{})
	if out := a.Run(context.Background(), run(model.LimitPrivateReply), cfg(greetingCfg)); out.Kind != "Retry" {
		t.Fatalf("private reply timeout should Retry: %+v", out)
	}
	f.Script(metafake.KindPrivateReply, person, &meta.GraphError{HTTPStatus: 500, Code: 1})
	if out := a.Run(context.Background(), run(model.LimitPrivateReply), cfg(greetingCfg)); out.Kind != "Retry" {
		t.Fatalf("private reply code 1 should Retry: %+v", out)
	}
	f.Script(metafake.KindSendDM, person, &meta.GraphError{})
	r := run(model.LimitSendAPI)
	if out := a.Run(context.Background(), r, cfg(greetingCfg)); out.Kind != "Check" {
		t.Fatalf("DM timeout should be Check: %+v", out)
	}
	f.Script(metafake.KindSendDM, person, &meta.GraphError{})
	r.GreetingResent = true
	if out := a.Run(context.Background(), r, cfg(greetingCfg)); out.Kind != "Uncertain" {
		t.Fatalf("resent DM timeout should be Uncertain: %+v", out)
	}
}

func TestPublicReply(t *testing.T) {
	f, a := setup(model.StepPublicReply)
	out := a.Run(context.Background(), run(model.LimitCommentReply), cfg(`{"text":"Sent!"}`))
	c := f.Calls()
	if out.Kind != "Next" || len(c) != 1 || c[0].Kind != metafake.KindPublicReply || c[0].CommentID != "c-1" || c[0].Text != "Sent!" {
		t.Fatalf("out %+v calls %+v", out, c)
	}
	f.Script(metafake.KindPublicReply, person, &meta.GraphError{})
	if out := a.Run(context.Background(), run(model.LimitCommentReply), cfg(`{"text":"Sent!"}`)); out.Kind != "Uncertain" {
		t.Fatalf("timeout: %+v", out)
	}
}

func TestFollowCheck(t *testing.T) {
	f, a := setup(model.StepFollowCheck)
	f.SetFollows(person, false)
	out := a.Run(context.Background(), run(model.LimitProfileRead), cfg(`{"ask_text":"Follow me","done_title":"Done"}`))
	c := f.Calls()
	if out.Kind != "Next" || out.Followed == nil || *out.Followed || len(c) != 1 || c[0].Kind != metafake.KindFollowCheck || c[0].IGUserID != person {
		t.Fatalf("out %+v calls %+v", out, c)
	}
	f.SetFollows(person, true)
	if out := a.Run(context.Background(), run(model.LimitProfileRead), nil); out.Followed == nil || !*out.Followed {
		t.Fatalf("followed: %+v", out)
	}
	f.Script(metafake.KindFollowCheck, person, &meta.GraphError{})
	if out := a.Run(context.Background(), run(model.LimitProfileRead), nil); out.Kind != "Retry" {
		t.Fatalf("read error should Retry: %+v", out)
	}
}

func TestFollowAsk(t *testing.T) {
	f, a := setup(model.StepFollowAsk)
	out := a.Run(context.Background(), run(model.LimitSendAPI), cfg(`{"ask_text":"Follow me","done_title":"Done"}`))
	c := f.Calls()
	if out.Kind != "Next" || len(c) != 1 || c[0].Kind != metafake.KindSendDM || c[0].Text != "Follow me" ||
		len(c[0].Buttons) != 1 || c[0].Buttons[0] != (meta.Button{Title: "Done", Payload: "r:42:follow_ask"}) {
		t.Fatalf("out %+v calls %+v", out, c)
	}
	if !a.WaitsForTap() || a.Limit() != model.LimitSendAPI || a.Kind() != "follow_ask" {
		t.Fatal("kind/limit/waits")
	}
	f.Script(metafake.KindSendDM, person, &meta.GraphError{})
	if out := a.Run(context.Background(), run(model.LimitSendAPI), cfg(`{"ask_text":"x","done_title":"y"}`)); out.Kind != "Uncertain" {
		t.Fatalf("timeout: %+v", out)
	}
}

func TestLink(t *testing.T) {
	f, a := setup(model.StepLink)
	out := a.Run(context.Background(), run(model.LimitSendAPI), cfg(`{"text":"Here:","url":"https://x.test/a"}`))
	c := f.Calls()
	if out.Kind != "Next" || len(c) != 1 || c[0].Kind != metafake.KindSendDM || c[0].Text != "Here: https://x.test/a" || len(c[0].Buttons) != 0 {
		t.Fatalf("out %+v calls %+v", out, c)
	}
	f.Script(metafake.KindSendDM, person, &meta.GraphError{HTTPStatus: 400, Code: 613})
	if out := a.Run(context.Background(), run(model.LimitSendAPI), cfg(`{"text":"a","url":"u"}`)); out.Kind != "Throttle" {
		t.Fatalf("throttle: %+v", out)
	}
}

func TestDeliveryCheck(t *testing.T) {
	f, a := setup(model.StepDeliveryCheck)
	r := run(model.LimitConvRead)
	from := time.Unix(900, 0)
	r.GreetingSentFrom = &from
	if out := a.Run(context.Background(), r, cfg(greetingCfg)); out.Kind != "ResendGreeting" {
		t.Fatalf("not found: %+v", out)
	}
	f.MarkDelivered(person, "Hi!")
	if out := a.Run(context.Background(), r, cfg(greetingCfg)); out.Kind != "Next" {
		t.Fatalf("found: %+v", out)
	}
	f.Script(metafake.KindRecentOutgoing, person, &meta.GraphError{})
	if out := a.Run(context.Background(), r, cfg(greetingCfg)); out.Kind != "Retry" {
		t.Fatalf("read error: %+v", out)
	}
	calls := f.Calls()
	if calls[0].Since != from {
		t.Fatalf("since %v, want GreetingSentFrom %v", calls[0].Since, from)
	}
	r.GreetingSentFrom = nil
	n := len(f.Calls())
	if out := a.Run(context.Background(), r, cfg(greetingCfg)); out.Kind != "Fail" || len(f.Calls()) != n {
		t.Fatalf("nil GreetingSentFrom: %+v", out)
	}
	if a.Kind() != "delivery_check" || a.Limit() != model.LimitConvRead || a.WaitsForTap() {
		t.Fatal("kind/limit/waits")
	}
}

func TestValidate(t *testing.T) {
	s := actions.New(metafake.New())
	link := s.ForStep(model.StepLink)
	if link.Validate(cfg(`{"text":"x","url":""}`)) == nil {
		t.Fatal("empty url accepted")
	}
	if err := link.Validate(cfg(`{"text":"x","url":"https://a.test"}`)); err != nil {
		t.Fatal(err)
	}
	g := s.ForStep(model.StepGreeting)
	long := `{"text":"` + strings.Repeat("a", 1001) + `","button_title":"b"}`
	if g.Validate(cfg(long)) == nil {
		t.Fatal("long greeting accepted")
	}
	ok := `{"text":"` + strings.Repeat("a", 1000) + `","button_title":"b"}`
	if err := g.Validate(cfg(ok)); err != nil {
		t.Fatal(err)
	}
}

func TestValidate_Messages(t *testing.T) {
	s := actions.New(metafake.New())
	cases := []struct {
		name string
		step model.Step
		cfg  string
		want string // "" = valid
	}{
		{"greeting ok", model.StepGreeting, `{"text":"Hi","button_title":"Send it"}`, ""},
		{"greeting no text", model.StepGreeting, `{"text":"","button_title":"Send it"}`, "greeting text is required"},
		{"greeting long text", model.StepGreeting, `{"text":"` + strings.Repeat("a", 1001) + `","button_title":"b"}`, "greeting text is at most 1000 characters"},
		{"greeting no button", model.StepGreeting, `{"text":"Hi","button_title":""}`, "button title is required"},
		{"greeting long button", model.StepGreeting, `{"text":"Hi","button_title":"` + strings.Repeat("b", 21) + `"}`, "button title is at most 20 characters"},
		{"greeting 20 runes", model.StepGreeting, `{"text":"Hi","button_title":"` + strings.Repeat("é", 20) + `"}`, ""},
		{"greeting unreadable", model.StepGreeting, `[1]`, "settings for this step are unreadable"},
		{"link ok", model.StepLink, `{"text":"Here","url":"https://a.test/x?y=1"}`, ""},
		{"link empty", model.StepLink, `{"text":"Here","url":""}`, "link must start with https://"},
		{"link http", model.StepLink, `{"text":"Here","url":"http://a.test"}`, "link must start with https://"},
		{"link relative", model.StepLink, `{"text":"Here","url":"/a"}`, "link must start with https://"},
		{"link no host", model.StepLink, `{"text":"Here","url":"https://"}`, "link must start with https://"},
		{"link with space", model.StepLink, `{"text":"Here","url":"https://a.test/a b"}`, "link must start with https://"},
		{"follow ok", model.StepFollowAsk, `{"ask_text":"Follow me first","done_title":"Done"}`, ""},
		{"follow no ask", model.StepFollowAsk, `{"ask_text":"","done_title":"Done"}`, "follow request text is required"},
		{"follow no button", model.StepFollowAsk, `{"ask_text":"Follow","done_title":""}`, "done button title is required"},
		{"follow long button", model.StepFollowAsk, `{"ask_text":"Follow","done_title":"` + strings.Repeat("b", 21) + `"}`, "done button title is at most 20 characters"},
		{"follow check same config", model.StepFollowCheck, `{"ask_text":"","done_title":"Done"}`, "follow request text is required"},
		{"reply ok", model.StepPublicReply, `{"text":"Sent you a DM"}`, ""},
		{"reply empty", model.StepPublicReply, `{"text":" "}`, "reply text is required"},
		{"reply long", model.StepPublicReply, `{"text":"` + strings.Repeat("a", 2201) + `"}`, "reply text is at most 2200 characters"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := s.ForStep(c.step).Validate(cfg(c.cfg))
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("unexpected error %v", err)
			case c.want != "" && (err == nil || err.Error() != c.want):
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}

func TestForKind(t *testing.T) {
	s := actions.New(metafake.New())
	for _, k := range []string{"public_reply", "greeting", "follow_gate", "link"} {
		if _, ok := s.ForKind(k); !ok {
			t.Errorf("ForKind(%q) not found", k)
		}
	}
	if _, ok := s.ForKind("delivery_check"); ok {
		t.Error("ForKind(delivery_check) found: it is not a step the user adds")
	}
}

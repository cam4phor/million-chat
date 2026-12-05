package engine

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

func TestRow(t *testing.T) {
	cases := []struct {
		step model.Step
		open bool
		want StepRow
	}{
		{"greeting", false, StepRow{"private_reply", true}},
		{"greeting", true, StepRow{"send_api", false}},
		{"delivery_check", false, StepRow{"conv_read", false}},
		{"public_reply", false, StepRow{"comment_reply", false}},
		{"follow_check", false, StepRow{"profile_read", false}},
		{"follow_ask", false, StepRow{"send_api", true}},
		{"link", false, StepRow{"send_api", false}},
	}
	for _, c := range cases {
		if got := Row(c.step, c.open); got != c.want {
			t.Errorf("Row(%s,%v)=%+v want %+v", c.step, c.open, got, c.want)
		}
	}
}

func TestDeadline(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	win := base.Add(10 * time.Hour)
	btn := base.Add(time.Hour)
	due := base.Add(2 * time.Hour)
	r := model.Run{DueAt: due, ButtonSentAt: &btn}
	openRun := r
	openRun.LimitKind = model.LimitSendAPI
	waiting := r
	waiting.State = model.StateWaiting
	open := model.Contact{WindowUntil: &win}
	closed := model.Contact{}
	cases := []struct {
		name string
		step model.Step
		c    model.Contact
		run  model.Run
		want time.Time
	}{
		{"greeting closed", "greeting", closed, r, base.Add(156 * time.Hour)},
		{"greeting open", "greeting", open, openRun, win},
		{"follow ask", "follow_ask", open, r, win},
		{"link", "link", open, r, win},
		{"delivery check", "delivery_check", open, r, win},
		{"public reply", "public_reply", open, r, due.Add(60 * time.Second)},
		{"follow check", "follow_check", open, r, win}, // waits for a slot until the window closes
		{"waiting", "link", open, waiting, btn.Add(168 * time.Hour)},
		{"link nil window", "link", closed, r, time.Time{}},
	}
	for _, c := range cases {
		if got := Deadline(c.step, c.run, c.c, base); !got.Equal(c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestNextStep(t *testing.T) {
	specs := []model.StepSpec{{Kind: "public_reply"}, {Kind: "greeting"}, {Kind: "follow_gate"}, {Kind: "link"}}
	tr, fa := true, false
	cases := []struct {
		cur  model.Step
		f    *bool
		want model.Step
		ok   bool
	}{
		{"public_reply", nil, "greeting", true},
		{"greeting", nil, "follow_check", true},
		{"follow_check", &tr, "link", true},
		{"follow_check", &fa, "follow_ask", true},
		{"follow_check", nil, "follow_ask", true},
		{"follow_ask", nil, "link", true},
		{"link", nil, "", false},
		{"delivery_check", nil, "follow_check", true},
	}
	for _, c := range cases {
		got, ok := NextStep(specs, c.cur, c.f)
		if got != c.want || ok != c.ok {
			t.Errorf("NextStep(%s,%v)=%q,%v want %q,%v", c.cur, c.f, got, ok, c.want, c.ok)
		}
	}
}

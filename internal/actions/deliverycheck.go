package actions

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/million-chat/mc/internal/model"
)

type deliveryCheck struct{ base }

// Run reads our recent outgoing messages since the greeting can have been sent
// (r.GreetingSentFrom, R27). The greeting text there → Next; not there →
// ResendGreeting. cfg is the greeting's.
func (d deliveryCheck) Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome {
	var c greetingConfig
	if decode(cfg, &c) != nil {
		return failBadConfig()
	}
	if r.GreetingSentFrom == nil {
		return failBadConfig() // without a start time, older identical messages would count as delivered
	}
	texts, err := d.m.RecentOutgoing(ctx, r.IGAccountID, r.ContactIGUserID, *r.GreetingSentFrom)
	if err != nil {
		return d.classify(r, false, err)
	}
	if slices.Contains(texts, c.Text) {
		return model.Outcome{Kind: "Next"}
	}
	return model.Outcome{Kind: "ResendGreeting"}
}

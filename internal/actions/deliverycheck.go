package actions

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/million-chat/mc/internal/model"
)

type deliveryCheck struct{ base }

// Run reads our recent outgoing messages since the greeting call started. The
// greeting text there → Next; not there → ResendGreeting. cfg is the greeting's.
func (d deliveryCheck) Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome {
	var c greetingConfig
	if decode(cfg, &c) != nil {
		return failBadConfig()
	}
	var since time.Time
	if r.CallStartedAt != nil {
		since = *r.CallStartedAt
	}
	texts, err := d.m.RecentOutgoing(ctx, r.IGAccountID, r.ContactIGUserID, since)
	if err != nil {
		return d.classify(r, false, err)
	}
	if slices.Contains(texts, c.Text) {
		return model.Outcome{Kind: "Next"}
	}
	return model.Outcome{Kind: "ResendGreeting"}
}

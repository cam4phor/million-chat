package actions

import (
	"context"
	"encoding/json"

	"github.com/million-chat/mc/internal/model"
)

type publicReply struct{ base }

// Run posts the public reply under the person's comment.
func (p publicReply) Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome {
	var c struct {
		Text string `json:"text"`
	}
	if decode(cfg, &c) != nil || r.CommentID == nil {
		return failBadConfig()
	}
	_, err := p.m.PublicReply(ctx, r.IGAccountID, *r.CommentID, c.Text)
	return p.classify(r, false, err)
}

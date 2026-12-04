package actions

import (
	"context"
	"encoding/json"

	"github.com/million-chat/mc/internal/model"
)

// MaxPublicReplyChars is Instagram's comment length limit.
const MaxPublicReplyChars = 2200

type publicReply struct{ base }

func (publicReply) Validate(cfg json.RawMessage) error {
	var c struct {
		Text string `json:"text"`
	}
	if err := decodeForValidate(cfg, &c); err != nil {
		return err
	}
	return checkText("reply text", c.Text, MaxPublicReplyChars)
}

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

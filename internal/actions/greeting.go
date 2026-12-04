package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/model"
)

// MaxGreetingChars is the longest greeting text.
const MaxGreetingChars = 1000

type greetingConfig struct {
	Text        string `json:"text"`
	ButtonTitle string `json:"button_title"`
}

type greeting struct{ base }

func (greeting) Validate(cfg json.RawMessage) error {
	var c greetingConfig
	if err := decode(cfg, &c); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(c.Text); n > MaxGreetingChars {
		return fmt.Errorf("actions: greeting is %d characters, the limit is %d", n, MaxGreetingChars)
	}
	return nil
}

// Run sends a DM with no button when the window is open (limit_kind send_api),
// else a private reply with the tap button.
func (g greeting) Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome {
	var c greetingConfig
	if decode(cfg, &c) != nil {
		return failBadConfig()
	}
	if r.LimitKind == model.LimitSendAPI {
		_, err := g.m.SendDM(ctx, r.IGAccountID, r.ContactIGUserID, meta.Message{Text: c.Text})
		return g.classify(r, true, err)
	}
	if r.CommentID == nil {
		return failBadConfig()
	}
	_, err := g.m.PrivateReply(ctx, r.IGAccountID, *r.CommentID, meta.Message{
		Text:    c.Text,
		Buttons: []meta.Button{{Title: c.ButtonTitle, Payload: payload(r, model.StepGreeting)}},
	})
	return g.classify(r, false, err)
}

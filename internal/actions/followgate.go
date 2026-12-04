package actions

import (
	"context"
	"encoding/json"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/model"
)

type followGateConfig struct {
	AskText   string `json:"ask_text"`
	DoneTitle string `json:"done_title"`
}

// validateFollowGate checks the follow_gate config both of its steps read.
func validateFollowGate(cfg json.RawMessage) error {
	var c followGateConfig
	if err := decodeForValidate(cfg, &c); err != nil {
		return err
	}
	if err := checkText("follow request text", c.AskText, MaxGreetingChars); err != nil {
		return err
	}
	return checkText("done button title", c.DoneTitle, MaxButtonTitleChars)
}

type followCheck struct{ base }

func (followCheck) Validate(cfg json.RawMessage) error { return validateFollowGate(cfg) }

// Run reads whether the person follows; the answer rides in Outcome.Followed.
// cfg is not needed for the call.
func (f followCheck) Run(ctx context.Context, r *model.Run, _ json.RawMessage) model.Outcome {
	follows, err := f.m.FollowCheck(ctx, r.IGAccountID, r.ContactIGUserID)
	out := f.classify(r, false, err)
	if err == nil {
		out.Followed = &follows
	}
	return out
}

type followAsk struct{ base }

func (followAsk) Validate(cfg json.RawMessage) error { return validateFollowGate(cfg) }

// Run asks the person to follow, with a Done button.
func (f followAsk) Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome {
	var c followGateConfig
	if decode(cfg, &c) != nil {
		return failBadConfig()
	}
	_, err := f.m.SendDM(ctx, r.IGAccountID, r.ContactIGUserID, meta.Message{
		Text:    c.AskText,
		Buttons: []meta.Button{{Title: c.DoneTitle, Payload: payload(r, model.StepFollowAsk)}},
	})
	return f.classify(r, true, err)
}

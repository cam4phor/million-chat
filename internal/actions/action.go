package actions

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/model"
)

// Action is one step type (design §8.3).
type Action interface {
	Kind() string                       // River job kind and queue name
	Limit() model.LimitKind             // which rate bucket it spends
	WaitsForTap() bool                  // from the step table
	Validate(cfg json.RawMessage) error // checked before publish
	Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome
}

// Set builds the actions over one Meta client.
type Set struct{ m meta.Meta }

func New(m meta.Meta) *Set { return &Set{m: m} }

// ForStep returns the action for a step. follow_check and follow_ask both read
// the follow_gate config; delivery_check reads the greeting config.
func (s *Set) ForStep(step model.Step) Action {
	switch step {
	case model.StepPublicReply:
		return publicReply{base{s.m, step}}
	case model.StepGreeting:
		return greeting{base{s.m, step}}
	case model.StepDeliveryCheck:
		return deliveryCheck{base{s.m, step}}
	case model.StepFollowCheck:
		return followCheck{base{s.m, step}}
	case model.StepFollowAsk:
		return followAsk{base{s.m, step}}
	case model.StepLink:
		return link{base{s.m, step}}
	}
	panic(fmt.Sprintf("actions: unknown step %q", step))
}

// base carries what every action shares. The greeting's table row is the
// private-reply one; the step job picks the send_api row from r.LimitKind.
type base struct {
	m    meta.Meta
	step model.Step
}

func (b base) Kind() string                 { return string(b.step) }
func (b base) Limit() model.LimitKind       { return engine.Row(b.step, false).Bucket }
func (b base) WaitsForTap() bool            { return engine.Row(b.step, false).WaitsForTap }
func (base) Validate(json.RawMessage) error { return nil }

// classify maps a call error to an Outcome; viaSendAPI is false for private
// replies, comment replies and read calls.
func (b base) classify(r *model.Run, viaSendAPI bool, err error) model.Outcome {
	return meta.Classify(b.step, viaSendAPI, r.GreetingResent, err)
}

func payload(r *model.Run, step model.Step) string {
	return fmt.Sprintf("r:%d:%s", r.ID, step)
}

func decode(cfg json.RawMessage, v any) error {
	if err := json.Unmarshal(cfg, v); err != nil {
		return fmt.Errorf("actions: bad step config: %w", err)
	}
	return nil
}

// failBadConfig is the outcome for an unreadable config: the run fails without
// a call. Validate stops this before publish.
func failBadConfig() model.Outcome { return model.Outcome{Kind: "Fail"} }

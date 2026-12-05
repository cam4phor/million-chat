// Package engine holds the step table (design §8.4) and run transitions.
package engine

import (
	"time"

	"github.com/million-chat/mc/internal/model"
)

// StepRow is the bucket and tap rule of one row of the step table.
type StepRow struct {
	Bucket      model.LimitKind
	WaitsForTap bool
}

// Row returns the step table row. windowOpen only matters for the greeting.
func Row(step model.Step, windowOpen bool) StepRow {
	switch step {
	case model.StepGreeting:
		if windowOpen {
			return StepRow{model.LimitSendAPI, false}
		}
		return StepRow{model.LimitPrivateReply, true}
	case model.StepDeliveryCheck:
		return StepRow{model.LimitConvRead, false}
	case model.StepPublicReply:
		return StepRow{model.LimitCommentReply, false}
	case model.StepFollowCheck:
		return StepRow{model.LimitProfileRead, false}
	case model.StepFollowAsk:
		return StepRow{model.LimitSendAPI, true}
	default: // link
		return StepRow{model.LimitSendAPI, false}
	}
}

// Deadline is the §8.4 Deadline column. A run in Waiting uses the button
// lifetime. A greeting is on the window-open row when its limit_kind is
// send_api. A missing window yields the zero time (already passed).
//
// A follow check has no slot deadline of its own: it waits for a
// profile_read slot until the window closes, so a busy bucket never counts
// as "not following" (review item 1, 6 Dec 2026).
func Deadline(step model.Step, r model.Run, c model.Contact, commentedAt time.Time) time.Time {
	if r.State == model.StateWaiting {
		if r.ButtonSentAt == nil {
			return time.Time{}
		}
		return r.ButtonSentAt.Add(ButtonLifetime)
	}
	switch step {
	case model.StepPublicReply:
		return r.DueAt.Add(PublicReplySlot)
	case model.StepGreeting:
		if r.LimitKind != model.LimitSendAPI {
			return commentedAt.Add(GreetingDeadline)
		}
	}
	if c.WindowUntil == nil {
		return time.Time{}
	}
	return *c.WindowUntil
}

// NextStep returns the step after cur. follow_gate expands to follow_check,
// then follow_ask if followed is false or nil. false means the run is Done.
func NextStep(specs []model.StepSpec, cur model.Step, followed *bool) (model.Step, bool) {
	switch cur {
	case model.StepDeliveryCheck:
		return nextAfter(specs, model.StepGreeting)
	case model.StepFollowCheck:
		if followed == nil || !*followed {
			return model.StepFollowAsk, true
		}
		return nextAfter(specs, model.StepFollowCheck)
	}
	return nextAfter(specs, cur)
}

// nextAfter finds the spec that expands to cur (follow_check and follow_ask
// both come from follow_gate) and returns the first step of the next spec.
func nextAfter(specs []model.StepSpec, cur model.Step) (model.Step, bool) {
	for i, s := range specs {
		if expandsTo(s.Kind, cur) {
			if i+1 >= len(specs) {
				return "", false
			}
			return firstStep(specs[i+1].Kind), true
		}
	}
	return "", false
}

func expandsTo(kind string, step model.Step) bool {
	if kind == "follow_gate" {
		return step == model.StepFollowCheck || step == model.StepFollowAsk
	}
	return kind == string(step)
}

func firstStep(kind string) model.Step {
	if kind == "follow_gate" {
		return model.StepFollowCheck
	}
	return model.Step(kind)
}

// FirstStep returns the first expanded step of specs; false if specs is empty.
func FirstStep(specs []model.StepSpec) (model.Step, bool) {
	if len(specs) == 0 {
		return "", false
	}
	return firstStep(specs[0].Kind), true
}

package meta

import (
	"errors"
	"strings"

	"github.com/million-chat/mc/internal/model"
)

// Classify turns a Meta call's error into an Outcome, row by row from design
// §8.7. viaSendAPI says whether the greeting went by the Send API (window open)
// rather than as a private reply; greetingResent is runs.greeting_resent. Code
// and Subcode are copied into the Outcome for the ledger and for Apply (368 and
// 190 both PauseAccount; Apply tells them apart by Code). Message text is only
// read for the code -1 "already has a reply" case.
func Classify(step model.Step, viaSendAPI, greetingResent bool, err error) model.Outcome {
	if err == nil {
		return model.Outcome{Kind: "Next"}
	}
	// The token could not be loaded, so no request left: nothing was sent and
	// the result is known. Never Uncertain (design §4.2 Delivery).
	var ns *NotSentError
	if errors.As(err, &ns) {
		if ns.Retryable {
			return model.Outcome{Kind: "Retry"}
		}
		return model.Outcome{Kind: "Fail"}
	}
	var ge *GraphError
	if !errors.As(err, &ge) {
		// A transport error never reached Graph: same row as a timeout.
		ge = &GraphError{}
	}
	out := model.Outcome{Code: ge.Code, Subcode: ge.Subcode}
	privateReplyGreeting := step == model.StepGreeting && !viaSendAPI

	switch ge.Code {
	case 4, 17, 32, 613, 80002:
		out.Kind = "Throttle"
	case -1:
		if privateReplyGreeting && strings.Contains(strings.ToLower(ge.Message), "already has a reply") {
			out.Kind = "Next" // treat as sent
		} else {
			out.Kind = "Fail"
		}
	case 368, 190:
		out.Kind = "PauseAccount"
	case 1, 2:
		out.Kind = transient(step, viaSendAPI, greetingResent)
	case 0:
		if ge.HTTPStatus == 0 || ge.HTTPStatus >= 500 {
			out.Kind = transient(step, viaSendAPI, greetingResent)
		} else {
			out.Kind = "Fail"
		}
	default:
		// 100/2534001, 100/2534014, 551 (person unavailable), 10, 200, 230
		// (permission) and any other code all fail the run.
		out.Kind = "Fail"
	}
	return out
}

// transient is the §8.7 outcome for codes 1 and 2, HTTP 5xx and timeouts.
func transient(step model.Step, viaSendAPI, greetingResent bool) string {
	switch {
	case step == model.StepFollowCheck || step == model.StepDeliveryCheck: // read calls
		return "Retry"
	case step == model.StepGreeting && !viaSendAPI:
		return "Retry"
	case step == model.StepGreeting && !greetingResent:
		return "Check"
	default:
		// Other Send API message; the public reply also lands here, since a
		// retry could post it twice (engine.Apply moves a public reply on
		// after Uncertain or Fail: it is best-effort, R44).
		return "Uncertain"
	}
}

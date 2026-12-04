package meta_test

import (
	"errors"
	"testing"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/model"
)

func gerr(code, sub int, msg string) error {
	return &meta.GraphError{HTTPStatus: 400, Code: code, Subcode: sub, Message: msg}
}

// One case per row of design §8.7, plus the branches inside each row.
func TestClassify(t *testing.T) {
	timeout := &meta.GraphError{HTTPStatus: 0, Code: 0}
	http502 := &meta.GraphError{HTTPStatus: 502, Code: 0}
	cases := []struct {
		name       string
		step       model.Step
		viaSendAPI bool
		resent     bool
		err        error
		want       string
	}{
		{"nil error", model.StepLink, true, false, nil, "Next"},
		{"throttle 4", model.StepGreeting, false, false, gerr(4, 0, ""), "Throttle"},
		{"throttle 17", model.StepLink, true, false, gerr(17, 0, ""), "Throttle"},
		{"throttle 32", model.StepFollowCheck, false, false, gerr(32, 0, ""), "Throttle"},
		{"throttle 613", model.StepPublicReply, false, false, gerr(613, 0, ""), "Throttle"},
		{"throttle 80002", model.StepLink, true, false, gerr(80002, 7, ""), "Throttle"},
		{"-1 already has a reply, greeting private reply", model.StepGreeting, false, false,
			gerr(-1, 0, "This comment already has a reply from this account"), "Next"},
		{"-1 already has a reply, greeting via Send API", model.StepGreeting, true, false,
			gerr(-1, 0, "already has a reply"), "Fail"},
		{"-1 other text", model.StepGreeting, false, false, gerr(-1, 0, "unknown"), "Fail"},
		{"100/2534014 person unavailable", model.StepLink, true, false, gerr(100, 2534014, ""), "Fail"},
		{"100/2534001 person unavailable", model.StepGreeting, false, false, gerr(100, 2534001, ""), "Fail"},
		{"368 temporary block", model.StepGreeting, false, false, gerr(368, 0, ""), "PauseAccount"},
		{"190 token", model.StepLink, true, false, gerr(190, 460, ""), "PauseAccount"},
		{"10 permission", model.StepLink, true, false, gerr(10, 0, ""), "Fail"},
		{"200 permission", model.StepLink, true, false, gerr(200, 0, ""), "Fail"},
		{"230 permission", model.StepLink, true, false, gerr(230, 0, ""), "Fail"},
		{"551 person unavailable", model.StepFollowAsk, true, false, gerr(551, 0, ""), "Fail"},
		{"1 greeting private reply", model.StepGreeting, false, false, gerr(1, 0, ""), "Retry"},
		{"2 greeting private reply", model.StepGreeting, false, false, gerr(2, 0, ""), "Retry"},
		{"1 greeting Send API not re-sent", model.StepGreeting, true, false, gerr(1, 0, ""), "Check"},
		{"1 greeting Send API re-sent", model.StepGreeting, true, true, gerr(1, 0, ""), "Uncertain"},
		{"1 link", model.StepLink, true, false, gerr(1, 0, ""), "Uncertain"},
		{"1 follow ask", model.StepFollowAsk, true, false, gerr(1, 0, ""), "Uncertain"},
		{"1 follow check (read)", model.StepFollowCheck, false, false, gerr(1, 0, ""), "Retry"},
		{"2 delivery check (read)", model.StepDeliveryCheck, false, false, gerr(2, 0, ""), "Retry"},
		{"timeout link", model.StepLink, true, false, timeout, "Uncertain"},
		{"timeout greeting private reply", model.StepGreeting, false, false, timeout, "Retry"},
		{"5xx greeting Send API", model.StepGreeting, true, false, http502, "Check"},
		{"5xx follow check", model.StepFollowCheck, false, false, http502, "Retry"},
		{"HTTP 4xx with no Graph code", model.StepLink, true, false, &meta.GraphError{HTTPStatus: 404}, "Fail"},
		{"any other code 999", model.StepLink, true, false, gerr(999, 0, ""), "Fail"},
		{"token unusable, nothing sent (link)", model.StepLink, true, false, &meta.NotSentError{Err: errors.New("no token")}, "Fail"},
		{"token unusable, nothing sent (greeting)", model.StepGreeting, true, false, &meta.NotSentError{Err: errors.New("no token")}, "Fail"},
		{"token load failed, retryable (link)", model.StepLink, true, false, &meta.NotSentError{Err: errors.New("db"), Retryable: true}, "Retry"},
		{"token load failed, retryable (greeting)", model.StepGreeting, true, false, &meta.NotSentError{Err: errors.New("db"), Retryable: true}, "Retry"},
		{"non-Graph error counts as timeout", model.StepLink, true, false, errors.New("connection reset"), "Uncertain"},
		// R44: Classify keeps describing the call; engine.Apply moves a public
		// reply on after either.
		{"timeout public reply", model.StepPublicReply, false, false, timeout, "Uncertain"},
		{"10 public reply", model.StepPublicReply, false, false, gerr(10, 0, ""), "Fail"},
		{"368 public reply", model.StepPublicReply, false, false, gerr(368, 0, ""), "PauseAccount"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := meta.Classify(c.step, c.viaSendAPI, c.resent, c.err)
			if got.Kind != c.want {
				t.Fatalf("Classify = %q, want %q", got.Kind, c.want)
			}
			var ge *meta.GraphError
			if errors.As(c.err, &ge) && (got.Code != ge.Code || got.Subcode != ge.Subcode) {
				t.Fatalf("Code/Subcode = %d/%d, want %d/%d", got.Code, got.Subcode, ge.Code, ge.Subcode)
			}
		})
	}
}

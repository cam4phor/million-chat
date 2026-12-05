// Package model holds the shared types. It imports nothing internal.
package model

import (
	"encoding/json"
	"time"
)

type Step string

const (
	StepPublicReply   Step = "public_reply"
	StepGreeting      Step = "greeting"
	StepDeliveryCheck Step = "delivery_check"
	StepFollowCheck   Step = "follow_check"
	StepFollowAsk     Step = "follow_ask"
	StepLink          Step = "link"
)

type State string

const (
	StateQueued     State = "Queued"
	StateHeld       State = "Held"
	StateDispatched State = "Dispatched"
	StateCalling    State = "Calling"
	StateWaiting    State = "Waiting"
	StateDone       State = "Done"
	StateFailed     State = "Failed"
	StateExpired    State = "Expired"
)

type LimitKind string

const (
	LimitPrivateReply LimitKind = "private_reply"
	LimitSendAPI      LimitKind = "send_api"
	LimitCommentReply LimitKind = "comment_reply"
	LimitProfileRead  LimitKind = "profile_read"
	LimitConvRead     LimitKind = "conv_read"
	LimitAll          LimitKind = "all"
)

// StepSpec is one entry of runs.steps. Kind is "public_reply", "greeting",
// "follow_gate" or "link".
type StepSpec struct {
	Kind   string          `json:"kind"`
	Config json.RawMessage `json:"config"`
}

// Outcome is the result of a step call. Kind is one of: Next Done Skip Throttle
// PauseAccount Retry Check ResendGreeting Uncertain Fail.
type Outcome struct {
	Kind     string
	Code     int
	Subcode  int
	Followed *bool
}

type Contact struct {
	ID, IGAccountID int64
	IGUserID        string
	WindowUntil     *time.Time
}

type RunStep struct {
	RunID   int64
	Step    Step
	Attempt int
	State   string
	Code    int
	Subcode int
	DoneAt  time.Time
}

type Run struct {
	ID             int64
	WorkflowID     int64
	CommentID      *string
	Steps          []StepSpec
	IGAccountID    int64
	ContactID      int64
	Origin         string
	State          State
	Step           Step
	Attempt        int
	GreetingResent bool
	LimitKind      LimitKind
	CreatedAt      time.Time
	DueAt          time.Time
	CallStartedAt  *time.Time
	ButtonSentAt   *time.Time
	ExpiredBy      string // "", "deadline", "unpublish", "not_following"

	// Loaded by T4a, not columns of runs (R23, R27). GreetingSentFrom is
	// the earliest time an uncertain greeting can have been sent: the done_at
	// of the latest uncertain greeting row minus the Meta call deadline.
	ContactIGUserID  string
	CommentedAt      *time.Time
	GreetingSentFrom *time.Time
}

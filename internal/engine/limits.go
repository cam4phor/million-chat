package engine

import (
	"time"

	"github.com/million-chat/mc/internal/store"
)

// Rates and timings from design §3.2 and §8.6. They are variables so that
// internal/limits can install values from limits.yaml (design §9.4) once at
// startup; the initial values here must equal the embedded limits.yaml, which
// internal/limits tests. Do not assign to them anywhere else.
var (
	PrivateReplyStartPerHour = 110 // the pace the live account already runs at
	PrivateReplyRampPerHour  = 50 // added per 24 busy hours
	PrivateReplyCeilingHour  = 750
	PrivateReplyFloorHour    = 100
	RampHoldAfterThrottle    = 24 * time.Hour // no climb for this long after a throttle
	SendAPIPerSecond         = 100
	CommentReplyPerHour      = 120 // above the live account's 109/h peak
	ProfileReadPerHour       = 200
	ConvReadPerSecond        = 2

	WindowMargin        = 23 * time.Hour
	GreetingDeadline    = 156 * time.Hour // 6.5 days
	ButtonLifetime      = 7 * 24 * time.Hour
	PublicReplySlot     = 60 * time.Second
	FollowCheckSlot     = 5 * time.Second
	DeliveryCheckWait   = 30 * time.Second
	ThrottleBackoff     = 90 * time.Second
	ThrottleBackoffMax  = 600 * time.Second
	Code368Pause        = 24 * time.Hour
	RepeatCommentResend = time.Hour

	// R25(b)-(c): Retry backoff is 30 s × 2^(attempt−1), capped at 10 min.
	RetryBackoff    = 30 * time.Second
	RetryBackoffMax = 10 * time.Minute

	// A step is retried at most MaxRetries times since it was entered; the
	// next Retry becomes Fail with the call's code (S35, R46).
	MaxRetries = 6
)

// Fixed code paths and timings that §9.4 does not name stay constants.
const (
	StuckAfter       = 2 * time.Minute // Dispatched/Calling
	MetaCallDeadline = 30 * time.Second

	// Code 190 pauses the account until the token is refreshed or the
	// account reconnected; "until" is this far ahead.
	AccountPauseUntilReconnect = store.AccountPauseUntilReconnect

	// R45: T4b runs on the job context without its cancel, bounded by this.
	FinishTimeout = 10 * time.Second
)

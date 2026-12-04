package engine

import "time"

// Rates and timings from design §3.2 and §8.6.
const (
	PrivateReplyStartPerHour = 200
	PrivateReplyRampPerHour  = 50 // added per 24 busy hours
	PrivateReplyCeilingHour  = 750
	PrivateReplyFloorHour    = 100
	RampHoldAfterThrottle    = 24 * time.Hour // no climb for this long after a throttle
	SendAPIPerSecond         = 100
	CommentReplyPerHour      = 80
	ProfileReadPerHour       = 200
	ConvReadPerSecond        = 2

	WindowMargin        = 23 * time.Hour
	GreetingDeadline    = 156 * time.Hour // 6.5 days
	ButtonLifetime      = 7 * 24 * time.Hour
	PublicReplySlot     = 60 * time.Second
	FollowCheckSlot     = 5 * time.Second
	DeliveryCheckWait   = 30 * time.Second
	StuckAfter          = 2 * time.Minute // Dispatched/Calling
	ThrottleBackoff     = 90 * time.Second
	ThrottleBackoffMax  = 600 * time.Second
	Code368Pause        = 24 * time.Hour
	RepeatCommentResend = time.Hour
	MetaCallDeadline    = 30 * time.Second

	// R25(b)-(c): Retry backoff is 30 s × 2^(attempt−1), capped at 10 min.
	// Code 190 pauses the account until the token is refreshed or the
	// account reconnected; "until" is this far ahead.
	RetryBackoff               = 30 * time.Second
	RetryBackoffMax            = 10 * time.Minute
	AccountPauseUntilReconnect = 100 * 365 * 24 * time.Hour

	// A step is retried at most MaxRetries times since it was entered; the
	// next Retry becomes Fail with the call's code (S35, R46).
	MaxRetries = 6

	// R45: T4b runs on the job context without its cancel, bounded by this.
	FinishTimeout = 10 * time.Second
)

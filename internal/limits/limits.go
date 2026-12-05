// Package limits loads the rate and timing numbers of design §9.4 from a YAML
// file and installs them into the engine's tunables.
package limits

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/store"
)

//go:embed limits.yaml
var embedded []byte

// Limits holds every tunable of engine/limits.go that §9.4 names.
type Limits struct {
	PrivateReplyStartPerHour int
	PrivateReplyRampPerHour  int
	PrivateReplyCeilingHour  int
	PrivateReplyFloorHour    int
	SendAPIPerSecond         int
	CommentReplyPerHour      int
	ProfileReadPerHour       int
	ConvReadPerSecond        int

	RampHoldAfterThrottle time.Duration
	WindowMargin          time.Duration
	GreetingDeadline      time.Duration
	ButtonLifetime        time.Duration
	PublicReplySlot       time.Duration
	FollowCheckSlot       time.Duration
	DeliveryCheckWait     time.Duration
	ThrottleBackoff       time.Duration
	ThrottleBackoffMax    time.Duration
	Code368Pause          time.Duration
	RepeatCommentResend   time.Duration
	RetryBackoff          time.Duration
	RetryBackoffMax       time.Duration
	MaxRetries            int

	Retention Retention
}

// Retention holds the ages of design §4.2. Each is how old a row must be
// before the hourly retention job removes it.
type Retention struct {
	CommentPayload time.Duration // comments.payload is set to NULL
	Comments       time.Duration // comments no run points at
	Runs           time.Duration // runs in an end state; run_steps go with them
	RunEvents      time.Duration // run_events, even of a run that is kept
	DeadLetters    time.Duration
	Contacts       time.Duration // since last_run_at, with no runs left
	MessageDedup   time.Duration
	OAuthStates    time.Duration
	LoginFailures  time.Duration
	SessionsIdle   time.Duration // since last_seen_at
}

// MaxPrivateReplyCeiling is Meta's hard private-reply limit per hour.
const MaxPrivateReplyCeiling = 750

// file is the YAML shape, grouped by bucket. Durations stay strings until
// validation so errors can name the key.
type file struct {
	PrivateReply struct {
		Start   int `yaml:"start_per_hour"`
		Ramp    int `yaml:"ramp_per_hour"`
		Ceiling int `yaml:"ceiling_per_hour"`
		Floor   int `yaml:"floor_per_hour"`
	} `yaml:"private_reply"`
	SendAPI struct {
		PerSecond int `yaml:"per_second"`
	} `yaml:"send_api"`
	CommentReply struct {
		PerHour int `yaml:"per_hour"`
	} `yaml:"comment_reply"`
	ProfileRead struct {
		PerHour int `yaml:"per_hour"`
	} `yaml:"profile_read"`
	ConvRead struct {
		PerSecond int `yaml:"per_second"`
	} `yaml:"conv_read"`
	Timings struct {
		RampHold         string `yaml:"ramp_hold_after_throttle"`
		WindowMargin     string `yaml:"window_margin"`
		GreetingDeadline string `yaml:"greeting_deadline"`
		ButtonLifetime   string `yaml:"button_lifetime"`
		PublicReplySlot  string `yaml:"public_reply_slot"`
		FollowCheckSlot  string `yaml:"follow_check_slot"`
		DeliveryCheck    string `yaml:"delivery_check_wait"`
		ThrottleBackoff  string `yaml:"throttle_backoff"`
		ThrottleMax      string `yaml:"throttle_backoff_max"`
		Code368Pause     string `yaml:"code_368_pause"`
		RepeatResend     string `yaml:"repeat_comment_resend"`
		RetryBackoff     string `yaml:"retry_backoff"`
		RetryBackoffMax  string `yaml:"retry_backoff_max"`
		MaxRetries       int    `yaml:"max_retries"`
	} `yaml:"timings"`
	Retention struct {
		CommentPayload string `yaml:"comment_payload"`
		Comments       string `yaml:"comments"`
		Runs           string `yaml:"runs"`
		RunEvents      string `yaml:"run_events"`
		DeadLetters    string `yaml:"dead_letters"`
		Contacts       string `yaml:"contacts"`
		MessageDedup   string `yaml:"message_dedup"`
		OAuthStates    string `yaml:"oauth_states"`
		LoginFailures  string `yaml:"login_failures"`
		SessionsIdle   string `yaml:"sessions_idle"`
	} `yaml:"retention"`
}

// decode overlays src onto f, rejecting unknown keys. An empty document is
// valid and changes nothing.
func decode(src []byte, f *file) error {
	dec := yaml.NewDecoder(bytes.NewReader(src))
	dec.KnownFields(true)
	if err := dec.Decode(f); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// convert validates f and builds the Limits, naming the offending key.
func (f *file) convert() (Limits, error) {
	var errs []error
	rate := func(key string, v int) int {
		if v <= 0 {
			errs = append(errs, fmt.Errorf("%s must be greater than 0", key))
		}
		return v
	}
	dur := func(key, s string) time.Duration {
		d, err := time.ParseDuration(s)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s must be a duration such as 90s or 24h", key))
			return 0
		}
		if d <= 0 {
			errs = append(errs, fmt.Errorf("%s must be greater than 0", key))
		}
		return d
	}
	pr, t, rt := &f.PrivateReply, &f.Timings, &f.Retention
	l := Limits{
		PrivateReplyStartPerHour: rate("private_reply.start_per_hour", pr.Start),
		PrivateReplyRampPerHour:  rate("private_reply.ramp_per_hour", pr.Ramp),
		PrivateReplyCeilingHour:  rate("private_reply.ceiling_per_hour", pr.Ceiling),
		PrivateReplyFloorHour:    rate("private_reply.floor_per_hour", pr.Floor),
		SendAPIPerSecond:         rate("send_api.per_second", f.SendAPI.PerSecond),
		CommentReplyPerHour:      rate("comment_reply.per_hour", f.CommentReply.PerHour),
		ProfileReadPerHour:       rate("profile_read.per_hour", f.ProfileRead.PerHour),
		ConvReadPerSecond:        rate("conv_read.per_second", f.ConvRead.PerSecond),

		RampHoldAfterThrottle: dur("timings.ramp_hold_after_throttle", t.RampHold),
		WindowMargin:          dur("timings.window_margin", t.WindowMargin),
		GreetingDeadline:      dur("timings.greeting_deadline", t.GreetingDeadline),
		ButtonLifetime:        dur("timings.button_lifetime", t.ButtonLifetime),
		PublicReplySlot:       dur("timings.public_reply_slot", t.PublicReplySlot),
		FollowCheckSlot:       dur("timings.follow_check_slot", t.FollowCheckSlot),
		DeliveryCheckWait:     dur("timings.delivery_check_wait", t.DeliveryCheck),
		ThrottleBackoff:       dur("timings.throttle_backoff", t.ThrottleBackoff),
		ThrottleBackoffMax:    dur("timings.throttle_backoff_max", t.ThrottleMax),
		Code368Pause:          dur("timings.code_368_pause", t.Code368Pause),
		RepeatCommentResend:   dur("timings.repeat_comment_resend", t.RepeatResend),
		RetryBackoff:          dur("timings.retry_backoff", t.RetryBackoff),
		RetryBackoffMax:       dur("timings.retry_backoff_max", t.RetryBackoffMax),
		MaxRetries:            rate("timings.max_retries", t.MaxRetries),

		Retention: Retention{
			CommentPayload: dur("retention.comment_payload", rt.CommentPayload),
			Comments:       dur("retention.comments", rt.Comments),
			Runs:           dur("retention.runs", rt.Runs),
			RunEvents:      dur("retention.run_events", rt.RunEvents),
			DeadLetters:    dur("retention.dead_letters", rt.DeadLetters),
			Contacts:       dur("retention.contacts", rt.Contacts),
			MessageDedup:   dur("retention.message_dedup", rt.MessageDedup),
			OAuthStates:    dur("retention.oauth_states", rt.OAuthStates),
			LoginFailures:  dur("retention.login_failures", rt.LoginFailures),
			SessionsIdle:   dur("retention.sessions_idle", rt.SessionsIdle),
		},
	}
	if pr.Ceiling > MaxPrivateReplyCeiling {
		errs = append(errs, fmt.Errorf("private_reply.ceiling_per_hour must be at most %d", MaxPrivateReplyCeiling))
	}
	if pr.Start > pr.Ceiling {
		errs = append(errs, errors.New("private_reply.start_per_hour must be at most private_reply.ceiling_per_hour"))
	}
	if pr.Floor > pr.Start {
		errs = append(errs, errors.New("private_reply.floor_per_hour must be at most private_reply.start_per_hour"))
	}
	if err := errors.Join(errs...); err != nil {
		return Limits{}, err
	}
	return l, nil
}

func defaults() file {
	var f file
	if err := decode(embedded, &f); err != nil {
		panic("limits: embedded limits.yaml: " + err.Error())
	}
	return f
}

// Default returns the values of the embedded limits.yaml.
func Default() Limits {
	f := defaults()
	l, err := f.convert()
	if err != nil {
		panic("limits: embedded limits.yaml: " + err.Error())
	}
	return l
}

// Load reads path and overlays it on the defaults, so a partial file is
// valid. Errors name the file and the key, never the file's content.
func Load(path string) (Limits, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return Limits{}, fmt.Errorf("limits file %s: %w", path, errors.Unwrap(err))
	}
	f := defaults()
	if err := decode(src, &f); err != nil {
		return Limits{}, fmt.Errorf("limits file %s: %w", path, err)
	}
	l, err := f.convert()
	if err != nil {
		return Limits{}, fmt.Errorf("limits file %s: %w", path, err)
	}
	return l, nil
}

// Apply installs l into the engine's tunables. Call it once, before wiring;
// the engine reads the variables unsynchronised.
func Apply(l Limits) {
	engine.PrivateReplyStartPerHour = l.PrivateReplyStartPerHour
	engine.PrivateReplyRampPerHour = l.PrivateReplyRampPerHour
	engine.PrivateReplyCeilingHour = l.PrivateReplyCeilingHour
	engine.PrivateReplyFloorHour = l.PrivateReplyFloorHour
	engine.SendAPIPerSecond = l.SendAPIPerSecond
	engine.CommentReplyPerHour = l.CommentReplyPerHour
	engine.ProfileReadPerHour = l.ProfileReadPerHour
	engine.ConvReadPerSecond = l.ConvReadPerSecond
	engine.RampHoldAfterThrottle = l.RampHoldAfterThrottle
	engine.WindowMargin = l.WindowMargin
	engine.GreetingDeadline = l.GreetingDeadline
	engine.ButtonLifetime = l.ButtonLifetime
	engine.PublicReplySlot = l.PublicReplySlot
	engine.FollowCheckSlot = l.FollowCheckSlot
	engine.DeliveryCheckWait = l.DeliveryCheckWait
	engine.ThrottleBackoff = l.ThrottleBackoff
	engine.ThrottleBackoffMax = l.ThrottleBackoffMax
	engine.Code368Pause = l.Code368Pause
	engine.RepeatCommentResend = l.RepeatCommentResend
	engine.RetryBackoff = l.RetryBackoff
	engine.RetryBackoffMax = l.RetryBackoffMax
	engine.MaxRetries = l.MaxRetries
	store.Rates = store.BucketRates{
		PrivateReplyStart:   float64(l.PrivateReplyStartPerHour),
		PrivateReplyCeiling: float64(l.PrivateReplyCeilingHour),
		SendAPI:             float64(l.SendAPIPerSecond * 3600),
		CommentReply:        float64(l.CommentReplyPerHour),
		ProfileRead:         float64(l.ProfileReadPerHour),
		ConvRead:            float64(l.ConvReadPerSecond * 3600),
	}
}

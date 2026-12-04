// Package meta is the boundary to the Instagram Graph API: the Meta interface,
// the shapes it sends and returns, and Classify (design §8.7).
package meta

import (
	"context"
	"fmt"
	"time"
)

// Meta is every Instagram call the engine makes. acct is ig_accounts.id.
type Meta interface {
	PrivateReply(ctx context.Context, acct int64, commentID string, m Message) (Result, error)
	SendDM(ctx context.Context, acct int64, igUserID string, m Message) (Result, error)
	PublicReply(ctx context.Context, acct int64, commentID, text string) (Result, error)
	FollowCheck(ctx context.Context, acct int64, igUserID string) (follows bool, err error)
	RecentOutgoing(ctx context.Context, acct int64, igUserID string, since time.Time) ([]string, error) // texts
	ListComments(ctx context.Context, acct int64, mediaID string, since time.Time) ([]Comment, error)
	SubscribedApps(ctx context.Context, acct int64) (bool, error)
	Subscribe(ctx context.Context, acct int64) error
}

// Message is one DM: text, optional postback buttons, optional cards (reel picker).
type Message struct {
	Text    string
	Buttons []Button
	Cards   []Card
}

// Button is a postback button; Payload comes back in the tap webhook.
type Button struct {
	Title   string
	Payload string
}

// Card is one element of a generic template (one reel in the reel picker).
type Card struct {
	Title    string
	Subtitle string
	ImageURL string
	Buttons  []Button
}

type Result struct{ MessageID string }

// Comment is one comment as Meta lists it (backfill, §8.8).
type Comment struct {
	ID          string
	MediaID     string
	FromID      string // commenter's ig_user_id
	Text        string
	CommentedAt time.Time
}

// GraphError is a failed call. A timeout, or an HTTP 5xx with no Graph error
// body, has Code 0 and HTTPStatus 0 (timeout) or the 5xx status.
type GraphError struct {
	HTTPStatus int
	Code       int
	Subcode    int
	Message    string
}

func (e *GraphError) Error() string {
	if e.Code == 0 {
		if e.HTTPStatus == 0 {
			return "meta: timeout"
		}
		return fmt.Sprintf("meta: http %d", e.HTTPStatus)
	}
	return fmt.Sprintf("meta: code %d subcode %d (http %d): %s", e.Code, e.Subcode, e.HTTPStatus, e.Message)
}

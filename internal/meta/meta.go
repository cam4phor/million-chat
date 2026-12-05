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

// NotSentError is a call that never left: the account's token could not be
// loaded, so no request was made and the outcome is known (not uncertain).
// Retryable is true for a transient load failure (a database error) and false
// when the token is missing or unreadable (LoadToken has already paused an
// account whose token cannot be decrypted).
type NotSentError struct {
	Err       error
	Retryable bool
}

func (e *NotSentError) Error() string { return "meta: not sent: " + e.Err.Error() }
func (e *NotSentError) Unwrap() error { return e.Err }

// Accounts is the Instagram Login and account-reading half of the Graph
// client: OAuth, token refresh, profile and reel listing (design §8.9).
type Accounts interface {
	AuthorizeURL(state, redirectURI string) string
	// ExchangeCode does the short-lived code exchange, then the long-lived one.
	ExchangeCode(ctx context.Context, code, redirectURI string) (TokenGrant, error)
	RefreshToken(ctx context.Context, token string) (TokenGrant, error)
	Me(ctx context.Context, token string) (Profile, error)
	// ListReels returns one page of the account's reels; next is "" on the last page.
	ListReels(ctx context.Context, acct int64, after string) (reels []Reel, next string, err error)
}

// Pages is Facebook Login for linking the Facebook Page of a connected
// Instagram account. DMs then go out with the Page token, which Meta meters
// per Page instead of per Instagram account.
type Pages interface {
	PageAuthorizeURL(state, redirectURI string) string
	// ExchangePages trades the code for a long-lived user token and lists
	// the Pages that user manages, each with its Page token. The user token
	// is not returned or kept.
	ExchangePages(ctx context.Context, code, redirectURI string) ([]Page, error)
}

// Page is a Facebook Page and the Instagram account linked to it (IGUserID
// "" if none) with that account's username and picture.
type Page struct {
	ID, Name, Token, IGUserID string
	IGUsername, IGPictureURL  string
}

// Reel is one reel as listed for the reel picker.
type Reel struct {
	ID, Caption, MediaType, ThumbnailURL, Permalink string
	Timestamp                                       time.Time
}

// Profile is the connected Instagram account.
type Profile struct {
	IGUserID, Username, PictureURL string
}

// TokenGrant is a long-lived access token and when it expires.
type TokenGrant struct {
	Token     string
	ExpiresAt time.Time
}

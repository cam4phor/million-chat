package graph

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/million-chat/mc/internal/meta"
)

// maxCommentPages is a safety cap on one ListComments walk, so a feed that
// never reaches `since` cannot loop forever. Meta lists newest first, so a
// walk normally stops long before it.
const maxCommentPages = 50

const subscribedFields = "comments,messages,messaging_postbacks"

var errForeignNext = errors.New("graph: paging.next points outside GraphBase")

// get is an authenticated GET of {GraphBase}/{Version}/{path}?query.
func (c *Client) get(ctx context.Context, kind string, acct int64, path func(cr Cred) string, q url.Values) ([]byte, error) {
	return c.authed(ctx, kind, http.MethodGet, acct, func(cr Cred) string { return c.versionedFor(cr, path(cr)) + "?" + q.Encode() }, "", nil)
}

// getNext follows a paging.next URL, but only one on the account's own Graph
// host, so the bearer token never goes elsewhere.
func (c *Client) getNext(ctx context.Context, kind string, acct int64, next string) ([]byte, error) {
	n, err := url.Parse(next)
	if err != nil {
		return nil, errForeignNext
	}
	return c.authed(ctx, kind, http.MethodGet, acct, func(cr Cred) string {
		b, err := url.Parse(c.base(cr))
		if err != nil || n.Scheme != b.Scheme || n.Host != b.Host {
			return ""
		}
		return next
	}, "", nil)
}

// parseTime reads Meta's timestamps ("2026-12-04T10:00:00+0000").
// ok is false for a missing or malformed timestamp: the caller must not guess.
func parseTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04:05-0700", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// FollowCheck reports whether the user follows the account.
func (c *Client) FollowCheck(ctx context.Context, acct int64, igUserID string) (bool, error) {
	raw, err := c.get(ctx, "follow_check", acct, func(Cred) string { return igUserID },
		url.Values{"fields": {"is_user_follow_business"}})
	if err != nil {
		return false, err
	}
	var b struct {
		Follows bool `json:"is_user_follow_business"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, &meta.GraphError{}
	}
	return b.Follows, nil
}

// RecentOutgoing returns the texts the account itself sent to igUserID at or
// after since.
func (c *Client) RecentOutgoing(ctx context.Context, acct int64, igUserID string, since time.Time) ([]string, error) {
	var self string
	raw, err := c.get(ctx, "recent_outgoing", acct, func(cr Cred) string { self = cr.IGUserID; return owner(cr) + "/conversations" },
		url.Values{"platform": {"instagram"}, "user_id": {igUserID}, "fields": {"messages.limit(10){message,from,created_time}"}})
	if err != nil {
		return nil, err
	}
	var b struct {
		Data []struct {
			Messages struct {
				Data []struct {
					Message string `json:"message"`
					From    struct {
						ID string `json:"id"`
					} `json:"from"`
					CreatedTime string `json:"created_time"`
				} `json:"data"`
			} `json:"messages"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, &meta.GraphError{}
	}
	var texts []string
	for _, conv := range b.Data {
		for _, m := range conv.Messages.Data {
			if m.From.ID != self || m.Message == "" {
				continue
			}
			at, ok := parseTime(m.CreatedTime)
			if !ok {
				return nil, &meta.GraphError{} // unknown: the caller retries
			}
			if !at.Before(since) {
				texts = append(texts, m.Message)
			}
		}
	}
	return texts, nil
}

// ListComments returns the media's comments at or after since. Meta lists
// newest first, so the walk stops at the first older comment (or after
// maxCommentPages pages).
func (c *Client) ListComments(ctx context.Context, acct int64, mediaID string, since time.Time) ([]meta.Comment, error) {
	var out []meta.Comment
	raw, err := c.get(ctx, "list_comments", acct, func(Cred) string { return mediaID + "/comments" },
		url.Values{"fields": {"id,text,timestamp,from"}})
	for page := 1; ; page++ {
		if err != nil {
			return nil, err
		}
		var b struct {
			Data []struct {
				ID        string `json:"id"`
				Text      string `json:"text"`
				Timestamp string `json:"timestamp"`
				From      struct {
					ID string `json:"id"`
				} `json:"from"`
			} `json:"data"`
			Paging struct {
				Next string `json:"next"`
			} `json:"paging"`
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, &meta.GraphError{}
		}
		for _, d := range b.Data {
			at, ok := parseTime(d.Timestamp)
			if !ok {
				return nil, &meta.GraphError{} // unknown: the caller retries
			}
			if at.Before(since) {
				return out, nil
			}
			out = append(out, meta.Comment{ID: d.ID, MediaID: mediaID, FromID: d.From.ID, Text: d.Text, CommentedAt: at})
		}
		if b.Paging.Next == "" || page >= maxCommentPages {
			return out, nil
		}
		raw, err = c.getNext(ctx, "list_comments", acct, b.Paging.Next)
	}
}

// fbSubscribedFields are the Page fields a Facebook Login account subscribes;
// its Instagram webhook fields are set on the app itself.
const fbSubscribedFields = "feed"

// owner is the node that holds the account's conversations and webhook
// subscription: the Instagram account, or its Page under Facebook Login.
func owner(cr Cred) string {
	if cr.Facebook {
		return cr.PageID
	}
	return cr.IGUserID
}

// SubscribedApps reports whether the account has this app subscribed. Under
// Facebook Login other apps can be subscribed to the same Page, so it looks
// for this app's id.
func (c *Client) SubscribedApps(ctx context.Context, acct int64) (bool, error) {
	var fb bool
	raw, err := c.get(ctx, "subscribed_apps", acct, func(cr Cred) string { fb = cr.Facebook; return owner(cr) + "/subscribed_apps" }, nil)
	if fb && dashboardManaged(err) {
		// The app cannot read the Page's subscription; the dashboard's
		// Webhook Subscription switch holds it. Reported as subscribed so the
		// hourly check moves on to its comment backfill.
		slog.Info("graph: page subscription is managed in the Meta dashboard", "account", acct)
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var b struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, &meta.GraphError{}
	}
	if !fb {
		return len(b.Data) > 0, nil
	}
	for _, d := range b.Data {
		if d.ID == c.cfg.AppID {
			return true, nil
		}
	}
	return false, nil
}

// Subscribe subscribes the app to the account's comments, messages and postbacks.
func (c *Client) Subscribe(ctx context.Context, acct int64) error {
	var fb bool
	_, err := c.authed(ctx, "subscribe", http.MethodPost, acct, func(cr Cred) string {
		fields := subscribedFields
		if fb = cr.Facebook; fb {
			fields = fbSubscribedFields
		}
		return c.versionedFor(cr, owner(cr)+"/subscribed_apps") + "?" + url.Values{"subscribed_fields": {fields}}.Encode()
	}, "", nil)
	if fb && dashboardManaged(err) {
		slog.Info("graph: page subscription is managed in the Meta dashboard", "account", acct)
		return nil
	}
	return err
}

// dashboardManaged reports a permission refusal (code 10 or 200-299) on a
// Page's subscribed_apps: an app without pages_manage_metadata, whose Page
// subscription is the Meta dashboard's Webhook Subscription switch.
func dashboardManaged(err error) bool {
	var ge *meta.GraphError
	return errors.As(err, &ge) && (ge.Code == codePermission || (ge.Code >= 200 && ge.Code < 300))
}

// ListReels returns one page of the account's reels (media_product_type REELS)
// and the cursor of the next page, "" on the last.
func (c *Client) ListReels(ctx context.Context, acct int64, after string) ([]meta.Reel, string, error) {
	q := url.Values{"fields": {"id,caption,media_type,media_product_type,thumbnail_url,permalink,timestamp"}}
	if after != "" {
		q.Set("after", after)
	}
	raw, err := c.get(ctx, "list_reels", acct, func(cr Cred) string { return cr.IGUserID + "/media" }, q)
	if err != nil {
		return nil, "", err
	}
	var b struct {
		Data []struct {
			ID           string `json:"id"`
			Caption      string `json:"caption"`
			MediaType    string `json:"media_type"`
			ProductType  string `json:"media_product_type"`
			ThumbnailURL string `json:"thumbnail_url"`
			Permalink    string `json:"permalink"`
			Timestamp    string `json:"timestamp"`
		} `json:"data"`
		Paging struct {
			Cursors struct {
				After string `json:"after"`
			} `json:"cursors"`
			Next string `json:"next"`
		} `json:"paging"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, "", &meta.GraphError{}
	}
	var reels []meta.Reel
	for _, d := range b.Data {
		if d.ProductType == "REELS" {
			ts, _ := parseTime(d.Timestamp) // display only: a bad one is just zero
			reels = append(reels, meta.Reel{ID: d.ID, Caption: d.Caption, MediaType: d.MediaType,
				ThumbnailURL: d.ThumbnailURL, Permalink: d.Permalink, Timestamp: ts})
		}
	}
	next := ""
	if b.Paging.Next != "" {
		next = b.Paging.Cursors.After
	}
	return reels, next, nil
}

// Package metafake is a scripted, in-memory meta.Meta for tests. It is safe
// for concurrent use.
package metafake

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/million-chat/mc/internal/meta"
)

type CallKind string

const (
	KindPrivateReply   CallKind = "private_reply"
	KindSendDM         CallKind = "send_dm"
	KindPublicReply    CallKind = "public_reply"
	KindFollowCheck    CallKind = "follow_check"
	KindRecentOutgoing CallKind = "recent_outgoing"
	KindListComments   CallKind = "list_comments"
	KindSubscribedApps CallKind = "subscribed_apps"
	KindSubscribe      CallKind = "subscribe"
	KindExchangeCode   CallKind = "exchange_code"
	KindExchangePages  CallKind = "exchange_pages"
	KindRefreshToken   CallKind = "refresh_token"
	KindMe             CallKind = "me"
	KindListReels      CallKind = "list_reels"
)

// Call is one recorded call. For comment calls IGUserID is the commenter
// registered with Commenter, if any.
type Call struct {
	Kind      CallKind
	Acct      int64
	IGUserID  string
	CommentID string
	Text      string
	Buttons   []meta.Button
	Since     time.Time // RecentOutgoing and ListComments
	MediaID   string    // ListComments only
	Code      string    // ExchangeCode: the authorization code
	Token     string    // RefreshToken and Me: the token passed in
	After     string    // ListReels: the cursor passed in
}

type key struct {
	kind CallKind
	user string
}

// Fake implements meta.Meta. By default every call succeeds and FollowCheck
// returns true.
type Fake struct {
	mu         sync.Mutex
	calls      []Call
	scripts    map[key][]error
	follows    map[string]bool
	delivered  map[string][]delivery
	commenters map[string]string // comment_id → ig_user_id
	nextID     int
	unsub      map[int64]bool           // accounts SetSubscribed(false) was called for
	listed     map[int64][]meta.Comment // comments ListComments returns, per account
	listHook   func(mediaID string)     // called by ListComments before it takes mu
	exchange   meta.TokenGrant          // what ExchangeCode returns
	refresh    meta.TokenGrant          // what RefreshToken returns
	profile    meta.Profile             // what Me returns
	pages      []meta.Page              // what ExchangePages returns
	reelPages  map[int64][]ReelPage     // pages ListReels serves, per account
}

// ReelPage is one page ListReels serves.
type ReelPage struct{ Reels []meta.Reel }

var (
	_ meta.Meta     = (*Fake)(nil)
	_ meta.Accounts = (*Fake)(nil)
)

func New() *Fake {
	return &Fake{
		scripts:    map[key][]error{},
		follows:    map[string]bool{},
		delivered:  map[string][]delivery{},
		commenters: map[string]string{},
		unsub:      map[int64]bool{},
		listed:     map[int64][]meta.Comment{},
		reelPages:  map[int64][]ReelPage{},
	}
}

// Script makes the next calls of kind for igUserID return results in order
// (nil = success); after they run out, calls succeed again. Comment calls
// (private and public reply) match the commenter registered with Commenter.
// Account-level calls (SubscribedApps, Subscribe, ListComments) use "".
func (f *Fake) Script(kind CallKind, igUserID string, results ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key{kind, igUserID}
	f.scripts[k] = append(f.scripts[k], results...)
}

// Commenter records who wrote commentID, so Script and Calls can name the
// person behind a private or public reply.
func (f *Fake) Commenter(commentID, igUserID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commenters[commentID] = igUserID
}

func (f *Fake) SetFollows(igUserID string, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.follows[igUserID] = v
}

// delivery is a message the account sent; a zero at means "whenever".
type delivery struct {
	text string
	at   time.Time
}

// MarkDelivered makes RecentOutgoing for igUserID return text for any since.
func (f *Fake) MarkDelivered(igUserID, text string) {
	f.MarkDeliveredAt(igUserID, text, time.Time{})
}

// MarkDeliveredAt makes RecentOutgoing return text only for a since that is
// not after at, as the real call returns messages sent since then.
func (f *Fake) MarkDeliveredAt(igUserID, text string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delivered[igUserID] = append(f.delivered[igUserID], delivery{text, at})
}

// Calls returns a copy of every call so far, in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Call, len(f.calls))
	for i, c := range f.calls {
		c.Buttons = slices.Clone(c.Buttons)
		out[i] = c
	}
	return out
}

// record appends c and pops the next scripted result for it. Caller holds mu.
func (f *Fake) record(c Call) error {
	c.Buttons = slices.Clone(c.Buttons)
	f.calls = append(f.calls, c)
	k := key{c.Kind, c.IGUserID}
	q := f.scripts[k]
	if len(q) == 0 {
		return nil
	}
	f.scripts[k] = q[1:]
	return q[0]
}

func (f *Fake) result(err error) (meta.Result, error) {
	if err != nil {
		return meta.Result{}, err
	}
	f.nextID++
	return meta.Result{MessageID: fmt.Sprintf("mid.%d", f.nextID)}, nil
}

func (f *Fake) PrivateReply(_ context.Context, acct int64, commentID string, m meta.Message) (meta.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	err := f.record(Call{Kind: KindPrivateReply, Acct: acct, IGUserID: f.commenters[commentID],
		CommentID: commentID, Text: m.Text, Buttons: m.Buttons})
	return f.result(err)
}

func (f *Fake) SendDM(_ context.Context, acct int64, igUserID string, m meta.Message) (meta.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	buttons := slices.Clone(m.Buttons) // card buttons are recorded after the message's own
	for _, card := range m.Cards {
		buttons = append(buttons, card.Buttons...)
	}
	err := f.record(Call{Kind: KindSendDM, Acct: acct, IGUserID: igUserID, Text: m.Text, Buttons: buttons})
	return f.result(err)
}

func (f *Fake) PublicReply(_ context.Context, acct int64, commentID, text string) (meta.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	err := f.record(Call{Kind: KindPublicReply, Acct: acct, IGUserID: f.commenters[commentID],
		CommentID: commentID, Text: text})
	return f.result(err)
}

func (f *Fake) FollowCheck(_ context.Context, acct int64, igUserID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindFollowCheck, Acct: acct, IGUserID: igUserID}); err != nil {
		return false, err
	}
	v, ok := f.follows[igUserID]
	return v || !ok, nil
}

func (f *Fake) RecentOutgoing(_ context.Context, acct int64, igUserID string, since time.Time) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindRecentOutgoing, Acct: acct, IGUserID: igUserID, Since: since}); err != nil {
		return nil, err
	}
	var texts []string
	for _, d := range f.delivered[igUserID] {
		if d.at.IsZero() || !d.at.Before(since) {
			texts = append(texts, d.text)
		}
	}
	return texts, nil
}

// SetSubscribed sets what SubscribedApps reports for acct (default true).
// Subscribe makes it true again.
func (f *Fake) SetSubscribed(acct int64, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unsub[acct] = !v
}

// AddComment makes ListComments for acct return c (for c.MediaID, when
// c.CommentedAt is not before the call's since). It also registers c's
// commenter, as Commenter does.
func (f *Fake) AddComment(acct int64, c meta.Comment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed[acct] = append(f.listed[acct], c)
	f.commenters[c.ID] = c.FromID
}

// OnListComments sets fn to run at the start of every ListComments call, with
// the fake's lock not held, so a test can block the call on a channel.
func (f *Fake) OnListComments(fn func(mediaID string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listHook = fn
}

func (f *Fake) ListComments(_ context.Context, acct int64, mediaID string, since time.Time) ([]meta.Comment, error) {
	f.mu.Lock()
	hook := f.listHook
	f.mu.Unlock()
	if hook != nil {
		hook(mediaID)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindListComments, Acct: acct, MediaID: mediaID, Since: since}); err != nil {
		return nil, err
	}
	var out []meta.Comment
	for _, c := range f.listed[acct] {
		if c.MediaID == mediaID && !c.CommentedAt.Before(since) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *Fake) SubscribedApps(_ context.Context, acct int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindSubscribedApps, Acct: acct}); err != nil {
		return false, err
	}
	return !f.unsub[acct], nil
}

func (f *Fake) Subscribe(_ context.Context, acct int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindSubscribe, Acct: acct}); err != nil {
		return err
	}
	f.unsub[acct] = false
	return nil
}

// SetExchange sets the grant ExchangeCode returns.
func (f *Fake) SetExchange(g meta.TokenGrant) { f.mu.Lock(); defer f.mu.Unlock(); f.exchange = g }

// SetRefresh sets the grant RefreshToken returns.
func (f *Fake) SetRefresh(g meta.TokenGrant) { f.mu.Lock(); defer f.mu.Unlock(); f.refresh = g }

// SetProfile sets the profile Me returns.
func (f *Fake) SetProfile(p meta.Profile) { f.mu.Lock(); defer f.mu.Unlock(); f.profile = p }

// SetReelPages sets the pages ListReels serves for acct: after "" is the first
// page and each page's cursor is "p<n>" for the page after it.
func (f *Fake) SetReelPages(acct int64, pages ...ReelPage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reelPages[acct] = pages
}

// SetPages sets the Pages ExchangePages returns.
func (f *Fake) SetPages(p ...meta.Page) { f.mu.Lock(); defer f.mu.Unlock(); f.pages = p }

// PageAuthorizeURL returns a fixed fake Facebook Login URL that carries state and redirectURI.
func (f *Fake) PageAuthorizeURL(state, redirectURI string) string {
	return "https://facebook.fake.test/dialog/oauth?state=" + url.QueryEscape(state) + "&redirect_uri=" + url.QueryEscape(redirectURI)
}

func (f *Fake) ExchangePages(_ context.Context, code, _ string) ([]meta.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindExchangePages, Code: code}); err != nil {
		return nil, err
	}
	return append([]meta.Page(nil), f.pages...), nil
}

// AuthorizeURL returns a fixed fake URL that carries state and redirectURI.
func (f *Fake) AuthorizeURL(state, redirectURI string) string {
	return "https://oauth.fake.test/authorize?state=" + url.QueryEscape(state) + "&redirect_uri=" + url.QueryEscape(redirectURI)
}

func (f *Fake) ExchangeCode(_ context.Context, code, _ string) (meta.TokenGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindExchangeCode, Code: code}); err != nil {
		return meta.TokenGrant{}, err
	}
	return f.exchange, nil
}

func (f *Fake) RefreshToken(_ context.Context, token string) (meta.TokenGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindRefreshToken, Token: token}); err != nil {
		return meta.TokenGrant{}, err
	}
	return f.refresh, nil
}

func (f *Fake) Me(_ context.Context, token string) (meta.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindMe, Token: token}); err != nil {
		return meta.Profile{}, err
	}
	return f.profile, nil
}

func (f *Fake) ListReels(_ context.Context, acct int64, after string) ([]meta.Reel, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(Call{Kind: KindListReels, Acct: acct, After: after}); err != nil {
		return nil, "", err
	}
	pages := f.reelPages[acct]
	i := 0
	if after != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(after, "p"))
		if err != nil || n < 1 || n >= len(pages) {
			return nil, "", nil
		}
		i = n
	}
	if i >= len(pages) {
		return nil, "", nil
	}
	next := ""
	if i+1 < len(pages) {
		next = "p" + strconv.Itoa(i+1)
	}
	return slices.Clone(pages[i].Reels), next, nil
}

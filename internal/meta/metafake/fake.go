// Package metafake is a scripted, in-memory meta.Meta for tests. It is safe
// for concurrent use.
package metafake

import (
	"context"
	"fmt"
	"slices"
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
}

var _ meta.Meta = (*Fake)(nil)

func New() *Fake {
	return &Fake{
		scripts:    map[key][]error{},
		follows:    map[string]bool{},
		delivered:  map[string][]delivery{},
		commenters: map[string]string{},
		unsub:      map[int64]bool{},
		listed:     map[int64][]meta.Comment{},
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

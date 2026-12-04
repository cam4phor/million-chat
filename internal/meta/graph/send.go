package graph

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/store"
)

type button struct {
	Type    string `json:"type"`
	Title   string `json:"title"`
	Payload string `json:"payload"`
}

type element struct {
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle,omitempty"`
	ImageURL string   `json:"image_url,omitempty"`
	Buttons  []button `json:"buttons,omitempty"`
}

type payload struct {
	TemplateType string    `json:"template_type"`
	Text         string    `json:"text,omitempty"`
	Buttons      []button  `json:"buttons,omitempty"`
	Elements     []element `json:"elements,omitempty"`
}

type attachment struct {
	Type    string  `json:"type"`
	Payload payload `json:"payload"`
}

type message struct {
	Text       string      `json:"text,omitempty"`
	Attachment *attachment `json:"attachment,omitempty"`
}

type recipient struct {
	ID        string `json:"id,omitempty"`
	CommentID string `json:"comment_id,omitempty"`
}

type sendBody struct {
	Recipient recipient `json:"recipient"`
	Message   message   `json:"message"`
}

func buttons(bs []meta.Button) []button {
	var out []button
	for _, b := range bs {
		out = append(out, button{Type: "postback", Title: b.Title, Payload: b.Payload})
	}
	return out
}

// buildMessage maps a meta.Message: cards make a generic template, buttons a
// button template, plain text a text message.
func buildMessage(m meta.Message) message {
	switch {
	case len(m.Cards) > 0:
		var els []element
		for _, c := range m.Cards {
			els = append(els, element{Title: c.Title, Subtitle: c.Subtitle, ImageURL: c.ImageURL, Buttons: buttons(c.Buttons)})
		}
		return message{Attachment: &attachment{Type: "template", Payload: payload{TemplateType: "generic", Elements: els}}}
	case len(m.Buttons) > 0:
		return message{Attachment: &attachment{Type: "template", Payload: payload{TemplateType: "button", Text: m.Text, Buttons: buttons(m.Buttons)}}}
	default:
		return message{Text: m.Text}
	}
}

// send posts a message with the account's Page token when it has one (see
// sendViaPage), otherwise with its Instagram token.
func (c *Client) send(ctx context.Context, kind string, acct int64, rcpt recipient, m meta.Message) (res meta.Result, err error) {
	defer func() {
		if err != nil { // Meta's own words, for diagnosis; tokens are redacted by exec
			slog.Warn("graph: send failed", "account", acct, "kind", kind, "err", err)
		}
	}()
	body := sendBody{Recipient: rcpt, Message: buildMessage(m)}
	if raw, done, err := c.sendViaPage(ctx, kind, acct, body); done {
		if err != nil {
			return meta.Result{}, err
		}
		return meta.Result{MessageID: messageID(kind, raw)}, nil
	}
	raw, err := c.post(ctx, kind, acct, func(cr Cred) string { return cr.IGUserID + "/messages" }, body)
	if err != nil {
		return meta.Result{}, err
	}
	return meta.Result{MessageID: messageID(kind, raw)}, nil
}

// PrivateReply sends the first DM to a commenter, addressed by comment id.
func (c *Client) PrivateReply(ctx context.Context, acct int64, commentID string, m meta.Message) (meta.Result, error) {
	return c.send(ctx, "private_reply", acct, recipient{CommentID: commentID}, m)
}

// SendDM sends a DM through the Send API.
func (c *Client) SendDM(ctx context.Context, acct int64, igUserID string, m meta.Message) (meta.Result, error) {
	return c.send(ctx, "send_dm", acct, recipient{ID: igUserID}, m)
}

// PublicReply posts a public reply under a comment.
func (c *Client) PublicReply(ctx context.Context, acct int64, commentID, text string) (meta.Result, error) {
	raw, err := c.post(ctx, "public_reply", acct, func(Cred) string { return commentID + "/replies" },
		struct {
			Message string `json:"message"`
		}{text})
	if err != nil {
		return meta.Result{}, err
	}
	return meta.Result{MessageID: messageID("public_reply", raw)}, nil
}

// Graph errors that decide what a failed Page send does next.
const (
	codeTokenInvalid   = 190     // the token expired or was revoked
	codePermission     = 10      // the token lacks a permission
	codeConsent        = 230     // Meta refused this message through the Page
	subcodePageRefused = 2534001 // seen on Page sends that the account token still delivers
)

// sendViaPage sends through the account's Facebook Page. done is false when
// the caller must send with the Instagram token instead:
//   - the account has no Page token (or it could not be loaded);
//   - Meta refused this one message through the Page (code 230 or subcode
//     2534001): nothing was sent, so the Instagram send is not a duplicate;
//   - the Page token is no longer valid or lacks a permission (code 190, 10
//     or 200-299): the Page is unlinked, so later sends skip it.
//
// Every other failure, including a timeout whose outcome is unknown, is
// returned as is (done true) and never retried here.
func (c *Client) sendViaPage(ctx context.Context, kind string, acct int64, body sendBody) (raw []byte, done bool, err error) {
	if c.pages == nil || c.cfg.FBGraphBase == "" {
		return nil, false, nil
	}
	pageID, token, err := c.pages.PageToken(ctx, acct)
	if err != nil {
		if !errors.Is(err, store.ErrNoPageToken) {
			slog.Warn("graph: page token not loaded; sending with the Instagram token", "account", acct, "err", err)
		}
		return nil, false, nil
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, true, err
	}
	raw, err = c.exec(ctx, call{kind: kind + "_page", method: http.MethodPost,
		url:   c.cfg.FBGraphBase + "/" + c.cfg.Version + "/" + pageID + "/messages",
		ctype: "application/json", body: payload, bearer: token, redact: []string{token}})
	if err == nil {
		return raw, true, nil
	}
	var ge *meta.GraphError
	if !errors.As(err, &ge) {
		return nil, true, err
	}
	switch {
	case ge.Code == codeConsent || ge.Subcode == subcodePageRefused:
		slog.Warn("graph: page refused this send; sending with the Instagram token", "account", acct, "kind", kind, "err", ge)
		return nil, false, nil
	case ge.Code == codeTokenInvalid || ge.Code == codePermission || (ge.Code >= 200 && ge.Code < 300):
		slog.Error("graph: page token rejected; unlinking the page and sending with the Instagram token", "account", acct, "kind", kind, "err", ge)
		if derr := c.pages.DropPageToken(context.WithoutCancel(ctx), acct); derr != nil {
			slog.Error("graph: unlink page", "account", acct, "err", derr)
		}
		return nil, false, nil
	}
	return nil, true, err
}

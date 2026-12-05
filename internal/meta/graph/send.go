package graph

import (
	"context"

	"github.com/million-chat/mc/internal/meta"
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

func (c *Client) send(ctx context.Context, kind string, acct int64, rcpt recipient, m meta.Message) (meta.Result, error) {
	raw, err := c.post(ctx, kind, acct, func(ig string) string { return ig + "/messages" },
		sendBody{Recipient: rcpt, Message: buildMessage(m)})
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
	raw, err := c.post(ctx, "public_reply", acct, func(string) string { return commentID + "/replies" },
		struct {
			Message string `json:"message"`
		}{text})
	if err != nil {
		return meta.Result{}, err
	}
	return meta.Result{MessageID: messageID("public_reply", raw)}, nil
}

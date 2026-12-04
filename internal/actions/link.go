package actions

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/model"
)

type linkConfig struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

type link struct{ base }

func (link) Validate(cfg json.RawMessage) error {
	var c linkConfig
	if err := decode(cfg, &c); err != nil {
		return err
	}
	if c.URL == "" {
		return errors.New("actions: link url is empty")
	}
	return nil
}

// Run sends the link as one DM: text, a space, the url.
func (l link) Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome {
	var c linkConfig
	if decode(cfg, &c) != nil {
		return failBadConfig()
	}
	_, err := l.m.SendDM(ctx, r.IGAccountID, r.ContactIGUserID, meta.Message{Text: c.Text + " " + c.URL})
	return l.classify(r, true, err)
}

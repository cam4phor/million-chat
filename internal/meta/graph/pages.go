package graph

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/million-chat/mc/internal/meta"
)

// fbScope is asked for when no Facebook Login for Business configuration is set.
const fbScope = "pages_show_list,pages_read_engagement,pages_manage_metadata,instagram_basic,instagram_manage_messages,instagram_manage_comments"

// PageAuthorizeURL is the Facebook Login dialog for linking a Page.
func (c *Client) PageAuthorizeURL(state, redirectURI string) string {
	q := url.Values{
		"client_id":     {c.cfg.AppID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"state":         {state},
	}
	if c.cfg.FBConfigID != "" {
		q.Set("config_id", c.cfg.FBConfigID)
	} else {
		q.Set("scope", fbScope)
	}
	return c.cfg.FBOAuthURL + "?" + q.Encode()
}

// ExchangePages trades the code for a short-lived user token, that for a
// long-lived one (Page tokens read with it do not expire), and lists the
// Pages the user manages. The app secret, the code and both user tokens are
// redacted from any error, and the user tokens are dropped here.
func (c *Client) ExchangePages(ctx context.Context, code, redirectURI string) ([]meta.Page, error) {
	tokenURL := c.cfg.FBGraphBase + "/" + c.cfg.Version + "/oauth/access_token"
	short, err := c.fbToken(ctx, "fb_exchange_code", tokenURL, url.Values{
		"client_id":     {c.cfg.AppID},
		"client_secret": {c.cfg.AppSecret},
		"redirect_uri":  {redirectURI},
		"code":          {code},
	}, code)
	if err != nil {
		return nil, err
	}
	long, err := c.fbToken(ctx, "fb_exchange_long", tokenURL, url.Values{
		"grant_type":        {"fb_exchange_token"},
		"client_id":         {c.cfg.AppID},
		"client_secret":     {c.cfg.AppSecret},
		"fb_exchange_token": {short},
	}, short)
	if err != nil {
		return nil, err
	}
	q := url.Values{"fields": {"id,name,access_token,instagram_business_account{id,username,profile_picture_url}"}, "limit": {"100"}}
	raw, err := c.exec(ctx, call{kind: "fb_pages", method: http.MethodGet,
		url:    c.cfg.FBGraphBase + "/" + c.cfg.Version + "/me/accounts?" + q.Encode(),
		bearer: long, redact: []string{long}})
	if err != nil {
		return nil, err
	}
	var b struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			AccessToken string `json:"access_token"`
			IG          *struct {
				ID         string `json:"id"`
				Username   string `json:"username"`
				PictureURL string `json:"profile_picture_url"`
			} `json:"instagram_business_account"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return nil, &meta.GraphError{}
	}
	pages := make([]meta.Page, 0, len(b.Data))
	for _, d := range b.Data {
		if d.ID == "" || d.AccessToken == "" {
			continue
		}
		p := meta.Page{ID: d.ID, Name: d.Name, Token: d.AccessToken}
		if d.IG != nil {
			p.IGUserID, p.IGUsername, p.IGPictureURL = d.IG.ID, d.IG.Username, d.IG.PictureURL
		}
		pages = append(pages, p)
	}
	return pages, nil
}

// fbToken GETs a Facebook token endpoint and returns access_token.
func (c *Client) fbToken(ctx context.Context, kind, base string, q url.Values, tokenIn string) (string, error) {
	raw, err := c.exec(ctx, call{kind: kind, method: http.MethodGet, url: base + "?" + q.Encode(),
		redact: []string{c.cfg.AppSecret, tokenIn}})
	if err != nil {
		return "", err
	}
	var b struct {
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal(raw, &b) != nil || b.AccessToken == "" {
		return "", &meta.GraphError{}
	}
	return b.AccessToken, nil
}

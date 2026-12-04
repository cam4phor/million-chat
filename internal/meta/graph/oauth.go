package graph

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/million-chat/mc/internal/meta"
)

const oauthScope = "instagram_business_basic,instagram_business_manage_messages,instagram_business_manage_comments"

// AuthorizeURL is the Instagram Login page the user is sent to.
func (c *Client) AuthorizeURL(state, redirectURI string) string {
	q := url.Values{
		"client_id":     {c.cfg.AppID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {oauthScope},
		"state":         {state},
	}
	return c.cfg.OAuthURL + "?" + q.Encode()
}

// ExchangeCode trades an authorization code for a short-lived token, then that
// for a long-lived one. The app secret travels in the form body and the query
// Meta requires, and is redacted from any error.
func (c *Client) ExchangeCode(ctx context.Context, code, redirectURI string) (meta.TokenGrant, error) {
	form := url.Values{
		"client_id":     {c.cfg.AppID},
		"client_secret": {c.cfg.AppSecret},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {redirectURI},
		"code":          {code},
	}
	raw, err := c.exec(ctx, call{kind: "exchange_code", method: http.MethodPost, url: c.cfg.TokenURL,
		ctype: "application/x-www-form-urlencoded", body: []byte(form.Encode()),
		redact: []string{c.cfg.AppSecret, code}})
	if err != nil {
		return meta.TokenGrant{}, err
	}
	// Meta answers either flat or wrapped as {"data":[{...}]}.
	var short struct {
		AccessToken string `json:"access_token"`
		Data        []struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &short) != nil {
		return meta.TokenGrant{}, &meta.GraphError{}
	}
	if short.AccessToken == "" && len(short.Data) > 0 {
		short.AccessToken = short.Data[0].AccessToken
	}
	if short.AccessToken == "" {
		return meta.TokenGrant{}, &meta.GraphError{}
	}
	q := url.Values{"grant_type": {"ig_exchange_token"}, "client_secret": {c.cfg.AppSecret}, "access_token": {short.AccessToken}}
	return c.grant(ctx, "exchange_long", "/access_token", q, short.AccessToken)
}

// RefreshToken extends a long-lived token.
func (c *Client) RefreshToken(ctx context.Context, token string) (meta.TokenGrant, error) {
	q := url.Values{"grant_type": {"ig_refresh_token"}, "access_token": {token}}
	return c.grant(ctx, "refresh_token", "/refresh_access_token", q, token)
}

// grant GETs an unversioned token endpoint under GraphBase.
func (c *Client) grant(ctx context.Context, kind, path string, q url.Values, tokenIn string) (meta.TokenGrant, error) {
	raw, err := c.exec(ctx, call{kind: kind, method: http.MethodGet, url: c.cfg.GraphBase + path + "?" + q.Encode(),
		redact: []string{c.cfg.AppSecret, tokenIn}})
	if err != nil {
		return meta.TokenGrant{}, err
	}
	var b struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if json.Unmarshal(raw, &b) != nil || b.AccessToken == "" || b.ExpiresIn <= 0 {
		return meta.TokenGrant{}, &meta.GraphError{}
	}
	return meta.TokenGrant{Token: b.AccessToken, ExpiresAt: c.cfg.Now().Add(time.Duration(b.ExpiresIn) * time.Second)}, nil
}

// Me reads the profile the token belongs to.
func (c *Client) Me(ctx context.Context, token string) (meta.Profile, error) {
	q := url.Values{"fields": {"user_id,username,profile_picture_url"}}
	raw, err := c.exec(ctx, call{kind: "me", method: http.MethodGet, url: c.versioned("me") + "?" + q.Encode(),
		bearer: token, redact: []string{token}})
	if err != nil {
		return meta.Profile{}, err
	}
	var b struct {
		UserID     string `json:"user_id"`
		Username   string `json:"username"`
		PictureURL string `json:"profile_picture_url"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return meta.Profile{}, &meta.GraphError{}
	}
	return meta.Profile{IGUserID: b.UserID, Username: b.Username, PictureURL: b.PictureURL}, nil
}

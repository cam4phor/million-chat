package graph

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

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
	listed, err := c.listPages(ctx, long)
	if err != nil {
		return nil, err
	}
	// Under Facebook Login for Business, a Page owned by a business portfolio
	// can be missing from /me/accounts. The token's granted Page ids are
	// read too, and each missing one is fetched directly.
	granted, gerr := c.grantedPageIDs(ctx, long)
	if gerr != nil {
		slog.Warn("graph: could not read the granted pages; using /me/accounts only", "err", gerr)
	}
	pages := listed
	seen := map[string]bool{}
	for _, p := range listed {
		seen[p.ID] = true
	}
	for _, id := range granted {
		if seen[id] {
			continue
		}
		seen[id] = true
		p, err := c.fetchPage(ctx, long, id)
		if err != nil {
			slog.Warn("graph: could not read a granted page", "page", id, "err", err)
			continue
		}
		if p.ID != "" && p.Token != "" {
			pages = append(pages, p)
		}
	}
	for _, p := range pages {
		slog.Info("graph: facebook page granted", "page", p.ID, "name", p.Name, "instagram", p.IGUserID)
	}
	slog.Info("graph: facebook pages read", "listed", len(listed), "granted_ids", len(granted), "usable", len(pages))
	return pages, nil
}

// pageFields are read for each Page.
const pageFields = "id,name,access_token,instagram_business_account{id,username,profile_picture_url}"

type pageJSON struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	AccessToken string `json:"access_token"`
	IG          *struct {
		ID         string `json:"id"`
		Username   string `json:"username"`
		PictureURL string `json:"profile_picture_url"`
	} `json:"instagram_business_account"`
}

func (d pageJSON) page() meta.Page {
	p := meta.Page{ID: d.ID, Name: d.Name, Token: d.AccessToken}
	if d.IG != nil {
		p.IGUserID, p.IGUsername, p.IGPictureURL = d.IG.ID, d.IG.Username, d.IG.PictureURL
	}
	return p
}

// listPages is /me/accounts: the Pages the user manages, each with its token.
func (c *Client) listPages(ctx context.Context, userToken string) ([]meta.Page, error) {
	q := url.Values{"fields": {pageFields}, "limit": {"100"}}
	raw, err := c.exec(ctx, call{kind: "fb_pages", method: http.MethodGet,
		url:    c.cfg.FBGraphBase + "/" + c.cfg.Version + "/me/accounts?" + q.Encode(),
		bearer: userToken, redact: []string{userToken}})
	if err != nil {
		return nil, err
	}
	var b struct {
		Data []pageJSON `json:"data"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return nil, &meta.GraphError{}
	}
	pages := make([]meta.Page, 0, len(b.Data))
	for _, d := range b.Data {
		if d.ID != "" && d.AccessToken != "" {
			pages = append(pages, d.page())
		}
	}
	return pages, nil
}

// grantedPageIDs reads the token's granular scopes (debug_token, asked with
// the app token) and returns the Page ids granted to pages_* permissions.
func (c *Client) grantedPageIDs(ctx context.Context, userToken string) ([]string, error) {
	appToken := c.cfg.AppID + "|" + c.cfg.AppSecret
	q := url.Values{"input_token": {userToken}}
	raw, err := c.exec(ctx, call{kind: "fb_debug_token", method: http.MethodGet,
		url:    c.cfg.FBGraphBase + "/" + c.cfg.Version + "/debug_token?" + q.Encode(),
		bearer: appToken, redact: []string{userToken, appToken, c.cfg.AppSecret}})
	if err != nil {
		return nil, err
	}
	var b struct {
		Data struct {
			Scopes []struct {
				Scope     string   `json:"scope"`
				TargetIDs []string `json:"target_ids"`
			} `json:"granular_scopes"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return nil, &meta.GraphError{}
	}
	var ids []string
	seen := map[string]bool{}
	for _, s := range b.Data.Scopes {
		if !strings.HasPrefix(s.Scope, "pages_") {
			continue
		}
		for _, id := range s.TargetIDs {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids, nil
}

// fetchPage reads one Page and its token with the user token.
func (c *Client) fetchPage(ctx context.Context, userToken, id string) (meta.Page, error) {
	q := url.Values{"fields": {pageFields}}
	raw, err := c.exec(ctx, call{kind: "fb_page", method: http.MethodGet,
		url:    c.cfg.FBGraphBase + "/" + c.cfg.Version + "/" + url.PathEscape(id) + "?" + q.Encode(),
		bearer: userToken, redact: []string{userToken}})
	if err != nil {
		return meta.Page{}, err
	}
	var d pageJSON
	if json.Unmarshal(raw, &d) != nil {
		return meta.Page{}, &meta.GraphError{}
	}
	return d.page(), nil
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

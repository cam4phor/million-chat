// Package graph is the real Instagram Graph API client behind meta.Meta
// (design §8.7). Its tests run only against httptest servers.
package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/store"
)

// maxBody caps how much of a response body is read.
const maxBody = 1 << 20

// Config locates the Graph API. GraphBase has no trailing slash; Version is
// like "v27.0".
type Config struct {
	GraphBase string
	Version   string
	HTTP      *http.Client // nil means a client with no timeout of its own
	// AppID and AppSecret identify the Meta app for Instagram Login. The
	// secret goes only in the OAuth form body and query, never in a log.
	AppID, AppSecret string
	// OAuthURL is the authorize page, TokenURL the short-lived code exchange.
	OAuthURL, TokenURL string
	// FBGraphBase is the Facebook Graph API (Page sends, Facebook Login),
	// FBOAuthURL the Facebook Login dialog. FBConfigID, when set, is a
	// Facebook Login for Business configuration used instead of a scope.
	FBGraphBase, FBOAuthURL, FBConfigID string
	// Now is the clock for token expiry; nil means time.Now.
	Now func() time.Time
	// CallTimeout bounds each call. Zero means engine.MetaCallDeadline.
	CallTimeout time.Duration
}

// LogValue keeps AppSecret out of any log line that carries the Config.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(slog.String("GraphBase", c.GraphBase), slog.String("Version", c.Version),
		slog.String("AppID", c.AppID), slog.String("AppSecret", "[redacted]"),
		slog.String("OAuthURL", c.OAuthURL), slog.String("TokenURL", c.TokenURL),
		slog.String("FBGraphBase", c.FBGraphBase), slog.String("FBOAuthURL", c.FBOAuthURL), slog.String("FBConfigID", c.FBConfigID))
}

// Cred is how one account calls Meta.
type Cred struct {
	IGUserID, Token string
	// Facebook marks an account connected with Facebook Login: Token is the
	// linked Page's token, every call goes to FBGraphBase, and the Page
	// (PageID) owns the account's conversations and webhook subscription.
	Facebook bool
	PageID   string
}

// TokenSource returns the account's credentials with the plaintext token.
type TokenSource interface {
	Token(ctx context.Context, acct int64) (Cred, error)
}

// PageTokenSource is optional on a TokenSource: the account's linked Facebook
// Page and its token. PageToken returns store.ErrNoPageToken when the account
// has none. DropPageToken unlinks a Page whose token Meta no longer accepts.
type PageTokenSource interface {
	PageToken(ctx context.Context, acct int64) (pageID, token string, err error)
	DropPageToken(ctx context.Context, acct int64) error
}

// Observer sees every call's result. appUsagePct is the largest of call_count,
// total_cputime and total_time from the X-App-Usage and
// X-Business-Use-Case-Usage headers, or -1 when both are absent or malformed
// (unknown).
type Observer interface {
	Call(kind string, status int, code int, appUsagePct float64)
}

// NopObserver ignores every call.
type NopObserver struct{}

func (NopObserver) Call(string, int, int, float64) {}

// Client implements the send calls of meta.Meta.
type Client struct {
	cfg   Config
	ts    TokenSource
	obs   Observer
	http  *http.Client
	pages PageTokenSource // nil: every send uses the Instagram token
}

// New builds a Client. A nil obs means NopObserver.
func New(cfg Config, ts TokenSource, obs Observer) *Client {
	if obs == nil {
		obs = NopObserver{}
	}
	h := cfg.HTTP
	if h == nil {
		h = &http.Client{}
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = engine.MetaCallDeadline
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.GraphBase = strings.TrimRight(cfg.GraphBase, "/")
	cfg.FBGraphBase = strings.TrimRight(cfg.FBGraphBase, "/")
	pages, _ := ts.(PageTokenSource)
	return &Client{cfg: cfg, ts: ts, obs: obs, http: h, pages: pages}
}

// call is one HTTP request. bearer, when set, is sent as the Authorization
// header. redact lists secrets that must not survive into an error message.
type call struct {
	kind, method, url, ctype string
	body                     []byte
	bearer                   string
	redact                   []string
}

// exec runs one call and returns the 2xx response body. Every failure is a
// *meta.GraphError (a transport error or timeout is the empty one, which never
// carries the URL: it can hold a secret in its query). No error text carries
// a redact entry or any response body.
func (c *Client) exec(ctx context.Context, k call) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.CallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, k.method, k.url, bytes.NewReader(k.body))
	if err != nil {
		return nil, &meta.GraphError{}
	}
	if k.ctype != "" {
		req.Header.Set("Content-Type", k.ctype)
	}
	if k.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+k.bearer)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		c.obs.Call(k.kind, 0, 0, -1)
		return nil, &meta.GraphError{}
	}
	defer resp.Body.Close()
	usage := max(appUsage(resp.Header.Get("X-App-Usage")), businessUsage(resp.Header.Get("X-Business-Use-Case-Usage")))
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if rerr != nil {
		c.obs.Call(k.kind, resp.StatusCode, 0, usage)
		if resp.StatusCode/100 != 2 {
			// A cut-off error body: the status is still real evidence.
			return nil, &meta.GraphError{HTTPStatus: resp.StatusCode}
		}
		// A 2xx whose body did not arrive: the result is unknown.
		return nil, &meta.GraphError{}
	}
	if resp.StatusCode/100 == 2 {
		c.obs.Call(k.kind, resp.StatusCode, 0, usage)
		return raw, nil
	}
	ge := &meta.GraphError{HTTPStatus: resp.StatusCode}
	var eb struct {
		Error struct {
			Code    int    `json:"code"`
			Subcode int    `json:"error_subcode"`
			Message string `json:"message"`
		} `json:"error"`
		// The Instagram Login code exchange fails in a flat shape.
		Code         int    `json:"code"`
		ErrorMessage string `json:"error_message"`
	}
	if json.Unmarshal(raw, &eb) == nil {
		ge.Code, ge.Subcode, ge.Message = eb.Error.Code, eb.Error.Subcode, eb.Error.Message
		if ge.Code == 0 && eb.ErrorMessage != "" {
			ge.Code, ge.Message = eb.Code, eb.ErrorMessage
		}
		// A body can echo the request, so no secret rides into an error.
		for _, s := range k.redact {
			if s != "" {
				ge.Message = strings.ReplaceAll(ge.Message, s, "[redacted]")
			}
		}
	}
	c.obs.Call(k.kind, ge.HTTPStatus, ge.Code, usage)
	return nil, ge
}

// authed runs a call as account acct: the token comes from the TokenSource and
// is sent as a bearer. url builds the request URL from the account's ig_user_id.
func (c *Client) authed(ctx context.Context, kind, method string, acct int64, url func(cr Cred) string, ctype string, body []byte) ([]byte, error) {
	cr, err := c.ts.Token(ctx, acct)
	if err != nil {
		// No request was made. A missing or unreadable token will not come
		// back by itself (LoadToken already paused an unreadable one); any
		// other failure, a database error, is worth a retry.
		return nil, &meta.NotSentError{Err: err,
			Retryable: !errors.Is(err, store.ErrNoToken) && !errors.Is(err, store.ErrTokenUnreadable)}
	}
	u := url(cr)
	if u == "" {
		return nil, errForeignNext
	}
	return c.exec(ctx, call{kind: kind, method: method, url: u, ctype: ctype, body: body,
		bearer: cr.Token, redact: []string{cr.Token}})
}

// post sends body as JSON to {GraphBase}/{Version}/{path}.
func (c *Client) post(ctx context.Context, kind string, acct int64, path func(cr Cred) string, body any) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.authed(ctx, kind, http.MethodPost, acct, func(cr Cred) string { return c.versionedFor(cr, path(cr)) },
		"application/json", payload)
}

// versioned is {GraphBase}/{Version}/{path}.
func (c *Client) versioned(path string) string {
	return c.cfg.GraphBase + "/" + c.cfg.Version + "/" + path
}

// base is the Graph host the account's token belongs to.
func (c *Client) base(cr Cred) string {
	if cr.Facebook {
		return c.cfg.FBGraphBase
	}
	return c.cfg.GraphBase
}

// versionedFor is {base}/{Version}/{path} for the account.
func (c *Client) versionedFor(cr Cred, path string) string {
	return c.base(cr) + "/" + c.cfg.Version + "/" + path
}

// messageID reads message_id (or id, which the replies edge returns) from a 2xx
// body. A body with neither is still a success: Meta delivered, so the id is
// empty and the call is logged.
func messageID(kind string, raw []byte) string {
	var b struct {
		MessageID string `json:"message_id"`
		ID        string `json:"id"`
	}
	if json.Unmarshal(raw, &b) == nil {
		if b.MessageID != "" {
			return b.MessageID
		}
		if b.ID != "" {
			return b.ID
		}
	}
	slog.Warn("graph: call succeeded with no message id in the response", "kind", kind)
	return ""
}

// appUsage returns the largest of call_count, total_cputime and total_time, or
// -1 when the header is absent or not that JSON.
func appUsage(h string) float64 {
	if h == "" {
		return -1
	}
	var u struct {
		CallCount float64 `json:"call_count"`
		TotalCPU  float64 `json:"total_cputime"`
		TotalTime float64 `json:"total_time"`
	}
	if json.Unmarshal([]byte(h), &u) != nil {
		return -1
	}
	return max(u.CallCount, u.TotalCPU, u.TotalTime)
}

// businessUsage is appUsage for X-Business-Use-Case-Usage, which maps each
// business object id to a list of usage entries: the largest figure of any
// entry, or -1 when absent or not that JSON. First DMs and public replies
// report their usage here, not in X-App-Usage (review item 7).
func businessUsage(h string) float64 {
	if h == "" {
		return -1
	}
	var byID map[string][]struct {
		CallCount float64 `json:"call_count"`
		TotalCPU  float64 `json:"total_cputime"`
		TotalTime float64 `json:"total_time"`
	}
	if json.Unmarshal([]byte(h), &byID) != nil {
		return -1
	}
	pct := -1.0
	for _, entries := range byID {
		for _, u := range entries {
			pct = max(pct, u.CallCount, u.TotalCPU, u.TotalTime)
		}
	}
	return pct
}

// Package graph is the real Instagram Graph API client behind meta.Meta
// (design §8.7). Its tests run only against httptest servers.
package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
)

// maxBody caps how much of a response body is read.
const maxBody = 1 << 20

// Config locates the Graph API. GraphBase has no trailing slash; Version is
// like "v27.0".
type Config struct {
	GraphBase string
	Version   string
	HTTP      *http.Client // nil means a client with no timeout of its own
	// CallTimeout bounds each call. Zero means engine.MetaCallDeadline.
	CallTimeout time.Duration
}

// TokenSource returns the account's ig_user_id and plaintext access token.
type TokenSource interface {
	Token(ctx context.Context, acct int64) (igUserID, token string, err error)
}

// Observer sees every call's result. appUsagePct is the largest of call_count,
// total_cputime and total_time from the X-App-Usage header, or -1 when the
// header is absent or malformed (unknown).
type Observer interface {
	Call(kind string, status int, code int, appUsagePct float64)
}

// NopObserver ignores every call.
type NopObserver struct{}

func (NopObserver) Call(string, int, int, float64) {}

// Client implements the send calls of meta.Meta.
type Client struct {
	cfg  Config
	ts   TokenSource
	obs  Observer
	http *http.Client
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
	cfg.GraphBase = strings.TrimRight(cfg.GraphBase, "/")
	return &Client{cfg: cfg, ts: ts, obs: obs, http: h}
}

// post sends body as JSON to {GraphBase}/{Version}/{path} with the bearer
// token and returns the 2xx response body. Every failure is a *meta.GraphError
// (a transport error or timeout is the empty one) except a TokenSource error.
// No error text carries the token or any response body.
func (c *Client) post(ctx context.Context, kind string, acct int64, path func(igUserID string) string, body any) ([]byte, error) {
	igUserID, token, err := c.ts.Token(ctx, acct)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.CallTimeout)
	defer cancel()
	url := c.cfg.GraphBase + "/" + c.cfg.Version + "/" + path(igUserID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, &meta.GraphError{}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.http.Do(req)
	if err != nil {
		c.obs.Call(kind, 0, 0, -1)
		return nil, &meta.GraphError{}
	}
	defer resp.Body.Close()
	usage := appUsage(resp.Header.Get("X-App-Usage"))
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if rerr != nil {
		c.obs.Call(kind, resp.StatusCode, 0, usage)
		if resp.StatusCode/100 != 2 {
			// A cut-off error body: the status is still real evidence.
			return nil, &meta.GraphError{HTTPStatus: resp.StatusCode}
		}
		// A 2xx whose body did not arrive: the result is unknown.
		return nil, &meta.GraphError{}
	}
	if resp.StatusCode/100 == 2 {
		c.obs.Call(kind, resp.StatusCode, 0, usage)
		return raw, nil
	}
	ge := &meta.GraphError{HTTPStatus: resp.StatusCode}
	var eb struct {
		Error struct {
			Code    int    `json:"code"`
			Subcode int    `json:"error_subcode"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &eb) == nil {
		ge.Code, ge.Subcode = eb.Error.Code, eb.Error.Subcode
		// A body can echo the request, so the token never rides into an error.
		ge.Message = eb.Error.Message
		if token != "" {
			ge.Message = strings.ReplaceAll(ge.Message, token, "[redacted]")
		}
	}
	c.obs.Call(kind, ge.HTTPStatus, ge.Code, usage)
	return nil, ge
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
	log.Printf("graph: %s succeeded with no message id in the response", kind)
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

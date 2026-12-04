// Package ingest is T1 (design §8.1): the webhook handler. It verifies the
// signature, stores comments and message ids, and queues route jobs.
package ingest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
)

const maxBody = 8 << 20

// Config is what the handler needs from the environment.
type Config struct {
	AppSecret   []byte
	VerifyToken string
}

// RouteArgs is the route job (T2). Source is "comment" or "message" (the
// brief calls it Kind, but Go will not allow a field and the River Kind()
// method with one name). Entry is the comment's change value, or the single
// messaging item, as received.
type RouteArgs struct {
	Source    string          `json:"source"`
	CommentID string          `json:"comment_id"`
	AccountID string          `json:"account_id"`
	Entry     json.RawMessage `json:"entry"`
}

// Kind is the River job kind.
func (RouteArgs) Kind() string { return "route" }

// InsertOpts puts route jobs on the route queue.
func (RouteArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{Queue: "route"} }

type handler struct {
	cfg   Config
	pool  *pgxpool.Pool
	clk   clock.Clock
	river *river.Client[pgx.Tx]
}

// NewHandler serves GET /webhook (hub challenge) and POST /webhook (T1).
func NewHandler(cfg Config, pool *pgxpool.Pool, clk clock.Clock, river *river.Client[pgx.Tx]) http.Handler {
	h := &handler{cfg: cfg, pool: pool, clk: clk, river: river}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /webhook", h.verify)
	mux.HandleFunc("POST /webhook", h.receive)
	return mux
}

func (h *handler) verify(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tok := q.Get("hub.verify_token")
	if q.Get("hub.mode") != "subscribe" || h.cfg.VerifyToken == "" ||
		subtle.ConstantTimeCompare([]byte(tok), []byte(h.cfg.VerifyToken)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	_, _ = io.WriteString(w, q.Get("hub.challenge"))
}

// Sign returns the X-Hub-Signature-256 value for body.
func Sign(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func (h *handler) validSignature(body []byte, header string) bool {
	if len(h.cfg.AppSecret) == 0 || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, h.cfg.AppSecret)
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

type payload struct {
	Entry []json.RawMessage `json:"entry"`
}

type entry struct {
	ID        string            `json:"id"`
	Time      int64             `json:"time"`
	Changes   []change          `json:"changes"`
	Messaging []json.RawMessage `json:"messaging"`
}

type change struct {
	Field string          `json:"field"`
	Value json.RawMessage `json:"value"`
}

type commentValue struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	From struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"from"`
	Media struct {
		ID string `json:"id"`
	} `json:"media"`
}

type messagingItem struct {
	Sender  struct{ ID string } `json:"sender"`
	Message *struct {
		Mid    string `json:"mid"`
		IsEcho bool   `json:"is_echo"`
	} `json:"message"`
	Postback *struct {
		Mid string `json:"mid"`
	} `json:"postback"`
}

func (h *handler) receive(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if !h.validSignature(body, r.Header.Get("X-Hub-Signature-256")) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	now := h.clk.Now()
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		if err := deadLetter(ctx, tx, body, err, now); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	for _, raw := range p.Entry {
		if err := h.entrySavepoint(ctx, tx, raw, now); err != nil {
			// The savepoint is rolled back; record the entry and go on.
			if dlErr := deadLetter(ctx, tx, raw, err, now); dlErr != nil {
				slog.Error("ingest: dead letter failed", "err", dlErr)
				http.Error(w, "database unavailable", http.StatusServiceUnavailable)
				return
			}
			slog.Error("ingest: entry dead-lettered", "err", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func deadLetter(ctx context.Context, tx pgx.Tx, raw []byte, cause error, now time.Time) error {
	if !json.Valid(raw) {
		raw, _ = json.Marshal(string(raw))
	}
	_, err := tx.Exec(ctx, `INSERT INTO dead_letters (payload, error, received_at) VALUES ($1, $2, $3)`,
		raw, cause.Error(), now)
	return err
}

// entrySavepoint stores one entry in its own savepoint; on error it rolls the
// savepoint back and returns the cause.
func (h *handler) entrySavepoint(ctx context.Context, tx pgx.Tx, raw json.RawMessage, now time.Time) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if err := h.storeEntry(ctx, sp, raw, now); err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	return sp.Commit(ctx)
}

func (h *handler) storeEntry(ctx context.Context, tx pgx.Tx, raw json.RawMessage, now time.Time) error {
	var e entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("parse entry: %w", err)
	}
	if e.ID == "" {
		return errors.New("entry has no id")
	}
	var acctID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM ig_accounts WHERE ig_user_id = $1`, e.ID).Scan(&acctID); err != nil {
		return fmt.Errorf("account %q: %w", e.ID, err)
	}
	for _, c := range e.Changes {
		if c.Field != "comments" {
			continue
		}
		if err := h.storeComment(ctx, tx, e, acctID, c.Value, now); err != nil {
			return err
		}
	}
	for _, m := range e.Messaging {
		if err := h.storeMessage(ctx, tx, e.ID, m, now); err != nil {
			return err
		}
	}
	return nil
}

func (h *handler) storeComment(ctx context.Context, tx pgx.Tx, e entry, acctID int64, value json.RawMessage, now time.Time) error {
	var v commentValue
	if err := json.Unmarshal(value, &v); err != nil {
		return fmt.Errorf("parse comment: %w", err)
	}
	if v.ID == "" || v.From.ID == "" || v.Media.ID == "" {
		return errors.New("comment lacks id, from.id or media.id")
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO comments (comment_id, ig_account_id, media_id, text, payload, commented_at, received_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
		v.ID, acctID, v.Media.ID, v.Text, value, time.Unix(e.Time, 0).UTC(), now)
	if err != nil {
		return fmt.Errorf("insert comment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return h.enqueue(ctx, tx, RouteArgs{Source: "comment", CommentID: v.ID, AccountID: e.ID, Entry: value})
}

func (h *handler) storeMessage(ctx context.Context, tx pgx.Tx, accountID string, raw json.RawMessage, now time.Time) error {
	var m messagingItem
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("parse messaging: %w", err)
	}
	var mid string
	switch {
	case m.Message != nil && m.Message.IsEcho:
		return nil // our own message coming back
	case m.Message != nil:
		mid = m.Message.Mid
	case m.Postback != nil:
		mid = m.Postback.Mid
	default:
		return errors.New("messaging item is neither message nor postback")
	}
	if mid == "" || m.Sender.ID == "" {
		return errors.New("messaging item lacks mid or sender.id")
	}
	tag, err := tx.Exec(ctx, `INSERT INTO message_dedup (mid, seen_at) VALUES ($1, $2) ON CONFLICT DO NOTHING`, mid, now)
	if err != nil {
		return fmt.Errorf("insert message_dedup: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return h.enqueue(ctx, tx, RouteArgs{Source: "message", AccountID: accountID, Entry: raw})
}

func (h *handler) enqueue(ctx context.Context, tx pgx.Tx, a RouteArgs) error {
	if _, err := h.river.InsertTx(ctx, tx, a, nil); err != nil {
		return fmt.Errorf("insert route job: %w", err)
	}
	return nil
}

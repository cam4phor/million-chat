package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/store"
)

var errBadSignedRequest = errors.New("web: invalid signed_request")

// ParseSignedRequest checks Meta's signed_request (`<sig>.<payload>`, both
// base64url, padded or not): the signature is HMAC-SHA256 of the payload part
// as sent, compared in constant time, and the payload's algorithm must be
// HMAC-SHA256. It returns the payload object. Errors never carry the input.
func ParseSignedRequest(sr string, appSecret []byte) (map[string]any, error) {
	sigPart, payloadPart, ok := strings.Cut(sr, ".")
	if !ok || sigPart == "" || payloadPart == "" {
		return nil, errBadSignedRequest
	}
	sig, err := decodeB64URL(sigPart)
	if err != nil {
		return nil, errBadSignedRequest
	}
	payload, err := decodeB64URL(payloadPart)
	if err != nil {
		return nil, errBadSignedRequest
	}
	m := hmac.New(sha256.New, appSecret)
	m.Write([]byte(payloadPart))
	if !hmac.Equal(sig, m.Sum(nil)) {
		return nil, errBadSignedRequest
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber() // ids above 2^53 must keep every digit
	if err := dec.Decode(&out); err != nil || out == nil {
		return nil, errBadSignedRequest
	}
	if alg, _ := out["algorithm"].(string); !strings.EqualFold(alg, "HMAC-SHA256") {
		return nil, errBadSignedRequest
	}
	return out, nil
}

func decodeB64URL(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// metaUser reads and verifies the request's signed_request and returns the
// user_id. On failure it has answered 400 with no detail.
func metaUser(w http.ResponseWriter, r *http.Request, appSecret string) (string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return "", false
	}
	p, err := ParseSignedRequest(r.PostForm.Get("signed_request"), []byte(appSecret))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return "", false
	}
	var uid string
	switch v := p["user_id"].(type) {
	case string:
		uid = v
	case json.Number:
		uid = v.String()
	}
	if !allDigits(uid) {
		w.WriteHeader(http.StatusBadRequest)
		return "", false
	}
	return uid, true
}

// deauthorizeUser closes every account whose owner is igUserID (design §9.5).
// It returns the first such account's id, or 0.
func (svc *Service) deauthorizeUser(r *http.Request, igUserID string) (int64, error) {
	rows, err := svc.d.Pool.Query(r.Context(), `SELECT id FROM ig_accounts WHERE ig_user_id = $1 ORDER BY id`, igUserID)
	if err != nil {
		return 0, fmt.Errorf("web: deauthorize: find accounts: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, fmt.Errorf("web: deauthorize: find accounts: %w", err)
	}
	for _, id := range ids {
		if err := svc.closeAccount(r.Context(), id, "deauthorized"); err != nil {
			return 0, err
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	return ids[0], nil
}

// deauth is POST /meta/deauth.
func deauth(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uid, ok := metaUser(w, r, svc.d.Cfg.AppSecret)
		if !ok {
			return
		}
		if _, err := svc.deauthorizeUser(r, uid); err != nil {
			serverError(w, "deauthorize", err)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

// deleteData is POST /meta/delete: the user's own account is closed as in
// deauth, and their contact data is removed from every account.
func deleteData(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uid, ok := metaUser(w, r, svc.d.Cfg.AppSecret)
		if !ok {
			return
		}
		ctx := r.Context()
		acct, err := svc.deauthorizeUser(r, uid)
		if err != nil {
			serverError(w, "delete", err)
			return
		}
		code := randomHex(8)
		err = store.InTx(ctx, svc.d.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id FROM ig_accounts ORDER BY id`)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := store.DeleteContactData(ctx, tx, id, uid); err != nil {
					return err
				}
			}
			var owner *int64
			if acct != 0 {
				owner = &acct
			}
			_, err = tx.Exec(ctx, `INSERT INTO deletion_requests (code, ig_account_id, ig_user_id, status, created_at) VALUES ($1, $2, $3, 'done', $4)`,
				code, owner, uid, svc.d.Clock.Now())
			return err
		})
		if err != nil {
			serverError(w, "delete", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"url":               svc.d.Cfg.PublicURL + "/meta/delete/status/" + code,
			"confirmation_code": code,
		})
	}
}

var codeRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// deleteStatus is GET /meta/delete/status/{code}.
func deleteStatus(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := r.PathValue("code")
		if !codeRE.MatchString(code) {
			http.NotFound(w, r)
			return
		}
		var at, status string
		err := svc.d.Pool.QueryRow(r.Context(), `SELECT status, to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') FROM deletion_requests WHERE code = $1`, code).Scan(&status, &at)
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			serverError(w, "delete status", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, "<!doctype html><title>Data deletion</title><p>Deletion request %s: completed on %s</p>\n", html.EscapeString(code), html.EscapeString(at))
	}
}

func registerMeta(mux *http.ServeMux, svc *Service, _ Deps) {
	mux.HandleFunc("POST /meta/deauth", deauth(svc))
	mux.HandleFunc("POST /meta/delete", deleteData(svc))
	mux.HandleFunc("GET /meta/delete/status/{code}", deleteStatus(svc))
}

// serverError logs err (never the request) and answers a bare 500.
func serverError(w http.ResponseWriter, what string, err error) {
	slog.Error("web: meta callback", "op", what, "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// allDigits reports whether s is a non-empty run of ASCII digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

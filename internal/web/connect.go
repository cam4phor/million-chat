package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/store"
)

// stateTTL is how long an Instagram Login state is valid.
const stateTTL = 10 * time.Minute

var (
	// ErrConnectedElsewhere: another workspace already owns this Instagram account.
	ErrConnectedElsewhere = errors.New("web: instagram account is connected to another workspace")
	// ErrUsedElsewhere: another workspace owned this account and has since
	// disconnected it (or Meta deauthorized it). Moving an account between
	// workspaces is not supported until the hosted edition (R54).
	ErrUsedElsewhere = errors.New("web: instagram account was used in another workspace")
	// ErrNotFound: no such account in the session's workspace.
	ErrNotFound = errors.New("web: not found")
)

// redirectURI is where Instagram sends the browser back; the authorize and
// exchange calls must use the same value.
func (s *server) redirectURI() string { return s.d.Cfg.AdminURL + "/auth/instagram/callback" }

// Connect stores the account's token and profile and creates its buckets in
// one transaction. After the commit, with no transaction open, it subscribes
// the account's webhooks: success sets last_subscribed_ok and status active,
// failure sets status unsubscribed (the hourly check retries). A reconnect of
// the same workspace's account replaces the token and lifts only the pause
// that waits for a reconnect (R53).
func (svc *Service) Connect(ctx context.Context, ws int64, g meta.TokenGrant, p meta.Profile) (int64, error) {
	return svc.connect(ctx, ws, p, func(tx pgx.Tx, acct int64) error {
		if _, err := tx.Exec(ctx, `UPDATE ig_accounts SET login_kind = 'instagram' WHERE id = $1`, acct); err != nil {
			return fmt.Errorf("set login kind: %w", err)
		}
		return store.SaveToken(ctx, tx, svc.d.Box, acct, g.Token, g.ExpiresAt)
	})
}

// ConnectFacebook connects the Instagram account linked to Page p with
// Facebook Login: the Page token becomes the account's token (it has no
// expiry) and DMs go out through the Page. Otherwise it is Connect.
func (svc *Service) ConnectFacebook(ctx context.Context, ws int64, p meta.Page) (int64, error) {
	if p.ID == "" || p.Token == "" {
		return 0, errors.New("web: connect facebook: page has no id or token")
	}
	prof := meta.Profile{IGUserID: p.IGUserID, Username: p.IGUsername, PictureURL: p.IGPictureURL}
	return svc.connect(ctx, ws, prof, func(tx pgx.Tx, acct int64) error {
		sealed := svc.d.Box.Seal([]byte(p.Token))
		if _, err := tx.Exec(ctx, `UPDATE ig_accounts SET login_kind = 'facebook', token_enc = $2, token_expires_at = NULL,
			page_id = $3, page_name = $4, page_token_enc = $2 WHERE id = $1`, acct, sealed, p.ID, p.Name); err != nil {
			return fmt.Errorf("save page token: %w", err)
		}
		return nil
	})
}

// connect is Connect's transaction and subscribe, with save storing the
// account's credentials inside the transaction.
func (svc *Service) connect(ctx context.Context, ws int64, p meta.Profile, save func(tx pgx.Tx, acct int64) error) (int64, error) {
	if p.IGUserID == "" {
		return 0, errors.New("web: connect: profile has no Instagram user id")
	}
	now := svc.d.Clock.Now()
	var acct int64
	err := store.InTx(ctx, svc.d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES ($1, $2) ON CONFLICT (ig_user_id) DO NOTHING`, ws, p.IGUserID); err != nil {
			return fmt.Errorf("insert account: %w", err)
		}
		var owner int64
		var status string
		if err := tx.QueryRow(ctx, `SELECT id, workspace_id, status FROM ig_accounts WHERE ig_user_id = $1 FOR UPDATE`, p.IGUserID).Scan(&acct, &owner, &status); err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		if owner != ws {
			if status == "disconnected" || status == "deauthorized" {
				return ErrUsedElsewhere
			}
			return ErrConnectedElsewhere
		}
		if _, err := tx.Exec(ctx, `UPDATE ig_accounts SET username = $2, picture_url = $3, connected_at = $4, status = 'unsubscribed' WHERE id = $1`,
			acct, p.Username, p.PictureURL, now); err != nil {
			return fmt.Errorf("update account: %w", err)
		}
		if err := save(tx, acct); err != nil {
			return err
		}
		if err := store.CreateBuckets(ctx, tx, acct, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE rate_buckets SET paused_until = NULL
			WHERE ig_account_id = $1 AND limit_kind = 'all' AND paused_until >= $2`, acct, now.Add(365*24*time.Hour)); err != nil {
			return fmt.Errorf("lift reconnect pause: %w", err)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrConnectedElsewhere) || errors.Is(err, ErrUsedElsewhere) {
			return 0, err
		}
		return 0, fmt.Errorf("web: connect: %w", err)
	}
	// R39: no transaction is open during the Meta call. The account is
	// already committed as unsubscribed; a dropped request must not lose the
	// subscribe result.
	ctx = context.WithoutCancel(ctx)
	if serr := svc.d.Meta.Subscribe(ctx, acct); serr != nil {
		slog.Warn("web: subscribe after connect failed", "account", acct, "err", serr)
	} else {
		_, err = svc.d.Pool.Exec(ctx, `UPDATE ig_accounts SET last_subscribed_ok = $2, status = 'active' WHERE id = $1`, acct, svc.d.Clock.Now())
	}
	if err != nil {
		return acct, fmt.Errorf("web: record subscribe result for account %d: %w", acct, err)
	}
	return acct, nil
}

// Disconnect unpublishes the account's active and paused workflows, clears
// its token, sets status disconnected and pauses the `all` bucket until a
// reconnect. An account outside workspace ws is ErrNotFound.
func (svc *Service) Disconnect(ctx context.Context, ws, acct int64) error {
	var one int
	err := svc.d.Pool.QueryRow(ctx, `SELECT 1 FROM ig_accounts WHERE id = $1 AND workspace_id = $2`, acct, ws).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("web: disconnect: find account: %w", err)
	}
	return svc.closeAccount(ctx, acct, "disconnected")
}

// closeAccount unpublishes the account's active and paused workflows, clears
// its token, sets status (disconnected, or deauthorized by Meta) and pauses
// the `all` bucket until a reconnect (raise-only). Idempotent.
func (svc *Service) closeAccount(ctx context.Context, acct int64, status string) error {
	rows, err := svc.d.Pool.Query(ctx, `SELECT id FROM workflows WHERE ig_account_id = $1 AND status IN ('active', 'paused') ORDER BY id`, acct)
	if err != nil {
		return fmt.Errorf("web: close account: list workflows: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("web: close account: list workflows: %w", err)
	}
	for _, id := range ids {
		if err := engine.Unpublish(ctx, svc.d.Pool, svc.d.Clock, id); err != nil {
			return fmt.Errorf("web: close account: unpublish workflow %d: %w", id, err)
		}
	}
	now := svc.d.Clock.Now()
	return store.InTx(ctx, svc.d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE ig_accounts SET token_enc = NULL, token_expires_at = NULL, status = $2,
			page_id = NULL, page_name = NULL, page_token_enc = NULL WHERE id = $1`, acct, status); err != nil {
			return fmt.Errorf("web: close account: clear token: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE rate_buckets SET paused_until = GREATEST(COALESCE(paused_until, $2), $2)
			WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct, now.Add(store.AccountPauseUntilReconnect)); err != nil {
			return fmt.Errorf("web: close account: pause account: %w", err)
		}
		return nil
	})
}

// connectStart stores a fresh state for this session and sends the browser to
// Instagram's authorize page.
func (s *server) connectStart(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	now := s.d.Clock.Now()
	state := randomHex(32)
	err := store.InTx(r.Context(), s.d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `DELETE FROM oauth_states WHERE created_at < $1`, now.Add(-stateTTL)); err != nil {
			return err
		}
		_, err := tx.Exec(r.Context(), `INSERT INTO oauth_states (state, session_id, created_at) VALUES ($1, $2, $3)`, state, sess.ID, now)
		return err
	})
	if err != nil {
		slog.Error("web: store oauth state", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.d.Accounts.AuthorizeURL(state, s.redirectURI()), http.StatusSeeOther)
}

// connectCallback finishes Instagram Login. Every failure renders one error
// page and changes no account row.
func (s *server) connectCallback(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	ctx := r.Context()
	q := r.URL.Query()
	fail := func(status int, reason string) {
		s.render(w, status, "connect_error", pageData{Title: "Could not connect", CSRF: sess.CSRF, SignedIn: true, Error: reason})
	}

	state := q.Get("state")
	if !isHex(state, 32) {
		fail(http.StatusBadRequest, "The sign-in link was missing or not valid.")
		return
	}
	// Single use: the row is deleted whatever happens next. Only the session
	// that started it can use it.
	var created time.Time
	err := s.d.Pool.QueryRow(ctx, `DELETE FROM oauth_states WHERE state = $1 AND session_id = $2 AND NOT facebook RETURNING created_at`, state, sess.ID).Scan(&created)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(http.StatusBadRequest, "The sign-in link was not recognised or was already used.")
		return
	}
	if err != nil {
		slog.Error("web: use oauth state", "err", err)
		fail(http.StatusInternalServerError, "Something went wrong on our side.")
		return
	}
	if s.d.Clock.Now().Sub(created) > stateTTL {
		fail(http.StatusBadRequest, "The sign-in link expired after 10 minutes.")
		return
	}
	if q.Get("error") != "" {
		fail(http.StatusBadRequest, "Instagram did not give us access; the connection was cancelled.")
		return
	}
	code := q.Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "Instagram did not send an authorization code.")
		return
	}
	grant, err := s.d.Accounts.ExchangeCode(ctx, code, s.redirectURI())
	if err != nil {
		slog.Warn("web: exchange code", "err", err)
		fail(http.StatusBadGateway, "Instagram would not accept the sign-in code.")
		return
	}
	prof, err := s.d.Accounts.Me(ctx, grant.Token)
	if err != nil {
		slog.Warn("web: read profile", "err", err)
		fail(http.StatusBadGateway, "We could not read the Instagram account's profile.")
		return
	}
	if prof.IGUserID == "" {
		fail(http.StatusBadGateway, "We could not read the Instagram account's profile.")
		return
	}
	if _, err := s.svc.Connect(ctx, sess.WorkspaceID, grant, prof); err != nil {
		if errors.Is(err, ErrUsedElsewhere) {
			fail(http.StatusConflict, "This Instagram account was used in another workspace. Moving it between workspaces is not supported yet.")
			return
		}
		if errors.Is(err, ErrConnectedElsewhere) {
			fail(http.StatusConflict, "This Instagram account is connected to another workspace. Disconnect it there first.")
			return
		}
		slog.Error("web: connect", "err", err)
		fail(http.StatusInternalServerError, "Something went wrong on our side.")
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// disconnect is POST /api/accounts/{id}/disconnect.
func (s *server) disconnect(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	switch err := s.svc.Disconnect(r.Context(), sess.WorkspaceID, id); {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case err != nil:
		slog.Error("web: disconnect", "account", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "disconnected"})
	}
}

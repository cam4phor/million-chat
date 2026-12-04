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

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/store"
)

// ErrNoLinkedPage: none of the Pages the Facebook user manages is linked to
// the Instagram account.
var ErrNoLinkedPage = errors.New("web: no facebook page is linked to the instagram account")

// pageRedirectURI is where Facebook Login sends the browser back.
func (s *server) pageRedirectURI() string { return s.d.Cfg.AdminURL + "/auth/facebook/callback" }

// LinkPage stores the token of the Page in pages that is linked to account
// acct's Instagram account. An account outside workspace ws, or one that is
// disconnected, is ErrNotFound.
func (svc *Service) LinkPage(ctx context.Context, ws, acct int64, pages []meta.Page) (meta.Page, error) {
	igUserID, err := svc.linkableAccount(ctx, ws, acct)
	if err != nil {
		return meta.Page{}, err
	}
	for _, p := range pages {
		if p.IGUserID == igUserID {
			if err := store.SavePageToken(ctx, svc.d.Pool, svc.d.Box, acct, p.ID, p.Name, p.Token); err != nil {
				return meta.Page{}, fmt.Errorf("web: link page: %w", err)
			}
			return p, nil
		}
	}
	return meta.Page{}, ErrNoLinkedPage
}

// UnlinkPage removes the account's Page; DMs go back to the Instagram token.
func (svc *Service) UnlinkPage(ctx context.Context, ws, acct int64) error {
	var one int
	err := svc.d.Pool.QueryRow(ctx, `SELECT 1 FROM ig_accounts WHERE id = $1 AND workspace_id = $2 AND login_kind = 'instagram'`, acct, ws).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("web: unlink page: %w", err)
	}
	return store.ClearPageToken(ctx, svc.d.Pool, acct)
}

// linkableAccount returns the ig_user_id of a connected account of ws.
func (svc *Service) linkableAccount(ctx context.Context, ws, acct int64) (string, error) {
	var igUserID string
	err := svc.d.Pool.QueryRow(ctx, `SELECT ig_user_id FROM ig_accounts
		WHERE id = $1 AND workspace_id = $2 AND status IN ('active', 'unsubscribed') AND login_kind = 'instagram'`, acct, ws).Scan(&igUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("web: find account: %w", err)
	}
	return igUserID, nil
}

// pageStart is GET /auth/facebook/start: Connect with Facebook. With
// ?account=ID it instead links a Page to that Instagram Login account. It
// stores a state bound to this session (and account), then sends the browser
// to Facebook Login.
func (s *server) pageStart(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	if s.d.Pages == nil {
		s.notFound(w, sess)
		return
	}
	var acct *int64
	if a := r.URL.Query().Get("account"); a != "" {
		id, err := strconv.ParseInt(a, 10, 64)
		if err != nil {
			s.notFound(w, sess)
			return
		}
		if _, err := s.svc.linkableAccount(r.Context(), sess.WorkspaceID, id); err != nil {
			s.failure(w, sess, "link page", err)
			return
		}
		acct = &id
	}
	now := s.d.Clock.Now()
	state := randomHex(32)
	err := store.InTx(r.Context(), s.d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `DELETE FROM oauth_states WHERE created_at < $1`, now.Add(-stateTTL)); err != nil {
			return err
		}
		_, err := tx.Exec(r.Context(), `INSERT INTO oauth_states (state, session_id, created_at, ig_account_id, facebook) VALUES ($1, $2, $3, $4, true)`,
			state, sess.ID, now, acct)
		return err
	})
	if err != nil {
		slog.Error("web: store page oauth state", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.d.Pages.PageAuthorizeURL(state, s.pageRedirectURI()), http.StatusSeeOther)
}

// pageCallback finishes Facebook Login. Every failure renders one error page
// and leaves the account's Page link as it was.
func (s *server) pageCallback(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	ctx := r.Context()
	q := r.URL.Query()
	fail := func(status int, reason string) {
		s.render(w, status, "connect_error", pageData{Title: "Could not link the Facebook Page", CSRF: sess.CSRF, SignedIn: true, Error: reason})
	}
	if s.d.Pages == nil {
		s.notFound(w, sess)
		return
	}
	state := q.Get("state")
	if !isHex(state, 32) {
		fail(http.StatusBadRequest, "The sign-in link was missing or not valid.")
		return
	}
	var acct *int64
	var created time.Time
	err := s.d.Pool.QueryRow(ctx, `DELETE FROM oauth_states WHERE state = $1 AND session_id = $2 AND facebook
		RETURNING created_at, ig_account_id`, state, sess.ID).Scan(&created, &acct)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(http.StatusBadRequest, "The sign-in link was not recognised or was already used.")
		return
	}
	if err != nil {
		slog.Error("web: use page oauth state", "err", err)
		fail(http.StatusInternalServerError, "Something went wrong on our side.")
		return
	}
	if s.d.Clock.Now().Sub(created) > stateTTL {
		fail(http.StatusBadRequest, "The sign-in link expired after 10 minutes.")
		return
	}
	if q.Get("error") != "" {
		fail(http.StatusBadRequest, "Facebook did not give us access; the Page was not linked.")
		return
	}
	code := q.Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "Facebook did not send an authorization code.")
		return
	}
	pages, err := s.d.Pages.ExchangePages(ctx, code, s.pageRedirectURI())
	if err != nil {
		slog.Warn("web: exchange facebook code", "err", err)
		fail(http.StatusBadGateway, "Facebook would not accept the sign-in code, or we could not read your Pages.")
		return
	}
	if acct == nil {
		s.connectPages(w, r, sess, pages, fail)
		return
	}
	p, err := s.svc.LinkPage(ctx, sess.WorkspaceID, *acct, pages)
	switch {
	case errors.Is(err, ErrNoLinkedPage):
		fail(http.StatusConflict, "None of the Facebook Pages you gave access to is linked to this Instagram account. "+
			"Link the Page to the account in Meta Business Suite, then connect again and select that Page.")
		return
	case errors.Is(err, ErrNotFound):
		fail(http.StatusNotFound, "This Instagram account is no longer connected.")
		return
	case err != nil:
		slog.Error("web: link page", "account", *acct, "err", err)
		fail(http.StatusInternalServerError, "Something went wrong on our side.")
		return
	}
	slog.Info("web: facebook page linked", "account", *acct, "page", p.ID)
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// unlinkPage is POST /settings/accounts/{id}/page/unlink.
func (s *server) unlinkPage(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	if err := s.svc.UnlinkPage(r.Context(), sess.WorkspaceID, id); err != nil {
		s.failure(w, sess, "unlink page", err)
		return
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// connectPages connects, with Facebook Login, every Instagram account linked
// to one of pages. Accounts that another workspace owns are skipped; the
// browser goes home if at least one connected.
func (s *server) connectPages(w http.ResponseWriter, r *http.Request, sess Session, pages []meta.Page, fail func(int, string)) {
	var connected, elsewhere int
	for _, p := range pages {
		if p.IGUserID == "" {
			continue
		}
		_, err := s.svc.ConnectFacebook(r.Context(), sess.WorkspaceID, p)
		switch {
		case err == nil:
			connected++
		case errors.Is(err, ErrConnectedElsewhere) || errors.Is(err, ErrUsedElsewhere):
			elsewhere++
		default:
			slog.Error("web: connect facebook", "page", p.ID, "err", err)
			fail(http.StatusInternalServerError, "Something went wrong on our side.")
			return
		}
	}
	switch {
	case connected > 0:
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case elsewhere > 0:
		fail(http.StatusConflict, "This Instagram account is connected to another workspace. Disconnect it there first.")
	default:
		fail(http.StatusConflict, "None of the Facebook Pages you gave access to has an Instagram professional account linked. "+
			"Link the Instagram account to its Page in Meta Business Suite, then connect again and select that Page.")
	}
}

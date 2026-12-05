package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	sessionCookie = "mc_session"
	idleExpiry    = 7 * 24 * time.Hour
	// touchEvery limits last_seen_at writes to one a minute per session.
	touchEvery = time.Minute
)

// Session is a signed-in browser. WorkspaceID scopes every query it makes.
type Session struct {
	ID          string
	UserID      int64
	WorkspaceID int64
	CSRF        string
}

type sessionKey struct{}

// FromContext returns the request's session, set by the session middleware.
func FromContext(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(sessionKey{}).(Session)
	return s, ok
}

func withSession(ctx context.Context, s Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, s)
}

// CreateSession signs userID in to the workspace the user owns.
func (svc *Service) CreateSession(ctx context.Context, userID int64) (Session, error) {
	var ws int64
	err := svc.d.Pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE owner_id = $1 ORDER BY id LIMIT 1`, userID).Scan(&ws)
	if err != nil {
		return Session{}, fmt.Errorf("web: workspace of user %d: %w", userID, err)
	}
	s := Session{ID: randomHex(32), UserID: userID, WorkspaceID: ws, CSRF: randomHex(32)}
	now := svc.d.Clock.Now()
	_, err = svc.d.Pool.Exec(ctx, `INSERT INTO sessions (id, user_id, workspace_id, csrf, created_at, last_seen_at) VALUES ($1, $2, $3, $4, $5, $5)`,
		s.ID, s.UserID, s.WorkspaceID, s.CSRF, now)
	if err != nil {
		return Session{}, fmt.Errorf("web: create session: %w", err)
	}
	return s, nil
}

// LookupSession returns the session with this id if it was used within the
// idle expiry. An expired session is deleted.
func (svc *Service) LookupSession(ctx context.Context, id string) (Session, bool, error) {
	sess, ok, _, err := svc.lookupSession(ctx, id)
	return sess, ok, err
}

// lookupSession is LookupSession that also reports whether last_seen_at
// moved, so the caller can slide the cookie's MaxAge with it.
func (svc *Service) lookupSession(ctx context.Context, id string) (sess Session, ok, touched bool, err error) {
	if !isHex(id, 32) {
		return Session{}, false, false, nil
	}
	s := Session{ID: id}
	var lastSeen time.Time
	err = svc.d.Pool.QueryRow(ctx, `SELECT user_id, workspace_id, csrf, last_seen_at FROM sessions WHERE id = $1`, id).
		Scan(&s.UserID, &s.WorkspaceID, &s.CSRF, &lastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, false, nil
	}
	if err != nil {
		return Session{}, false, false, fmt.Errorf("web: load session: %w", err)
	}
	now := svc.d.Clock.Now()
	if now.Sub(lastSeen) > idleExpiry {
		return Session{}, false, false, svc.DeleteSession(ctx, id)
	}
	if now.Sub(lastSeen) >= touchEvery {
		if _, err := svc.d.Pool.Exec(ctx, `UPDATE sessions SET last_seen_at = $2 WHERE id = $1`, id, now); err != nil {
			return Session{}, false, false, fmt.Errorf("web: touch session: %w", err)
		}
		touched = true
	}
	return s, true, touched, nil
}

// DeleteSession signs a session out.
func (svc *Service) DeleteSession(ctx context.Context, id string) error {
	if _, err := svc.d.Pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, id); err != nil {
		return fmt.Errorf("web: delete session: %w", err)
	}
	return nil
}

// api wraps a JSON route: no session → 401 JSON; a write without the
// X-CSRF-Token header matching the session → 403.
func (s *server) api(h http.Handler) http.Handler { return s.withSession(true, h) }

// page wraps a UI route: no session → 303 to /login; a write without the
// csrf form field matching the session → 403.
func (s *server) page(h http.Handler) http.Handler { return s.withSession(false, h) }

func (s *server) withSession(api bool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sess Session
		ok, touched := false, false
		if c, err := r.Cookie(sessionCookie); err == nil {
			var lerr error
			if sess, ok, touched, lerr = s.svc.lookupSession(r.Context(), c.Value); lerr != nil {
				slog.Error("web: session", "err", lerr)
				if api {
					writeError(w, http.StatusInternalServerError, "internal error")
				} else {
					http.Error(w, "internal error", http.StatusInternalServerError)
				}
				return
			}
		}
		if !ok {
			if api {
				writeError(w, http.StatusUnauthorized, "sign in first")
			} else {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			}
			return
		}
		if !safeMethod(r.Method) && !validCSRF(sess.CSRF, csrfFromRequest(r, api)) {
			if api {
				writeError(w, http.StatusForbidden, "missing or wrong CSRF token")
			} else {
				http.Error(w, "missing or wrong CSRF token; reload the page and try again", http.StatusForbidden)
			}
			return
		}
		if touched {
			// Idle expiry: the cookie's 7 days restart with last_seen_at.
			s.setSessionCookie(w, sess.ID)
		}
		h.ServeHTTP(w, r.WithContext(withSession(r.Context(), sess)))
	})
}

// setSessionCookie gives the browser its session id.
func (s *server) setSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: id, Path: "/", MaxAge: int(idleExpiry / time.Second),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.d.Cfg.Secure,
	})
}

func (s *server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.d.Cfg.Secure,
	})
}

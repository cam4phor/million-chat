package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

const (
	bcryptCost     = 12
	MinPasswordLen = 12
	// Login limit (design §9.5): 5 failed tries per 15 minutes per email,
	// and 20 per IP.
	failWindow       = 15 * time.Minute
	maxEmailFailures = 5
	maxIPFailures    = 20
)

var (
	// ErrBadLogin is a wrong password or an unknown email: the two look the same.
	ErrBadLogin = errors.New("wrong email or password")
	// ErrRateLimited is too many failed tries for the email or the IP.
	ErrRateLimited = errors.New("too many failed sign-in attempts")
)

const (
	msgBadLogin    = "Wrong email or password."
	msgRateLimited = "Too many failed sign-in attempts. Try again in 15 minutes."
)

// dummyHash is compared against when the email is unknown, so an unknown
// email costs the same bcrypt time as a wrong password.
var dummyHash = sync.OnceValue(func() []byte {
	h, err := bcrypt.GenerateFromPassword([]byte("million-chat dummy password"), bcryptCost)
	if err != nil {
		panic(err)
	}
	return h
})

func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

// SetPassword is `mc admin set-password`: it creates the user and the
// user's workspace on the first run, and afterwards changes only the
// password hash. A changed password signs out the user's sessions.
func SetPassword(ctx context.Context, pool *pgxpool.Pool, email, password string) error {
	email = normalizeEmail(email)
	if email == "" || !strings.Contains(email, "@") {
		return errors.New("the email must be an address like you@example.com")
	}
	if utf8.RuneCountInString(password) < MinPasswordLen {
		return fmt.Errorf("the password must be at least %d characters", MinPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `UPDATE users SET password_hash = $2 WHERE email = $1 RETURNING id`, email, string(hash)).Scan(&id)
		if err == nil {
			_, err = tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, id)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id`, email, string(hash)).Scan(&id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO workspaces (owner_id) VALUES ($1)`, id)
		return err
	})
}

// Login checks the rate limit, then the password, and opens a session. A
// limited email or IP gets ErrRateLimited even with the right password.
func (svc *Service) Login(ctx context.Context, email, password, ip string) (Session, error) {
	email = normalizeEmail(email)
	emailKey, ipKey := "email:"+email, "ip:"+ip
	now := svc.d.Clock.Now()
	cutoff := now.Add(-failWindow)

	if _, err := svc.d.Pool.Exec(ctx, `DELETE FROM login_failures WHERE at <= $1`, cutoff); err != nil {
		return Session{}, fmt.Errorf("web: prune login failures: %w", err)
	}
	var byEmail, byIP int
	err := svc.d.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE key = $1), count(*) FILTER (WHERE key = $2)
		FROM login_failures WHERE key IN ($1, $2) AND at > $3`, emailKey, ipKey, cutoff).Scan(&byEmail, &byIP)
	if err != nil {
		return Session{}, fmt.Errorf("web: count login failures: %w", err)
	}
	if byEmail >= maxEmailFailures || byIP >= maxIPFailures {
		return Session{}, ErrRateLimited
	}

	var userID int64
	var hash *string
	err = svc.d.Pool.QueryRow(ctx, `SELECT id, password_hash FROM users WHERE email = $1`, email).Scan(&userID, &hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Session{}, fmt.Errorf("web: load user: %w", err)
	}
	ok := false
	if err == nil && hash != nil {
		ok = bcrypt.CompareHashAndPassword([]byte(*hash), []byte(password)) == nil
	} else {
		_ = bcrypt.CompareHashAndPassword(dummyHash(), []byte(password))
	}
	if !ok {
		if _, err := svc.d.Pool.Exec(ctx, `INSERT INTO login_failures (key, at) VALUES ($1, $3), ($2, $3)`, emailKey, ipKey, now); err != nil {
			return Session{}, fmt.Errorf("web: record login failure: %w", err)
		}
		return Session{}, ErrBadLogin
	}
	if _, err := svc.d.Pool.Exec(ctx, `DELETE FROM login_failures WHERE key = $1`, emailKey); err != nil {
		return Session{}, fmt.Errorf("web: clear login failures: %w", err)
	}
	return svc.CreateSession(ctx, userID)
}

// clientIP is the host part of r.RemoteAddr; no proxy header is trusted.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// loginPage is GET /login: the sign-in form with a pre-session CSRF token.
func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if _, ok, _ := s.svc.LookupSession(r.Context(), c.Value); ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	s.render(w, http.StatusOK, "login", pageData{Title: "Sign in", CSRF: s.preToken(w, r)})
}

// login is POST /auth/login.
func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if !validPreToken(r) {
		http.Error(w, "missing or wrong CSRF token; reload the sign-in page and try again", http.StatusForbidden)
		return
	}
	sess, err := s.svc.Login(r.Context(), r.PostFormValue("email"), r.PostFormValue("password"), clientIP(r))
	switch {
	case errors.Is(err, ErrRateLimited):
		s.render(w, http.StatusTooManyRequests, "login", pageData{Title: "Sign in", CSRF: s.preToken(w, r), Error: msgRateLimited})
	case errors.Is(err, ErrBadLogin):
		s.render(w, http.StatusUnauthorized, "login", pageData{Title: "Sign in", CSRF: s.preToken(w, r), Error: msgBadLogin})
	case err != nil:
		slog.Error("web: login", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	default:
		s.clearPreToken(w)
		s.setSessionCookie(w, sess.ID)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

// logout is POST /auth/logout (session and CSRF checked by s.page).
func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	if err := s.svc.DeleteSession(r.Context(), sess.ID); err != nil {
		slog.Error("web: logout", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"time"
)

const (
	// preCookie protects the login form, which has no session yet: GET
	// /login sets it and the form echoes it (double submit).
	preCookie = "mc_csrf_pre"
	preTTL    = time.Hour
)

// randomHex is n random bytes in hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return hex.EncodeToString(b)
}

// isHex reports whether s is n bytes in lower-case hex.
func isHex(s string, n int) bool {
	if len(s) != 2*n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validCSRF compares a sent token with the expected one in constant time.
func validCSRF(want, got string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// csrfFromRequest is the X-CSRF-Token header for the API and the csrf form
// field for pages.
func csrfFromRequest(r *http.Request, api bool) string {
	if api {
		return r.Header.Get("X-CSRF-Token")
	}
	return r.PostFormValue("csrf")
}

// preToken returns the browser's pre-session token, setting a new cookie if
// it has none.
func (s *server) preToken(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(preCookie); err == nil && isHex(c.Value, 32) {
		return c.Value
	}
	tok := randomHex(32)
	http.SetCookie(w, &http.Cookie{
		Name: preCookie, Value: tok, Path: "/", MaxAge: int(preTTL / time.Second),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.d.Cfg.Secure,
	})
	return tok
}

// validPreToken checks the login form's csrf field against its cookie.
func validPreToken(r *http.Request) bool {
	c, err := r.Cookie(preCookie)
	if err != nil || !isHex(c.Value, 32) {
		return false
	}
	return validCSRF(c.Value, r.PostFormValue("csrf"))
}

func (s *server) clearPreToken(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: preCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.d.Cfg.Secure,
	})
}

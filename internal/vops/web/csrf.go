package web

// csrf.go — CSRF protection via the double-submit cookie pattern.
//
// On login the server sets a csrf_token cookie (not HttpOnly so the SPA JS can
// read it).  Every state-changing request from the browser must echo the cookie
// value in the X-CSRF-Token request header.  The withCSRF middleware validates
// that they match before the request reaches any handler.
//
// Why double-submit is sufficient here:
//   - SameSite=Strict on the session cookie already blocks cross-site cookie
//     delivery; this adds belt-and-suspenders coverage.
//   - Cross-origin JS cannot read a SameSite=Strict cookie, so it cannot forge
//     the matching X-CSRF-Token header value.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
)

const (
	csrfCookieName = "csrf_token"
	csrfHeaderName = "X-CSRF-Token"
)

// newCSRFToken returns a cryptographically random 32-byte hex token.
func newCSRFToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// isSecureRequest reports whether the request arrived over HTTPS, either
// directly (TLS) or via a trusted TLS-terminating reverse proxy.
func isSecureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// setCSRFCookie writes the csrf_token cookie.  HttpOnly is intentionally false
// so the SPA JS can read the value for the double-submit header.
func setCSRFCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookieName,
		Value:    token,
		Path:     "/",
		Secure:   isSecureRequest(r),
		SameSite: http.SameSiteStrictMode,
		HttpOnly: false,
		MaxAge:   86400, // 24 h — matches session TTL
	})
}

// clearCSRFCookie deletes the csrf_token cookie on logout.
func clearCSRFCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookieName,
		Value:    "",
		Path:     "/",
		Secure:   isSecureRequest(r),
		SameSite: http.SameSiteStrictMode,
		HttpOnly: false,
		MaxAge:   -1,
	})
}

// withCSRF enforces the double-submit CSRF pattern on state-changing methods
// (POST, PUT, DELETE, PATCH).  GET, HEAD, and OPTIONS are always passed through.
//
// The /login endpoint is explicitly exempted: there is no session (and therefore
// no CSRF cookie) at form-submission time.  Login CSRF (forcing another user to
// log in as the attacker) is an accepted residual risk here; SameSite=Strict
// mitigates it on modern browsers.
//
// On safe-method requests where the cookie is absent (e.g. a user whose session
// pre-dates this middleware), a new token is silently issued so that subsequent
// mutations succeed without requiring a re-login.
//
// Requests presenting a valid X-API-Key are exempt: machine-to-machine clients
// (vProx ingest) have no browser session or CSRF cookie. The key is validated
// here via apiKeyValid (and again by requireIngestAuth downstream).
func withCSRF(next http.Handler, basePath string, apiKeyValid func(string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			// Back-compat: seed the cookie for pre-existing sessions.
			if _, err := r.Cookie(csrfCookieName); err != nil {
				if tok, err := newCSRFToken(); err == nil {
					setCSRFCookie(w, r, tok)
				}
			}
			next.ServeHTTP(w, r)
			return
		}

		// The login POST has no session/cookie yet — exempt it.
		if r.URL.Path == "/login" || (basePath != "" && r.URL.Path == basePath+"/login") {
			next.ServeHTTP(w, r)
			return
		}

		// Machine-to-machine ingest requests carrying a valid API key have no
		// CSRF cookie; requireIngestAuth validates the key again downstream.
		// Restricted to the ingest routes so other endpoints always enforce CSRF.
		ingestPath := strings.TrimPrefix(r.URL.Path, basePath)
		if strings.HasPrefix(ingestPath, "/api/v1/ingest") {
			if key := strings.TrimSpace(r.Header.Get("X-API-Key")); key != "" && apiKeyValid != nil && apiKeyValid(key) {
				next.ServeHTTP(w, r)
				return
			}
		}

		cookie, err := r.Cookie(csrfCookieName)
		if err != nil || cookie.Value == "" {
			http.Error(w, "forbidden: missing csrf token", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(csrfHeaderName)), []byte(cookie.Value)) != 1 {
			http.Error(w, "forbidden: csrf token mismatch", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

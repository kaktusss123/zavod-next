package auth

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
	"github.com/kaktusss123/zavod-next/internal/transport/peertls"
)

type ctxKey struct{}

// Principal describes how an HTTP request was authenticated.
type Principal struct {
	Mode            string // "loopback" | "trusted_lan" | "session"
	SessionID       string
	Label           string
	CookieSessionID string
}

// PrincipalFromContext retrieves the authenticated Principal if present.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// IsLoopbackRequest reports whether r.RemoteAddr originates from 127.0.0.1 / ::1.
// Forwarded headers are deliberately ignored to prevent spoofing.
func IsLoopbackRequest(r *http.Request) bool {
	if r == nil || r.RemoteAddr == "" {
		return false
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

// ExtractBearerToken extracts a Bearer token from the Authorization header.
func ExtractBearerToken(r *http.Request) string {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(hdr) < 7 || !strings.EqualFold(hdr[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(hdr[7:])
}

// ExtractPeerCredential extracts a peer credential from Authorization Bearer or X-Zavod-Peer-Key.
func ExtractPeerCredential(r *http.Request) string {
	tok := ExtractBearerToken(r)
	if tok == "" {
		tok = strings.TrimSpace(r.Header.Get("X-Zavod-Peer-Key"))
	}
	if strings.ContainsRune(tok, 0) {
		return ""
	}
	return bindPeerCredential(tok, peerKey(r))
}

func peerKey(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return ""
	}
	return peertls.Fingerprint(r.TLS.PeerCertificates[0])
}

// Direct credentials are hashed with the client key proven by TLS. The NUL
// separator cannot occur in a wire token, including on the legacy endpoint.
func bindPeerCredential(credential, key string) string {
	if credential == "" || key == "" {
		return credential
	}
	return credential + "\x00" + key
}

// IsLoopbackHost reports whether rawHost (with optional port) names a loopback
// address (127.0.0.0/8, ::1, or localhost). Used to block DNS rebinding on the
// unauthenticated loopback HTTP listener.
func IsLoopbackHost(rawHost string) bool {
	host := strings.TrimSpace(rawHost)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if strings.ContainsAny(host, "% \t\r\n") {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

// Middleware enforces loopback trust, optional trusted-LAN mode, or sliding HttpOnly cookie / Bearer token auth.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := s.authenticateRequest(w, r)
		if !ok {
			convert.WriteError(w, domain.ErrUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), ctxKey{}, principal)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) authenticateRequest(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	// HTTPS always requires an operator session, including from a local proxy.
	// Unencrypted loopback trust also requires a loopback Host header to defeat DNS rebinding.
	if r.TLS == nil && IsLoopbackRequest(r) && IsLoopbackHost(r.Host) {
		return Principal{Mode: "loopback"}, true
	}
	if r.TLS == nil && s.trustedLAN {
		return Principal{Mode: "trusted_lan"}, true
	}

	if bearer := ExtractBearerToken(r); bearer != "" {
		sess, err := s.VerifyAuthToken(r.Context(), bearer)
		if err != nil {
			return Principal{}, false
		}
		return Principal{
			Mode:      "session",
			SessionID: sess.ID,
			Label:     sess.Label,
		}, true
	}

	if cookie, err := r.Cookie(s.cookieName); err == nil && strings.TrimSpace(cookie.Value) != "" {
		sess, err := s.VerifyAuthToken(r.Context(), cookie.Value)
		if err != nil {
			return Principal{}, false
		}
		s.SetSessionCookie(w, r, cookie.Value)
		return Principal{
			Mode:            "session",
			SessionID:       sess.ID,
			Label:           sess.Label,
			CookieSessionID: sess.ID,
		}, true
	}

	return Principal{}, false
}

// SetSessionCookie writes a long-lived sliding HttpOnly auth session cookie.
func (s *Service) SetSessionCookie(w http.ResponseWriter, r *http.Request, rawToken string) {
	secure := s.cookieSecure || (r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")))
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    rawToken,
		Path:     "/",
		MaxAge:   int(s.cookieMaxAge.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie clears the auth session cookie.
func (s *Service) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	secure := s.cookieSecure || (r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")))
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

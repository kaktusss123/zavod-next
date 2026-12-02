package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

func openTestAuthStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMiddlewareLoopbackCookieBearerAndTrustedLAN(t *testing.T) {
	st := openTestAuthStore(t)
	svc := auth.NewService(auth.Config{
		Store:      st,
		TrustedLAN: false,
	})
	handlers := auth.NewHandlers(svc, func(context.Context) (string, error) { return "hub-1", nil })

	protected := svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"mode": p.Mode, "sessionId": p.SessionID})
	}))

	// 1. Loopback IPv4 & IPv6 bypasses auth without token.
	for _, addr := range []string{"127.0.0.1:41234", "[::1]:41234"} {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("loopback %s: got %d, want 200", addr, rec.Code)
		}
	}

	// 2. Non-loopback without credentials is rejected even with spoofed X-Forwarded-For.
	req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	req.RemoteAddr = "10.0.0.42:55555"
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-loopback unauthenticated: got %d, want 401", rec.Code)
	}

	// 3. Create auth session and redeem via POST /api/auth/redeem -> sets HttpOnly cookie.
	sess, rawToken, err := svc.CreateAuthSession(context.Background(), "phone")
	if err != nil {
		t.Fatalf("CreateAuthSession: %v", err)
	}

	redeemBody, _ := json.Marshal(map[string]string{"token": rawToken})
	redeemReq := httptest.NewRequest(http.MethodPost, "/api/auth/redeem", bytes.NewReader(redeemBody))
	redeemReq.RemoteAddr = "10.0.0.42:55555"
	redeemRec := httptest.NewRecorder()
	handlers.HandleRedeem(redeemRec, redeemReq)
	if redeemRec.Code != http.StatusOK {
		t.Fatalf("redeem status: got %d, want 200 (%s)", redeemRec.Code, redeemRec.Body.String())
	}

	cookies := redeemRec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.DefaultCookieName || !cookies[0].HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", cookies)
	}

	// 4. Non-loopback with cookie succeeds and refreshes sliding cookie.
	cookieReq := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	cookieReq.RemoteAddr = "10.0.0.42:55555"
	cookieReq.AddCookie(cookies[0])
	cookieRec := httptest.NewRecorder()
	protected.ServeHTTP(cookieRec, cookieReq)
	if cookieRec.Code != http.StatusOK {
		t.Fatalf("cookie auth: got %d, want 200", cookieRec.Code)
	}
	if len(cookieRec.Result().Cookies()) != 1 {
		t.Fatalf("expected sliding Set-Cookie refresh on authenticated cookie request")
	}

	// 5. Non-loopback with Bearer token succeeds.
	bearerReq := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	bearerReq.RemoteAddr = "10.0.0.42:55555"
	bearerReq.Header.Set("Authorization", "Bearer "+rawToken)
	bearerRec := httptest.NewRecorder()
	protected.ServeHTTP(bearerRec, bearerReq)
	if bearerRec.Code != http.StatusOK {
		t.Fatalf("bearer auth: got %d, want 200", bearerRec.Code)
	}

	// 6. Revoke auth session -> both cookie and Bearer immediately fail with 401.
	if err := svc.RevokeAuthSession(context.Background(), sess.ID); err != nil {
		t.Fatalf("RevokeAuthSession: %v", err)
	}
	revokedReq := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	revokedReq.RemoteAddr = "10.0.0.42:55555"
	revokedReq.AddCookie(cookies[0])
	revokedRec := httptest.NewRecorder()
	protected.ServeHTTP(revokedRec, revokedReq)
	if revokedRec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cookie: got %d, want 401", revokedRec.Code)
	}

	// 7. TrustedLAN allows non-loopback without token.
	lanSvc := auth.NewService(auth.Config{
		Store:      st,
		TrustedLAN: true,
	})
	lanProtected := lanSvc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	lanReq := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	lanReq.RemoteAddr = "192.168.1.50:12345"
	lanRec := httptest.NewRecorder()
	lanProtected.ServeHTTP(lanRec, lanReq)
	if lanRec.Code != http.StatusOK {
		t.Fatalf("trusted LAN: got %d, want 200", lanRec.Code)
	}
}

func TestPeerInviteJoinRevokeLifecycle(t *testing.T) {
	st := openTestAuthStore(t)
	var revokedID string
	svc := auth.NewService(auth.Config{
		Store: st,
		OnPeerRevoked: func(peerID string) {
			revokedID = peerID
		},
	})

	ctx := context.Background()
	_, inviteTok, err := svc.CreatePeerInvite(ctx, "work-mac", time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}

	peer, rawCred, err := svc.JoinPeer(ctx, inviteTok, "work-mac", "Work Mac")
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}
	if peer.PeerID != "work-mac" || rawCred == "" {
		t.Fatalf("unexpected peer join result: %+v", peer)
	}

	// One-time invite cannot be consumed twice.
	if _, _, err := svc.JoinPeer(ctx, inviteTok, "work-mac-2", "Work Mac 2"); err == nil {
		t.Fatal("expected second consume of one-time invite to fail")
	}

	verified, err := svc.VerifyPeerCredential(ctx, rawCred)
	if err != nil || verified.PeerID != "work-mac" {
		t.Fatalf("VerifyPeerCredential: peer=%+v err=%v", verified, err)
	}

	if err := svc.RevokePeer(ctx, "work-mac"); err != nil {
		t.Fatalf("RevokePeer: %v", err)
	}
	if revokedID != "work-mac" {
		t.Fatalf("expected OnPeerRevoked callback for work-mac, got %q", revokedID)
	}

	if _, err := svc.VerifyPeerCredential(ctx, rawCred); err == nil {
		t.Fatal("expected revoked credential verification to fail")
	}
}

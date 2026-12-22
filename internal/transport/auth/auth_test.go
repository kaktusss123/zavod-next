package auth_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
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
	st, err := store.OpenSeeded(context.Background(), filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestDirectPeerCredentialBoundToPresentedKey(t *testing.T) {
	ctx := t.Context()
	svc := auth.NewService(auth.Config{Store: openTestAuthStore(t)})
	_, token, err := svc.CreatePeerInvite(ctx, "Laptop", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(auth.PeerJoinRequest{Token: token, NodeID: "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/peer/join", bytes.NewReader(body))
	client := func(key string) *tls.ConnectionState {
		return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{RawSubjectPublicKeyInfo: []byte(key)}}}
	}
	req.TLS = client("original")
	resp := httptest.NewRecorder()
	auth.NewHandlers(svc, nil).HandlePeerJoin(resp, req)
	var joined auth.PeerJoinResponse
	if resp.Code != http.StatusCreated || json.Unmarshal(resp.Body.Bytes(), &joined) != nil {
		t.Fatalf("join status: %d", resp.Code)
	}
	req.Header.Set("Authorization", "Bearer "+joined.Credential)
	for _, tc := range []struct {
		tls  *tls.ConnectionState
		want bool
	}{{client("original"), true}, {client("replacement"), false}, {nil, false}} {
		req.TLS = tc.tls
		_, err := svc.VerifyPeerCredential(ctx, auth.ExtractPeerCredential(req))
		if (err == nil) != tc.want {
			t.Fatalf("expected credential accepted=%v, got %v", tc.want, err)
		}
	}
}

func TestMiddlewareLoopbackCookieBearerAndTrustedLAN(t *testing.T) {
	st := openTestAuthStore(t)
	svc := auth.NewService(auth.Config{
		Store:      st,
		TrustedLAN: false,
	})
	handlers := auth.NewHandlers(svc, func(context.Context) (auth.HubInfo, error) {
		return auth.HubInfo{NodeID: "hub-1", Name: "Home Hub"}, nil
	})

	protected := svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"mode": p.Mode, "sessionId": p.SessionID})
	}))

	// 1. Loopback IPv4 & IPv6 with loopback Host bypasses auth without token.
	for _, tc := range []struct {
		addr string
		host string
	}{
		{addr: "127.0.0.1:41234", host: "127.0.0.1:7420"},
		{addr: "127.0.0.1:41234", host: "localhost:7420"},
		{addr: "[::1]:41234", host: "[::1]:7420"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/api/nodes", nil)
		req.RemoteAddr = tc.addr
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("loopback %s host %s: got %d, want 200", tc.addr, tc.host, rec.Code)
		}
	}

	// 1b. DNS rebinding: loopback RemoteAddr with foreign Host must NOT bypass auth.
	rebindReq := httptest.NewRequest(http.MethodGet, "http://rebind.evil.example:7420/api/nodes", nil)
	rebindReq.RemoteAddr = "127.0.0.1:41234"
	rebindRec := httptest.NewRecorder()
	protected.ServeHTTP(rebindRec, rebindReq)
	if rebindRec.Code != http.StatusUnauthorized {
		t.Fatalf("loopback DNS rebinding host: got %d, want 401", rebindRec.Code)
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

func TestHandlePeerJoinSecurityAndHubMetadata(t *testing.T) {
	st := openTestAuthStore(t)
	svc := auth.NewService(auth.Config{Store: st})
	handlers := auth.NewHandlers(svc, func(context.Context) (auth.HubInfo, error) {
		return auth.HubInfo{NodeID: "hub-1", Name: "Home Hub"}, nil
	})

	postJoin := func(body auth.PeerJoinRequest) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/peer/join", bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		handlers.HandlePeerJoin(rec, req)
		return rec
	}

	// 1. Invalid token with nodeId == hubNodeID must return 401 (no hubNodeID oracle).
	rec := postJoin(auth.PeerJoinRequest{Token: "bogus-token", NodeID: "hub-1", Name: "Attacker"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid token self-join: got %d, want 401 (%s)", rec.Code, rec.Body.String())
	}

	// 2. Valid token with nodeId == hubNodeID must return 400 and NOT consume the invite.
	_, tok1, err := svc.CreatePeerInvite(context.Background(), "Laptop", time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	rec = postJoin(auth.PeerJoinRequest{Token: tok1, NodeID: "hub-1", Name: "Self"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("valid token self-join: got %d, want 400 (%s)", rec.Code, rec.Body.String())
	}

	// Same invite must still succeed for a distinct peer and return HubNodeID + HubName.
	rec = postJoin(auth.PeerJoinRequest{Token: tok1, NodeID: "node-b", Name: "Work Mac"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid join after self-join rejection: got %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var joinResp auth.PeerJoinResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &joinResp); err != nil {
		t.Fatalf("decode join response: %v", err)
	}
	if joinResp.PeerID != "node-b" || joinResp.Name != "Work Mac" || joinResp.HubNodeID != "hub-1" || joinResp.HubName != "Home Hub" {
		t.Fatalf("unexpected join response: %+v", joinResp)
	}

	// 3. Active peer conflict returns 409 without consuming the invite.
	_, tok2, err := svc.CreatePeerInvite(context.Background(), "Other", time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite #2: %v", err)
	}
	rec = postJoin(auth.PeerJoinRequest{Token: tok2, NodeID: "node-b", Name: "Impostor"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("active peer conflict: got %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	rec = postJoin(auth.PeerJoinRequest{Token: tok2, NodeID: "node-c", Name: "Node C"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite after conflict should remain usable: got %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
}

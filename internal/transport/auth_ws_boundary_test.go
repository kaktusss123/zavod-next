package transport_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

func TestAuthLinkHTTPAndWSRevocationBoundary(t *testing.T) {
	node := newTestNode(t, "hub-auth", "Hub Auth", domain.NodeRoleHub)
	srv, err := transport.NewServer(transport.Config{
		Engine:     node.engine,
		AuthStore:  node.store,
		TrustedLAN: false,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	// Wrap Server.Router so requests appear non-loopback (enforcing cookie/Bearer auth).
	nonLoopback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.RemoteAddr = "10.0.0.42:55555"
		srv.Router.ServeHTTP(w, r2)
	})
	ts := httptest.NewServer(nonLoopback)
	defer ts.Close()

	ctx := context.Background()
	link, rawCode, err := srv.Auth.CreateAuthLink(ctx, "phone", auth.DefaultAuthLinkTTL)
	if err != nil {
		t.Fatalf("CreateAuthLink: %v", err)
	}

	// 1. Pending exchange code is rejected on HTTP (/api/health) and WS (/api/ws).
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/health", nil)
	req.Header.Set("Authorization", "Bearer "+rawCode)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("GET /api/health with pending code: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/health with pending code = %d, want 401", resp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/ws"
	if conn, wsResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + rawCode}},
	}); err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("expected /api/ws with pending code to fail")
	} else if wsResp == nil || wsResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("WS dial with pending code: resp=%v err=%v", wsResp, err)
	}

	// 2. Exchange link via POST /api/auth/exchange -> Cache-Control: no-store + HttpOnly cookie.
	exchBody, _ := json.Marshal(map[string]string{"id": link.ID, "code": rawCode})
	exchResp, err := ts.Client().Post(ts.URL+"/api/auth/exchange", "application/json", bytes.NewReader(exchBody))
	if err != nil {
		t.Fatalf("POST /api/auth/exchange: %v", err)
	}
	_ = exchResp.Body.Close()
	if exchResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/auth/exchange = %d, want 200", exchResp.StatusCode)
	}
	if got := exchResp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	cookies := exchResp.Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.DefaultCookieName || !cookies[0].HttpOnly {
		t.Fatalf("unexpected cookies: %+v", cookies)
	}
	cookieHeader := cookies[0].Name + "=" + cookies[0].Value

	// 3. Open operator /api/ws with redeemed cookie.
	wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {cookieHeader}},
	})
	if err != nil {
		t.Fatalf("WS dial with redeemed cookie: %v", err)
	}
	defer func() { _ = wsConn.Close(websocket.StatusNormalClosure, "") }()

	// 4. Revoke session by the same issued ID.
	if err := srv.Auth.RevokeAuthSession(ctx, link.ID); err != nil {
		t.Fatalf("RevokeAuthSession: %v", err)
	}

	// 5. After revoke: mutating HTTP command (POST /api/peer/invites) and new /api/ws fail with 401.
	mutReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/api/peer/invites", strings.NewReader(`{"name":"node-1"}`))
	mutReq.Header.Set("Content-Type", "application/json")
	mutReq.Header.Set("Cookie", cookieHeader)
	mutResp, err := ts.Client().Do(mutReq)
	if err != nil {
		t.Fatalf("mutating HTTP after revoke: %v", err)
	}
	_ = mutResp.Body.Close()
	if mutResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("mutating HTTP after revoke = %d, want 401", mutResp.StatusCode)
	}

	if conn2, wsResp2, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {cookieHeader}},
	}); err == nil {
		_ = conn2.Close(websocket.StatusNormalClosure, "")
		t.Fatal("expected new /api/ws after revoke to fail")
	} else if wsResp2 == nil || wsResp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("new WS dial after revoke: resp=%v err=%v", wsResp2, err)
	}

	// 6. Documented boundary: already-open /api/ws stays open and accepts read-only subscribe.shell.
	// node.status may arrive before shell.snapshot, so read until shell.snapshot under a bounded context.
	subCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := wsConn.Write(subCtx, websocket.MessageText, []byte(`{"type":"subscribe.shell","cursors":{}}`)); err != nil {
		t.Fatalf("write subscribe.shell on already-open WS: %v", err)
	}
	for {
		_, frame, err := wsConn.Read(subCtx)
		if err != nil {
			t.Fatalf("read shell.snapshot on already-open WS: %v", err)
		}
		if strings.Contains(string(frame), `"shell.snapshot"`) {
			break
		}
	}
}

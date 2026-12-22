package transport_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport"
)

func TestLoopbackCSRFAndDNSRebindingBlocked(t *testing.T) {
	node := newTestNode(t, "local-sec", "Local Sec", domain.NodeRoleLocal)
	srv, err := transport.NewServer(transport.Config{
		Engine:    node.engine,
		AuthStore: node.store,
		StaticFS: fstest.MapFS{
			"index.html": &fstest.MapFile{Data: []byte("<!doctype html><html></html>")},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	sendLoopback := func(method, host, path string, headers map[string]string, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:42424"
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. DNS rebinding: loopback client with foreign Host is rejected on API, devices, WS, and SPA.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/nodes", ""},
		{http.MethodPost, "/api/peers/connect", `{"hubUrl":"https://evil.example","token":"tok"}`},
		{http.MethodGet, "/api/auth/devices/local-sec", ""},
		{http.MethodGet, "/", ""},
	} {
		rec := sendLoopback(tc.method, "rebind.attacker.example:7420", tc.path, map[string]string{
			"Origin":          "http://rebind.attacker.example:7420",
			"X-Zavod-Devices": "1",
		}, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("DNS rebinding %s %s: status = %d, want 403 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 1b. DNS rebinding over real TCP WebSocket upgrade (/api/ws) is also rejected.
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/ws"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if conn, resp, dialErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Host:       "rebind.attacker.example:7420",
		HTTPHeader: http.Header{"Origin": {"http://rebind.attacker.example:7420"}},
	}); dialErr == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("expected DNS-rebound /api/ws upgrade to fail")
	} else if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("DNS-rebound /api/ws: resp=%v err=%v, want 403", resp, dialErr)
	}

	// 2. Simple-POST CSRF attacks against loopback mutating routes are rejected.
	csrfCases := []struct {
		name    string
		path    string
		headers map[string]string
		body    string
	}{
		{
			name:    "text/plain simple POST to /api/peers/connect",
			path:    "/api/peers/connect",
			headers: map[string]string{"Content-Type": "text/plain; charset=utf-8"},
			body:    `{"hubUrl":"https://attacker.example","token":"tok"}`,
		},
		{
			name:    "form-urlencoded POST to /api/peer/invites",
			path:    "/api/peer/invites",
			headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
			body:    `{"name":"evil"}`,
		},
		{
			name: "cross-site Sec-Fetch-Site to /api/peers/connect",
			path: "/api/peers/connect",
			headers: map[string]string{
				"Content-Type":   "application/json",
				"Sec-Fetch-Site": "cross-site",
			},
			body: `{"hubUrl":"https://attacker.example","token":"tok"}`,
		},
		{
			name: "same-site sibling subdomain Sec-Fetch-Site",
			path: "/api/peer/invites",
			headers: map[string]string{
				"Content-Type":   "application/json",
				"Sec-Fetch-Site": "same-site",
			},
			body: `{"name":"sub"}`,
		},
		{
			name: "foreign Origin header",
			path: "/api/peer/invites",
			headers: map[string]string{
				"Content-Type": "application/json",
				"Origin":       "https://attacker.example",
			},
			body: `{"name":"evil"}`,
		},
		{
			name: "null Origin from sandboxed iframe",
			path: "/api/peer/invites",
			headers: map[string]string{
				"Content-Type": "application/json",
				"Origin":       "null",
			},
			body: `{"name":"evil"}`,
		},
		{
			name: "foreign Referer when Origin and Sec-Fetch-Site omitted",
			path: "/api/peer/invites",
			headers: map[string]string{
				"Content-Type": "application/json",
				"Referer":      "https://attacker.example/csrf.html",
			},
			body: `{"name":"evil"}`,
		},
		{
			name: "malformed Content-Type rejected fail-closed",
			path: "/api/peer/invites",
			headers: map[string]string{
				"Content-Type": "text/plain; broken=",
			},
			body: `{"name":"evil"}`,
		},
		{
			name: "cross-site logout CSRF",
			path: "/api/auth/logout",
			headers: map[string]string{
				"Origin":         "https://attacker.example",
				"Sec-Fetch-Site": "cross-site",
			},
		},
	}
	for _, tc := range csrfCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := sendLoopback(http.MethodPost, "127.0.0.1:7420", tc.path, tc.headers, tc.body)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
			}
			if tc.path == "/api/auth/logout" && len(rec.Result().Cookies()) != 0 {
				t.Fatalf("rejected logout must not emit Set-Cookie: %+v", rec.Result().Cookies())
			}
		})
	}

	// 3. Legitimate same-origin browser request and CLI request succeed, and API carries hardening headers.
	sameOrigin := sendLoopback(http.MethodPost, "127.0.0.1:7420", "/api/peer/invites", map[string]string{
		"Content-Type":   "application/json",
		"Origin":         "http://127.0.0.1:7420",
		"Sec-Fetch-Site": "same-origin",
	}, `{"name":"laptop"}`)
	if sameOrigin.Code != http.StatusCreated {
		t.Fatalf("same-origin invite: status = %d, want 201 (body=%s)", sameOrigin.Code, sameOrigin.Body.String())
	}
	if got := sameOrigin.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := sameOrigin.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}

	cliLogout := sendLoopback(http.MethodPost, "localhost:7420", "/api/auth/logout", nil, "")
	if cliLogout.Code != http.StatusOK {
		t.Fatalf("loopback localhost logout: status = %d, want 200", cliLogout.Code)
	}

	// Default port in Host (:80 for HTTP) matches browser Origin without default port.
	defaultPortInvite := sendLoopback(http.MethodPost, "127.0.0.1:80", "/api/peer/invites", map[string]string{
		"Content-Type":   "application/json",
		"Origin":         "http://127.0.0.1",
		"Sec-Fetch-Site": "same-origin",
	}, `{"name":"default-port"}`)
	if defaultPortInvite.Code != http.StatusCreated {
		t.Fatalf("default-port same-origin invite: status = %d, want 201 (body=%s)", defaultPortInvite.Code, defaultPortInvite.Body.String())
	}

	// 4. Oversized unauthenticated POST /api/peer/join body is bounded to 4 KiB.
	hugeBody, _ := json.Marshal(map[string]string{"token": strings.Repeat("A", 8<<10)})
	joinReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7420/api/peer/join", bytes.NewReader(hugeBody))
	joinReq.RemoteAddr = "127.0.0.1:42424"
	joinReq.Header.Set("Content-Type", "application/json")
	joinRec := httptest.NewRecorder()
	srv.ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized /api/peer/join: status = %d, want 413 (body=%s)", joinRec.Code, joinRec.Body.String())
	}
}

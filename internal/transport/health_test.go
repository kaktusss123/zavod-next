package transport_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/buildinfo"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport"
)

func TestHealthReportsLocalActivity(t *testing.T) {
	node := newTestNode(t, "health-node", "Health test", domain.NodeRoleLocal)
	server, err := transport.NewServer(transport.Config{Engine: node.engine, AuthStore: node.store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	resp := httptest.NewRecorder()
	server.ServeHTTP(resp, req)
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("health from non-loopback: status %d, want 401", resp.Code)
	}

	session, err := node.store.CreateSession(t.Context(), domain.CreateSessionCmd{
		CommandID: "health-create", BodyHash: "health-create", SessionID: "health-session", Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status domain.SessionStatus
		active int
	}{
		{domain.SessionStatusIdle, 0},
		{domain.SessionStatusInterrupted, 0},
		{domain.SessionStatusError, 0},
		{domain.SessionStatusRunning, 1},
		{domain.SessionStatusStopping, 1},
		{domain.SessionStatusWaitingInput, 1},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			if _, _, err := node.store.UpdateSessionRuntime(t.Context(), session.Session.ID, tc.status, nil); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7420/api/health", nil)
			req.RemoteAddr = "127.0.0.1:46251"
			resp := httptest.NewRecorder()
			server.ServeHTTP(resp, req)
			if resp.Code != http.StatusOK || resp.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("health from loopback: status %d, headers %v, body %s", resp.Code, resp.Header(), resp.Body)
			}
			var health struct {
				buildinfo.Info
				OK             bool   `json:"ok"`
				NodeID         string `json:"nodeId"`
				Name           string `json:"name"`
				ActiveSessions int    `json:"activeSessions"`
			}
			decoder := json.NewDecoder(resp.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&health); err != nil {
				t.Fatal(err)
			}
			if !health.OK || health.Info != buildinfo.Current() || health.NodeID != node.nodeID ||
				health.Name != "Health test" || health.ActiveSessions != tc.active {
				t.Fatalf("health = %+v, want %d active sessions for %s", health, tc.active, tc.status)
			}
		})
	}
}

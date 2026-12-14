package peer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	httpapi "github.com/kaktusss123/zavod-next/internal/transport/http"
)

const linkTestURL = "https://forge.example.org/team/repo/pull/17"

type linkTestEngine struct {
	domain.EngineService
	sessionID string
	calls     atomic.Int32
}

func (e *linkTestEngine) SetSessionChangeRequestLink(_ context.Context, sessionID, url string, linked bool) ([]domain.ChangeRequest, error) {
	e.calls.Add(1)
	if sessionID != e.sessionID || url != linkTestURL {
		return nil, domain.ErrNotFound
	}
	if !linked {
		return nil, nil
	}
	return []domain.ChangeRequest{
		{URL: url, Source: "manual"},
		{Source: "action"},
		{Source: "message"},
	}, nil
}

func TestSessionChangeRequestLinkHTTPAndPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	a := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
	b := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode)
	local := &linkTestEngine{EngineService: a.engine, sessionID: "session-a"}
	remote := &linkTestEngine{EngineService: b.engine, sessionID: "session-b"}
	_, token, err := a.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := a.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(ClientConfig{HubURL: a.server.URL, Credential: cred, Engine: remote})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	waitForPeerState(t, a.hub, "node-b", true)

	server, err := httpapi.NewServer(httpapi.ServerConfig{Engine: local, Peers: a.hub})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	httpapi.MountOpenAPI(router, server)
	put := func(node, session, body string, status int) []api.ChangeRequest {
		t.Helper()
		path := "/api/nodes/" + node + "/sessions/" + session + "/crqs/link"
		req := httptest.NewRequestWithContext(ctx, http.MethodPut, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("PUT %s %.200s = %d, want %d: %s", path, body, rec.Code, status, rec.Body.String())
		}
		if status != http.StatusOK {
			return nil
		}
		var resp api.RefreshSessionChangeRequestsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ChangeRequests == nil {
			t.Fatalf("invalid response: %s (%v)", rec.Body.String(), err)
		}
		return resp.ChangeRequests
	}

	const link = `{"url":"` + linkTestURL + `","linked":true}`
	const unlink = `{"url":"` + linkTestURL + `","linked":false}`
	for node, eng := range map[string]*linkTestEngine{"node-a": local, "node-b": remote} {
		got := put(node, eng.sessionID, link, http.StatusOK)
		if len(got) != 3 || got[0].Url != linkTestURL || got[0].Source != api.ChangeRequestSourceManual ||
			got[1].Source != api.ChangeRequestSourceAction || got[2].Source != api.ChangeRequestSourceMessage {
			t.Fatalf("link on %s: %+v", node, got)
		}
		if got := put(node, eng.sessionID, unlink, http.StatusOK); len(got) != 0 {
			t.Fatalf("unlink on %s: %+v", node, got)
		}
		put(node, "missing", link, http.StatusNotFound)
	}
	local.calls.Store(0)
	remote.calls.Store(0)
	put("offline", "session-b", unlink, http.StatusServiceUnavailable)
	put("node-b", remote.sessionID, strings.Repeat("x", 256*1024+1), http.StatusRequestEntityTooLarge)

	for _, body := range []string{
		`{"linked":false}`,
		`{"url":"  ","linked":false}`,
		`{"url":"` + linkTestURL + `"}`,
		`{"url":"` + linkTestURL + `","linked":null}`,
		`{"url":"` + linkTestURL + `","linked":"false"}`,
		`{"url":"` + linkTestURL + `","linked":0}`,
		`{"url":"` + linkTestURL + `","linked":true,"Linked":false}`,
		`{"url":"` + linkTestURL + `","linked":true,"linked":false}`,
		unlink + "{}",
	} {
		put("local", local.sessionID, body, http.StatusBadRequest)
		put("node-b", remote.sessionID, body, http.StatusBadRequest)
	}
	if local.calls.Load() != 0 || remote.calls.Load() != 0 {
		t.Fatalf("invalid input reached engine: local=%d remote=%d", local.calls.Load(), remote.calls.Load())
	}
}

func TestSetSessionCRQLinkRejectsInvalidRPC(t *testing.T) {
	eng := &linkTestEngine{sessionID: "session"}
	responder := &localResponder{engine: eng}
	for _, raw := range []string{
		`{"sessionId":"session","url":"link"}`,
		`{"sessionId":"session","url":"link","linked":null}`,
		`{"sessionId":"session","url":"link","linked":"false"}`,
		`{"sessionId":"session","url":"link","linked":true,"Linked":false}`,
		`{"sessionId":"session","url":"link","linked":true,"linked":false}`,
		`{"sessionId":"session","linked":false}`,
		`{"url":"link","linked":false}`,
	} {
		if _, err := responder.dispatchRPC(t.Context(), MethodSetSessionCRQLink, []byte(raw), nil); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("RPC %s: got %v, want bad request", raw, err)
		}
	}
	if eng.calls.Load() != 0 {
		t.Fatal("invalid RPC reached engine")
	}
}

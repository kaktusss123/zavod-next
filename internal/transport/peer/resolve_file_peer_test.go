package peer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	httpapi "github.com/kaktusss123/zavod-next/internal/transport/http"
)

func TestResolveSessionFilePeerCompatibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub, conn := dialRawTestPeer(t, ctx, "peer-resolve-compat")

	// 1. Older peer without MethodResolveSessionFile replies with unknown peer method -> ErrUnsupportedCapability.
	errCh := make(chan error, 1)
	go func() {
		_, err := hub.ResolveSessionFile(ctx, "peer-resolve-compat", "s-1", "tfvalidator-531.md")
		errCh <- err
	}()
	req := readTextEnvelope(t, ctx, conn)
	if req.Type != FrameRPCRequest || req.Method != MethodResolveSessionFile {
		t.Fatalf("expected MethodResolveSessionFile request, got %+v", req)
	}
	var payload resolveSessionFileReq
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		t.Fatalf("unmarshal resolveSessionFileReq: %v", err)
	}
	if payload.SessionID != "s-1" || payload.ReqPath != "tfvalidator-531.md" {
		t.Fatalf("unexpected resolveSessionFileReq: %+v", payload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{
		Type:  FrameRPCResponse,
		ID:    req.ID,
		Error: encodeRPCError(fmt.Errorf("%w: unknown peer method %q", domain.ErrBadRequest, req.Method)),
	}, nil)
	if err := <-errCh; !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("legacy ResolveSessionFile err = %v, want ErrUnsupportedCapability", err)
	}

	// 2. Capable peer returning candidates succeeds.
	resCh := make(chan domain.ResolveSessionFileResult, 1)
	go func() {
		res, err := hub.ResolveSessionFile(ctx, "peer-resolve-compat", "s-1", "tfvalidator-531.md")
		errCh <- err
		resCh <- res
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.ResolveSessionFileResult{
		Path: "tfvalidator-531.md",
		Candidates: []domain.ResolvedFileCandidate{
			{
				RootKind:      domain.ResolvedFileRootSession,
				CanonicalPath: "/tmp/session",
				FullPath:      "/tmp/session/tfvalidator-531.md",
				RelativePath:  "tfvalidator-531.md",
			},
		},
	})
	if err := <-errCh; err != nil {
		t.Fatalf("capable ResolveSessionFile err = %v, want nil", err)
	}
	got := <-resCh
	if len(got.Candidates) != 1 || got.Candidates[0].FullPath != "/tmp/session/tfvalidator-531.md" {
		t.Fatalf("unexpected resolved result: %+v", got)
	}

	// 3. Capable peer returning nil/empty candidates normalizes to non-nil empty slice.
	go func() {
		res, err := hub.ResolveSessionFile(ctx, "peer-resolve-compat", "s-1", "missing.md")
		errCh <- err
		resCh <- res
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.ResolveSessionFileResult{
		Path: "missing.md",
	})
	if err := <-errCh; err != nil {
		t.Fatalf("empty ResolveSessionFile err = %v, want nil", err)
	}
	gotEmpty := <-resCh
	if gotEmpty.Candidates == nil || len(gotEmpty.Candidates) != 0 {
		t.Fatalf("expected non-nil empty candidates, got %#v", gotEmpty.Candidates)
	}
}

func TestResolveSessionFileEndToEndOverPeerHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	hubNode := newBidirTestNode(t, "resolve-hub", "Resolve Hub", domain.NodeRoleHub)
	peerNode := newBidirTestNode(t, "resolve-peer", "Resolve Peer", domain.NodeRoleNode)

	_, token, err := hubNode.authSvc.CreatePeerInvite(ctx, "Resolve Peer", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	_, cred, err := hubNode.authSvc.JoinPeer(ctx, token, "resolve-peer", "Resolve Peer")
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}

	client, err := NewClient(ClientConfig{
		HubURL:     hubNode.server.URL,
		Credential: cred,
		Engine:     peerNode.engine,
		Hub:        peerNode.hub,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	clientCtx, stopClient := context.WithCancel(ctx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- client.Run(clientCtx)
	}()
	t.Cleanup(func() {
		stopClient()
		if err := <-doneCh; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("client.Run exited with unexpected error: %v", err)
		}
	})
	if err := client.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}

	projRoot := t.TempDir()
	projADir := filepath.Join(projRoot, "trino-instance")
	projBDir := filepath.Join(projRoot, "trino-lib")
	if err := os.MkdirAll(projADir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projBDir, 0o755); err != nil {
		t.Fatal(err)
	}

	created, err := peerNode.engine.CreateSession(ctx, domain.CreateSessionCmd{
		Title:        "Remote resolve",
		Harness:      "codex",
		ProjectPaths: []string{projADir, projBDir},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess := created.Session
	if err := os.WriteFile(filepath.Join(sess.WorkspaceDir, "tfvalidator-531.md"), []byte("remote report"), 0o600); err != nil {
		t.Fatal(err)
	}

	apiSrv, err := httpapi.NewServer(httpapi.ServerConfig{
		Engine: hubNode.engine,
		Peers:  hubNode.hub,
	})
	if err != nil {
		t.Fatalf("httpapi.NewServer: %v", err)
	}
	router := chi.NewRouter()
	httpapi.MountOpenAPI(router, apiSrv)

	q := url.Values{}
	q.Set("path", "tfvalidator-531.md")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(
		http.MethodGet,
		"/api/nodes/resolve-peer/sessions/"+sess.ID+"/file/resolve?"+q.Encode(),
		nil,
	))
	if rec.Code != http.StatusOK {
		t.Fatalf("remote resolve status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var body api.ResolveSessionFileResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode remote resolve response: %v", err)
	}
	if len(body.Candidates) != 1 || body.Candidates[0].RootKind != api.ResolvedFileRootKindSession {
		t.Fatalf("remote resolve candidates = %+v, want 1 session candidate", body.Candidates)
	}
}

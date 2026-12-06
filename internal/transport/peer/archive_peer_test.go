package peer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

func dialRawTestPeer(t *testing.T, ctx context.Context, nodeID string) (*Hub, *websocket.Conn) {
	t.Helper()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authSvc := auth.NewService(auth.Config{Store: st})
	_, token, err := authSvc.CreatePeerInvite(ctx, nodeID, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, credential, err := authSvc.JoinPeer(ctx, token, nodeID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(HubConfig{Auth: authSvc, RPCTimeout: 2 * time.Second})
	t.Cleanup(func() { _ = hub.Close() })
	srv := httptest.NewServer(http.HandlerFunc(hub.HandlePeerConnect))
	t.Cleanup(srv.Close)

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + credential}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(defaultTunnelReadLimit)

	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameHello}, helloPayload{NodeInfo: domain.NodeInfo{NodeEpoch: "ep-1"}})
	if ack := readTextEnvelope(t, ctx, conn); ack.Type != FrameHelloAck {
		t.Fatalf("expected hello.ack, got %v", ack.Type)
	}
	if start := readTextEnvelope(t, ctx, conn); start.Type != FrameSubShellStart {
		t.Fatalf("expected sub.shell.start, got %v", start.Type)
	}
	return hub, conn
}

func TestGuardedArchivePeerCompatibilityAndResponseValidation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub, conn := dialRawTestPeer(t, ctx, "old-node")

	// 1. Guarded archive uses dedicated MethodGuardedArchive without Archived in wire payload.
	// An older peer that rejects unknown methods with bad_request never silently drops the predicate.
	done := make(chan error, 1)
	go func() {
		_, err := hub.PatchSession(ctx, "old-node", domain.PatchSessionCmd{
			SessionID: "s-1",
			GuardedArchive: &domain.GuardedArchiveCmd{
				Action:           domain.GuardedArchiveActionHide,
				ExpectedRevision: 5,
				Confirm:          true,
			},
		})
		done <- err
	}()

	req := readTextEnvelope(t, ctx, conn)
	if req.Type != FrameRPCRequest || req.Method != MethodGuardedArchive {
		t.Fatalf("expected RPC %q, got type=%v method=%q", MethodGuardedArchive, req.Type, req.Method)
	}
	var rawObj map[string]any
	if err := json.Unmarshal(req.Payload, &rawObj); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if _, hasArchived := rawObj["Archived"]; hasArchived {
		t.Fatalf("guarded archive wire payload must not contain Archived: %s", req.Payload)
	}
	if _, hasArchivedLower := rawObj["archived"]; hasArchivedLower {
		t.Fatalf("guarded archive wire payload must not contain archived: %s", req.Payload)
	}

	writeTextEnvelope(t, ctx, conn, Envelope{
		Type:  FrameRPCResponse,
		ID:    req.ID,
		Error: encodeRPCError(errors.Join(domain.ErrBadRequest, errors.New("unknown peer method"))),
	}, nil)
	if err := <-done; !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("old peer guarded archive err = %v, want ErrBadRequest", err)
	}

	// 2. Hub rejects a malformed/non-confirming peer response (missing ArchiveRevision or wrong ArchivedAt).
	done = make(chan error, 1)
	go func() {
		_, err := hub.PatchSession(ctx, "old-node", domain.PatchSessionCmd{
			SessionID: "s-1",
			GuardedArchive: &domain.GuardedArchiveCmd{
				Action:           domain.GuardedArchiveActionHide,
				ExpectedRevision: 5,
			},
		})
		done <- err
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.Session{
		ID: "s-1", Title: "No Revision", Status: domain.SessionStatusIdle,
	})
	if err := <-done; !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unconfirmed peer response err = %v, want ErrConflict", err)
	}

	// 3. Legacy metadata/archived patch still uses MethodPatchSession for backward compatibility.
	title := "Legacy Rename"
	archived := true
	done = make(chan error, 1)
	go func() {
		sess, err := hub.PatchSession(ctx, "old-node", domain.PatchSessionCmd{
			SessionID: "s-1",
			Title:     &title,
			Archived:  &archived,
		})
		if err == nil && sess.Title != title {
			err = errors.New("unexpected title")
		}
		done <- err
	}()
	req = readTextEnvelope(t, ctx, conn)
	if req.Method != MethodPatchSession {
		t.Fatalf("legacy patch method = %q, want %q", req.Method, MethodPatchSession)
	}
	now := time.Now().UTC()
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.Session{
		ID: "s-1", Title: title, ArchivedAt: &now,
	})
	if err := <-done; err != nil {
		t.Fatalf("legacy patch over peer: %v", err)
	}

	// 4. Dropped tunnel after forwarding guarded archive returns ErrPeerUncertain (502).
	done = make(chan error, 1)
	go func() {
		_, err := hub.PatchSession(ctx, "old-node", domain.PatchSessionCmd{
			SessionID: "s-1",
			GuardedArchive: &domain.GuardedArchiveCmd{
				Action:           domain.GuardedArchiveActionHide,
				ExpectedRevision: 6,
			},
		})
		done <- err
	}()
	_ = readTextEnvelope(t, ctx, conn)
	_ = conn.CloseNow()
	if err := <-done; !errors.Is(err, domain.ErrPeerUncertain) {
		t.Fatalf("dropped tunnel guarded archive err = %v, want ErrPeerUncertain", err)
	}
}

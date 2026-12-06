package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

func dialRawRecoveryPeer(t *testing.T, ctx context.Context, nodeID string, supportsRecovery bool, maxUpload int64) (*Hub, *websocket.Conn) {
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
	_, cred, err := authSvc.JoinPeer(ctx, token, nodeID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(HubConfig{Auth: authSvc, RPCTimeout: 2 * time.Second, MaxUploadBytes: maxUpload})
	t.Cleanup(func() { _ = hub.Close() })
	srv := httptest.NewServer(http.HandlerFunc(hub.HandlePeerConnect))
	t.Cleanup(srv.Close)

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + cred}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(defaultTunnelReadLimit)

	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameHello}, helloPayload{
		NodeInfo:     domain.NodeInfo{NodeEpoch: "ep-1", SupportsFirstSendRecovery: supportsRecovery},
		BinaryFrames: true,
	})
	if ack := readTextEnvelope(t, ctx, conn); ack.Type != FrameHelloAck {
		t.Fatalf("expected hello.ack, got %v", ack.Type)
	}
	if start := readTextEnvelope(t, ctx, conn); start.Type != FrameSubShellStart {
		t.Fatalf("expected sub.shell.start, got %v", start.Type)
	}
	return hub, conn
}

func TestBidirectionalFirstSendRecoveryBothDirections(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
	if err != nil {
		t.Fatal(err)
	}

	clientCtx, cancelClient := context.WithCancel(ctx)
	client, err := NewClient(ClientConfig{
		HubURL: nodeA.server.URL, Credential: cred, Engine: nodeB.engine, Hub: nodeB.hub,
		BaseBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(clientCtx) }()
	t.Cleanup(func() { cancelClient(); <-done })

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	waitForPeerState(t, nodeA.hub, "node-b", true)
	waitForPeerState(t, nodeB.hub, "node-a", true)

	for _, dir := range []struct {
		name   string
		caller *Hub
		target string
	}{{"A->B", nodeA.hub, "node-b"}, {"B->A", nodeB.hub, "node-a"}} {
		t.Run(dir.name, func(t *testing.T) {
			peers, err := dir.caller.ListPeerNodes(ctx)
			if err != nil || len(peers) != 1 || !peers[0].SupportsFirstSendRecovery {
				t.Fatalf("ListPeerNodes = %+v (%v), want SupportsFirstSendRecovery=true", peers, err)
			}

			projDir := filepath.Join(t.TempDir(), "proj-"+dir.target)
			if err := os.MkdirAll(projDir, 0o755); err != nil {
				t.Fatal(err)
			}
			createCmdID := "create-" + uuid.NewString()
			if _, err := dir.caller.LookupCreateReceipt(ctx, dir.target, createCmdID); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("missing create receipt = %v, want ErrNotFound", err)
			}
			created, err := dir.caller.CreateSession(ctx, dir.target, domain.CreateSessionCmd{
				CommandID: createCmdID, Title: "Recovery " + dir.name, Harness: "codex", ProjectPaths: []string{projDir},
			})
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			if gotID, err := dir.caller.LookupCreateReceipt(ctx, dir.target, createCmdID); err != nil || gotID != created.Session.ID {
				t.Fatalf("LookupCreateReceipt = %q (%v), want %q", gotID, err, created.Session.ID)
			}

			known, err := dir.caller.ListProjectPaths(ctx, dir.target)
			resolvedProj, rErr := filepath.EvalSymlinks(projDir)
			if rErr != nil {
				resolvedProj = projDir
			}
			if err != nil || !slices.Contains(known, resolvedProj) {
				t.Fatalf("ListProjectPaths = %v (%v), want %q", known, err, resolvedProj)
			}

			attID := uuid.NewString()
			if _, err := dir.caller.GetUpload(ctx, dir.target, created.Session.ID, attID); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("missing upload = %v, want ErrNotFound", err)
			}
			payload := []byte("hello-\x00-peer")
			put1, err := dir.caller.PutUpload(ctx, dir.target, created.Session.ID, attID, "note.bin", "application/octet-stream", bytes.NewReader(payload))
			if err != nil || put1.ID != attID || put1.SizeBytes != int64(len(payload)) {
				t.Fatalf("PutUpload #1 = %+v (%v)", put1, err)
			}
			if put2, err := dir.caller.PutUpload(ctx, dir.target, created.Session.ID, attID, "note.bin", "application/octet-stream", bytes.NewReader(payload)); err != nil || put2.RelativePath != put1.RelativePath {
				t.Fatalf("PutUpload replay = %+v (%v)", put2, err)
			}
			if _, err := dir.caller.PutUpload(ctx, dir.target, created.Session.ID, attID, "note.bin", "application/octet-stream", strings.NewReader("diff")); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("PutUpload conflict = %v, want ErrConflict", err)
			}
			if gotAtt, err := dir.caller.GetUpload(ctx, dir.target, created.Session.ID, attID); err != nil || gotAtt.ID != attID || gotAtt.SizeBytes != int64(len(payload)) {
				t.Fatalf("GetUpload = %+v (%v)", gotAtt, err)
			}
			if emptyAtt, err := dir.caller.PutUpload(ctx, dir.target, created.Session.ID, uuid.NewString(), "empty.txt", "text/plain", bytes.NewReader(nil)); err != nil || emptyAtt.SizeBytes != 0 {
				t.Fatalf("PutUpload empty = %+v (%v)", emptyAtt, err)
			}
			if legacyAtt, err := dir.caller.SaveUpload(ctx, dir.target, created.Session.ID, "legacy.txt", "text/plain", strings.NewReader("ok")); err != nil || legacyAtt.ID == "" || legacyAtt.SizeBytes != 2 {
				t.Fatalf("SaveUpload = %+v (%v)", legacyAtt, err)
			}

			sendCmdID := "send-" + uuid.NewString()
			sendRes, err := dir.caller.SubmitInput(ctx, dir.target, domain.SubmitInputCmd{
				CommandID: sendCmdID, SessionID: created.Session.ID, Mode: domain.InputModeSend, Text: "ping",
			})
			if err != nil {
				t.Fatalf("SubmitInput(send): %v", err)
			}
			if rec, err := dir.caller.LookupInputReceipt(ctx, dir.target, created.Session.ID, sendCmdID); err != nil || rec.SessionID != created.Session.ID || rec.DeliveryAttemptID != sendRes.DeliveryAttemptID || !rec.DeliveryState.Valid() {
				t.Fatalf("LookupInputReceipt = %+v (%v)", rec, err)
			}
			queueCmdID := "queue-" + uuid.NewString()
			if _, err := dir.caller.SubmitInput(ctx, dir.target, domain.SubmitInputCmd{
				CommandID: queueCmdID, SessionID: created.Session.ID, Mode: domain.InputModeQueue, Text: "later",
			}); err != nil {
				t.Fatalf("SubmitInput(queue): %v", err)
			}
			if _, err := dir.caller.LookupInputReceipt(ctx, dir.target, created.Session.ID, queueCmdID); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("LookupInputReceipt(queue) = %v, want ErrNotFound", err)
			}
		})
	}
}

func TestFirstSendRecoveryMixedVersionsAndValidation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	t.Run("legacy peer gated locally and preserves SaveUpload wire format", func(t *testing.T) {
		hub, conn := dialRawRecoveryPeer(t, ctx, "old-peer", false, 0)
		attID := uuid.NewString()
		for _, call := range []func() error{
			func() error { _, err := hub.ListProjectPaths(ctx, "old-peer"); return err },
			func() error { _, err := hub.LookupCreateReceipt(ctx, "old-peer", "cmd-1"); return err },
			func() error { _, err := hub.LookupInputReceipt(ctx, "old-peer", "s-1", "cmd-1"); return err },
			func() error { _, err := hub.GetUpload(ctx, "old-peer", "s-1", attID); return err },
			func() error {
				_, err := hub.PutUpload(ctx, "old-peer", "s-1", attID, "a.txt", "text/plain", strings.NewReader("hi"))
				return err
			},
		} {
			if err := call(); !errors.Is(err, domain.ErrUnsupportedCapability) {
				t.Fatalf("legacy peer call = %v, want ErrUnsupportedCapability", err)
			}
		}

		done := make(chan error, 1)
		go func() {
			_, err := hub.SaveUpload(ctx, "old-peer", "s-1", "a.txt", "text/plain", strings.NewReader("legacy"))
			done <- err
		}()
		kind, raw, err := conn.Read(ctx)
		if err != nil || kind != websocket.MessageBinary {
			t.Fatalf("expected binary SaveUpload, got kind=%v err=%v", kind, err)
		}
		header, data, err := decodeBinaryFrame(raw)
		if err != nil || header.Method != MethodSaveUpload || string(data) != "legacy" || strings.Contains(string(header.Payload), "attachmentId") {
			t.Fatalf("unexpected SaveUpload frame: header=%+v payload=%s data=%q err=%v", header, header.Payload, data, err)
		}
		writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: header.ID}, domain.AttachmentRef{ID: "ok"})
		if err := <-done; err != nil {
			t.Fatalf("SaveUpload failed: %v", err)
		}
	})

	t.Run("rejects oversize, empty, unparseable, and invalid peer responses", func(t *testing.T) {
		hub, conn := dialRawRecoveryPeer(t, ctx, "bad-peer", true, 64)
		attID := uuid.NewString()
		nowJSON := time.Now().UTC().Format(time.RFC3339Nano)

		if _, err := hub.PutUpload(ctx, "bad-peer", "s-1", attID, "big.bin", "application/octet-stream", bytes.NewReader(bytes.Repeat([]byte("x"), 65))); !errors.Is(err, domain.ErrPayloadTooLarge) {
			t.Fatalf("oversize PutUpload = %v, want ErrPayloadTooLarge", err)
		}

		validGet := func(override string) json.RawMessage { return json.RawMessage(override) }
		cases := []struct {
			name    string
			call    func() error
			reply   json.RawMessage
			wantBin bool
		}{
			{"projects empty", func() error { _, err := hub.ListProjectPaths(ctx, "bad-peer"); return err }, nil, false},
			{"projects missing field", func() error { _, err := hub.ListProjectPaths(ctx, "bad-peer"); return err }, json.RawMessage(`{}`), false},
			{"create empty sessionId", func() error { _, err := hub.LookupCreateReceipt(ctx, "bad-peer", "c1"); return err }, json.RawMessage(`{"sessionId":""}`), false},
			{"input bad sessionId", func() error { _, err := hub.LookupInputReceipt(ctx, "bad-peer", "s-1", "c1"); return err }, json.RawMessage(`{"SessionID":"other","DeliveryAttemptID":"a1","DeliveryState":"delivered"}`), false},
			{"input bad state", func() error { _, err := hub.LookupInputReceipt(ctx, "bad-peer", "s-1", "c1"); return err }, json.RawMessage(`{"SessionID":"s-1","DeliveryAttemptID":"a1","DeliveryState":"bogus"}`), false},
			{"get bad path", func() error { _, err := hub.GetUpload(ctx, "bad-peer", "s-1", attID); return err }, validGet(`{"ID":"` + attID + `","Name":"a.txt","RelativePath":"uploads/../a.txt","SizeBytes":2,"CreatedAt":"` + nowJSON + `"}`), false},
			{"get zero time", func() error { _, err := hub.GetUpload(ctx, "bad-peer", "s-1", attID); return err }, validGet(`{"ID":"` + attID + `","Name":"a.txt","RelativePath":"uploads/` + attID + `-a.txt","SizeBytes":2}`), false},
			{"put size mismatch", func() error {
				_, err := hub.PutUpload(ctx, "bad-peer", "s-1", attID, "a.txt", "text/plain", strings.NewReader("hi"))
				return err
			}, validGet(`{"ID":"` + attID + `","Name":"a.txt","RelativePath":"uploads/` + attID + `-a.txt","SizeBytes":9,"CreatedAt":"` + nowJSON + `"}`), true},
			{"put unparseable json after write", func() error {
				_, err := hub.PutUpload(ctx, "bad-peer", "s-1", attID, "a.txt", "text/plain", strings.NewReader("hi"))
				return err
			}, json.RawMessage(`{"ID":123}`), true},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				errCh := make(chan error, 1)
				go func() { errCh <- tc.call() }()
				kind, raw, err := conn.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var reqID string
				if tc.wantBin {
					h, _, err := decodeBinaryFrame(raw)
					if kind != websocket.MessageBinary || err != nil || h.Method != MethodPutUpload {
						t.Fatalf("unexpected binary frame: kind=%v h=%+v err=%v", kind, h, err)
					}
					reqID = h.ID
				} else {
					var env Envelope
					if err := json.Unmarshal(raw, &env); err != nil {
						t.Fatal(err)
					}
					reqID = env.ID
				}
				respRaw, _ := json.Marshal(Envelope{Type: FrameRPCResponse, ID: reqID, Payload: tc.reply})
				if err := conn.Write(ctx, websocket.MessageText, respRaw); err != nil {
					t.Fatal(err)
				}
				if err := <-errCh; !errors.Is(err, domain.ErrPeerUncertain) {
					t.Fatalf("err = %v, want ErrPeerUncertain", err)
				}
			})
		}

		errCh := make(chan error, 1)
		go func() {
			_, err := hub.PutUpload(ctx, "bad-peer", "s-1", attID, "drop.txt", "text/plain", strings.NewReader("hi"))
			errCh <- err
		}()
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
		_ = conn.CloseNow()
		if err := <-errCh; !errors.Is(err, domain.ErrPeerUncertain) {
			t.Fatalf("dropped PutUpload = %v, want ErrPeerUncertain", err)
		}
	})

	t.Run("dispatchRPC enforces upload method key rules", func(t *testing.T) {
		r := &localResponder{}
		if _, err := r.dispatchRPC(ctx, MethodPutUpload, json.RawMessage(`{"sessionId":"s1","filename":"a.txt"}`), nil); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("put_upload without attachmentId = %v, want ErrBadRequest", err)
		}
		if _, err := r.dispatchRPC(ctx, MethodSaveUpload, json.RawMessage(`{"sessionId":"s1","attachmentId":"id-1","filename":"a.txt"}`), nil); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("save_upload with attachmentId = %v, want ErrBadRequest", err)
		}
	})
}

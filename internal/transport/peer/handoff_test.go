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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	httpapi "github.com/kaktusss123/zavod-next/internal/transport/http"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type handoffTestDriver struct {
	name      string
	modelID   string
	mu        sync.Mutex
	inputs    []string
	nextSeqID atomic.Int32
}

func (d *handoffTestDriver) Name() string { return d.name }

func (d *handoffTestDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{
		Harness:               d.name,
		SupportsSteer:         true,
		SupportsThinking:      true,
		SupportsNativeResume:  true,
		DialogAnswerMode:      domain.DialogAckModeWrittenToStdin,
		Models:                []domain.ModelInfo{{ID: d.modelID, DisplayName: d.modelID, ThinkingLevels: []string{"medium", "high"}}},
		DefaultModelID:        d.modelID,
		PermissionModes:       []string{"default"},
		DefaultPermissionMode: "default",
	}, nil
}

func (d *handoffTestDriver) Start(
	_ context.Context,
	spec domain.LaunchSpec,
	onSpawned func(domain.RuntimeLease) error,
	sink domain.DriverEventSink,
) (domain.DriverSession, error) {
	nativeID := spec.NativeSessionID
	if nativeID == "" {
		nativeID = d.name + "-thread-" + spec.SessionID
	}
	if onSpawned != nil {
		if err := onSpawned(domain.RuntimeLease{
			SessionID:       spec.SessionID,
			LaunchAttemptID: spec.LaunchAttemptID,
			PID:             3000 + int(d.nextSeqID.Add(1)),
			PGID:            3000,
			StartedAt:       time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
	}
	return &handoffTestDriverSession{
		driver:          d,
		sessionID:       spec.SessionID,
		launchAttemptID: spec.LaunchAttemptID,
		nativeID:        nativeID,
		sink:            sink,
	}, nil
}

func (d *handoffTestDriver) recordedInputs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.inputs...)
}

type handoffTestDriverSession struct {
	driver          *handoffTestDriver
	sessionID       string
	launchAttemptID int64
	nativeID        string
	sink            domain.DriverEventSink
	closeOnce       sync.Once
}

func (s *handoffTestDriverSession) PID() int                { return 3001 }
func (s *handoffTestDriverSession) PGID() int               { return 3001 }
func (s *handoffTestDriverSession) NativeSessionID() string { return s.nativeID }

func (s *handoffTestDriverSession) SendInput(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "guard_rejected", Err: err}
		}
	}
	s.driver.mu.Lock()
	s.driver.inputs = append(s.driver.inputs, input.Text)
	s.driver.mu.Unlock()

	go func() {
		time.Sleep(10 * time.Millisecond)
		msgPayload, _ := json.Marshal(domain.MessageEventPayload{
			Kind:  domain.StreamEventKindMessage,
			Role:  "assistant",
			Phase: domain.MessagePhaseFinalAnswer,
			Text:  "reply-from-" + s.driver.name,
		})
		_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
			StreamID:    s.sessionID + ":root",
			TurnID:      input.TurnID,
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: msgPayload,
			CreatedAt:   time.Now().UTC(),
		})
		turnPayload, _ := json.Marshal(domain.TurnEventPayload{
			Kind:   domain.StreamEventKindTurn,
			Status: domain.TurnStatusCompleted,
		})
		_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
			StreamID:    s.sessionID + ":root",
			TurnID:      input.TurnID,
			Kind:        domain.StreamEventKindTurn,
			PayloadJSON: turnPayload,
			CreatedAt:   time.Now().UTC(),
		})
	}()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *handoffTestDriverSession) Steer(_ context.Context, _ domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *handoffTestDriverSession) RespondDialog(_ context.Context, _ string, _ []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *handoffTestDriverSession) StopTurn(context.Context) error { return nil }

func (s *handoffTestDriverSession) Close(context.Context) error {
	s.closeOnce.Do(func() {
		go s.sink.OnProcessExit(context.Background(), s.launchAttemptID, nil)
	})
	return nil
}

func waitForSessionIdle(t *testing.T, ctx context.Context, st domain.Store, sessionID string) domain.Session {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sess, err := st.GetSession(ctx, sessionID)
		if err == nil && sess.Status == domain.SessionStatusIdle {
			return sess
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("session %s did not return to idle", sessionID)
	return domain.Session{}
}

func TestSessionHandoffHTTPPeerRPCAndEndToEndSQLite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	t.Run("routes local and capable remote peer and preserves historical codex visualizations", func(t *testing.T) {
		homeDir := t.TempDir()
		localDataDir := t.TempDir()
		localStore, err := store.OpenSeeded(ctx, filepath.Join(localDataDir, "zavod.sqlite"), store.WithNodeID("node-local"))
		if err != nil {
			t.Fatalf("open local store: %v", err)
		}
		t.Cleanup(func() { _ = localStore.Close() })

		localWS := workspace.New(localDataDir, workspace.WithHomeDir(homeDir))
		localCodex := &handoffTestDriver{name: "codex", modelID: "gpt-5.4"}
		localAgy := &handoffTestDriver{name: "agy", modelID: "gemini-3-pro"}
		localEng, err := engine.New(engine.Config{
			Store:     localStore,
			Workspace: localWS,
			NodeName:  "Local Node",
			NodeRole:  domain.NodeRoleHub,
			Drivers: map[string]domain.HarnessDriver{
				"codex": localCodex,
				"agy":   localAgy,
			},
		})
		if err != nil {
			t.Fatalf("new local engine: %v", err)
		}
		if err := localEng.Start(ctx); err != nil {
			t.Fatalf("start local engine: %v", err)
		}
		t.Cleanup(func() { _ = localEng.Shutdown(context.Background()) })

		remoteCodex := &handoffTestDriver{name: "codex", modelID: "gpt-5.4"}
		remoteAgy := &handoffTestDriver{name: "agy", modelID: "gemini-3-pro"}
		remote := newBidirTestNode(t, "node-remote", "Remote Node", domain.NodeRoleNode, remoteCodex, remoteAgy)

		// Connect remote peer to a hub using localEng's auth/hub setup.
		hub := newBidirTestNode(t, "node-hub", "Hub Node", domain.NodeRoleHub, localCodex, localAgy)
		_, token, err := hub.authSvc.CreatePeerInvite(ctx, "Remote Node", 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, cred, err := hub.authSvc.JoinPeer(ctx, token, "node-remote", "Remote Node")
		if err != nil {
			t.Fatal(err)
		}
		clientCtx, cancelClient := context.WithCancel(ctx)
		client, err := NewClient(ClientConfig{HubURL: hub.server.URL, Credential: cred, Engine: remote.engine})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); _ = client.Run(clientCtx) }()
		t.Cleanup(func() { cancelClient(); <-done })
		if err := client.WaitConnected(ctx); err != nil {
			t.Fatal(err)
		}
		waitForPeerState(t, hub.hub, "node-remote", true)

		srv, err := httpapi.NewServer(httpapi.ServerConfig{Engine: localEng, Peers: hub.hub})
		if err != nil {
			t.Fatal(err)
		}
		router := chi.NewRouter()
		httpapi.MountOpenAPI(router, srv)

		// /api/nodes advertises supportsSessionHandoff on both local and remote nodes.
		nodesRec := httptest.NewRecorder()
		router.ServeHTTP(nodesRec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/nodes", nil))
		if nodesRec.Code != http.StatusOK {
			t.Fatalf("GET /api/nodes = %d: %s", nodesRec.Code, nodesRec.Body.String())
		}
		var nodesResp api.ListNodesResponse
		if err := json.Unmarshal(nodesRec.Body.Bytes(), &nodesResp); err != nil {
			t.Fatalf("decode /api/nodes: %v", err)
		}
		for _, n := range nodesResp.Nodes {
			if n.SupportsSessionHandoff == nil || !*n.SupportsSessionHandoff {
				t.Fatalf("node %s supportsSessionHandoff = %v, want true", n.NodeId, n.SupportsSessionHandoff)
			}
		}

		// Local end-to-end: create codex session, run a turn, publish a codex visualization, then hand off to agy.
		createdLocal, err := localEng.CreateSession(ctx, domain.CreateSessionCmd{
			Harness: "codex",
			ModelID: "gpt-5.4",
		})
		if err != nil {
			t.Fatalf("CreateSession local: %v", err)
		}
		localSess := createdLocal.Session
		if _, err := localEng.SubmitInput(ctx, domain.SubmitInputCmd{
			SessionID: localSess.ID,
			CommandID: "cmd-handoff-1",
			Mode:      domain.InputModeSend,
			Text:      "Build feature alpha",
		}); err != nil {
			t.Fatalf("SubmitInput local: %v", err)
		}
		localSess = waitForSessionIdle(t, ctx, localStore, localSess.ID)
		if localSess.NativeSessionID == "" {
			t.Fatalf("expected non-empty codex nativeSessionId")
		}

		// Write a Codex thread visualization on disk before switching away from codex.
		codexVizDir := filepath.Join(homeDir, ".codex", "visualizations", localSess.NativeSessionID)
		if err := os.MkdirAll(codexVizDir, 0o700); err != nil {
			t.Fatalf("mkdir codex viz: %v", err)
		}
		wantVizHTML := "<html><body>codex-chart-survives-handoff</body></html>"
		if err := os.WriteFile(filepath.Join(codexVizDir, "chart.html"), []byte(wantVizHTML), 0o600); err != nil {
			t.Fatalf("write codex viz: %v", err)
		}
		vizKey := "zavod-viz:codex/" + localSess.NativeSessionID + "/chart.html"

		postHandoff := func(nodeID, sessID string, body api.HandoffSessionRequest, wantStatus int) api.HandoffSessionResponse {
			t.Helper()
			rawBody, _ := json.Marshal(body)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/nodes/"+nodeID+"/sessions/"+sessID+"/handoff", bytes.NewReader(rawBody))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != wantStatus {
				t.Fatalf("POST handoff (%s/%s) = %d, want %d: %s", nodeID, sessID, rec.Code, wantStatus, rec.Body.String())
			}
			if wantStatus != http.StatusOK {
				return api.HandoffSessionResponse{}
			}
			var out api.HandoffSessionResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode handoff response: %v", err)
			}
			return out
		}

		// 1) Local handoff codex -> agy (full).
		res1 := postHandoff("local", localSess.ID, api.HandoffSessionRequest{Harness: "agy"}, http.StatusOK)
		if res1.Strategy != api.HandoffStrategyFull || res1.Session.Harness != "agy" || res1.IncludedMessages < 2 {
			t.Fatalf("unexpected local full handoff response: %+v", res1)
		}
		transcriptFullPath := filepath.Join(localSess.WorkspaceDir, res1.TranscriptPath)
		transcriptBytes, err := os.ReadFile(transcriptFullPath)
		if err != nil {
			t.Fatalf("read written transcript %s: %v", transcriptFullPath, err)
		}
		if !strings.Contains(string(transcriptBytes), "Build feature alpha") {
			t.Fatalf("transcript missing original user prompt:\n%s", string(transcriptBytes))
		}

		// Historical Codex visualization MUST remain readable after switching session to agy!
		fc, err := localEng.ReadFile(ctx, localSess.ID, vizKey)
		if err != nil {
			t.Fatalf("ReadFile(%q) after switching to agy failed: %v", vizKey, err)
		}
		if fc.Content != wantVizHTML {
			t.Fatalf("ReadFile viz content = %q, want %q", fc.Content, wantVizHTML)
		}

		// Send a turn on agy and verify the brief was prepended to driver input.
		if _, err := localEng.SubmitInput(ctx, domain.SubmitInputCmd{
			SessionID: localSess.ID,
			CommandID: "cmd-handoff-2",
			Mode:      domain.InputModeSend,
			Text:      "Continue on agy",
		}); err != nil {
			t.Fatalf("SubmitInput on agy: %v", err)
		}
		waitForSessionIdle(t, ctx, localStore, localSess.ID)
		agyInputs := localAgy.recordedInputs()
		if len(agyInputs) != 1 || !strings.Contains(agyInputs[0], "Build feature alpha") || !strings.Contains(agyInputs[0], "Continue on agy") {
			t.Fatalf("expected brief + user message in agy driver input, got: %#v", agyInputs)
		}

		// 2) Switch back agy -> codex: must use delta strategy!
		res2 := postHandoff("local", localSess.ID, api.HandoffSessionRequest{Harness: "codex"}, http.StatusOK)
		if res2.Strategy != api.HandoffStrategyDelta || res2.Session.Harness != "codex" {
			t.Fatalf("expected delta handoff back to codex, got: %+v", res2)
		}

		// 3) Remote peer handoff over peer tunnel.
		createdRemote, err := remote.engine.CreateSession(ctx, domain.CreateSessionCmd{
			Harness: "codex",
			ModelID: "gpt-5.4",
		})
		if err != nil {
			t.Fatalf("CreateSession remote: %v", err)
		}
		remoteSess := createdRemote.Session
		remoteRes := postHandoff("node-remote", remoteSess.ID, api.HandoffSessionRequest{Harness: "agy"}, http.StatusOK)
		if remoteRes.Strategy != api.HandoffStrategyFull || remoteRes.Session.Harness != "agy" {
			t.Fatalf("unexpected remote handoff response: %+v", remoteRes)
		}

		// 4) Offline node returns 503.
		postHandoff("missing-node", "sess-x", api.HandoffSessionRequest{Harness: "agy"}, http.StatusServiceUnavailable)
	})

	t.Run("rejects handoff RPC on legacy peer without SupportsSessionHandoff", func(t *testing.T) {
		hub, _ := dialRawPeerWithOpts(t, ctx, "legacy-handoff-peer", rawPeerOpts{
			nodeInfo: domain.NodeInfo{
				SupportsFirstSendRecovery: true,
				SupportsSessionHandoff:    false,
			},
		})
		if _, err := hub.HandoffSession(ctx, "legacy-handoff-peer", domain.HandoffSessionCmd{
			SessionID: "sess-1",
			Harness:   "agy",
		}); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("HandoffSession(legacy) err = %v, want ErrUnsupportedCapability", err)
		}

		a := newBidirTestNode(t, "local-hub", "Local Hub", domain.NodeRoleHub)
		srv, err := httpapi.NewServer(httpapi.ServerConfig{Engine: a.engine, Peers: hub})
		if err != nil {
			t.Fatal(err)
		}
		router := chi.NewRouter()
		httpapi.MountOpenAPI(router, srv)
		rawBody, _ := json.Marshal(api.HandoffSessionRequest{Harness: "agy"})
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/nodes/legacy-handoff-peer/sessions/sess-1/handoff", bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST legacy peer handoff = %d, want 400: %s", rec.Code, rec.Body.String())
		}
	})
}

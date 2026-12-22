package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

type forkCapableDriver struct {
	*handoffTestDriver
	forkMu     sync.Mutex
	forkReqs   []domain.NativeForkRequest
	forkResult string
	forkErr    error
}

func (d *forkCapableDriver) ForkNativeSession(_ context.Context, req domain.NativeForkRequest) (domain.NativeForkResult, error) {
	d.forkMu.Lock()
	d.forkReqs = append(d.forkReqs, req)
	res := d.forkResult
	err := d.forkErr
	d.forkMu.Unlock()
	if err != nil {
		return domain.NativeForkResult{}, err
	}
	return domain.NativeForkResult{NativeSessionID: res}, nil
}

func setupForkTestServer(t *testing.T, drivers map[string]domain.HarnessDriver) (*store.Store, *workspace.Inspector, *engine.Engine, http.Handler, string) {
	t.Helper()
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(context.Background(), dataDir+"/zavod.sqlite", store.WithNodeID("node-local"))
	if err != nil {
		t.Fatalf("store.OpenSeeded: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ws := workspace.New(dataDir)
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		Drivers:   drivers,
		NodeName:  "local-node",
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	meta, err := st.NodeMeta(context.Background())
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}

	srv, err := httpapi.NewServer(httpapi.ServerConfig{
		Engine: eng,
	})
	if err != nil {
		t.Fatalf("httpapi.NewServer: %v", err)
	}
	r := chi.NewRouter()
	httpapi.MountOpenAPI(r, srv)
	return st, ws, eng, r, meta.NodeID
}

func postForkHTTP(t *testing.T, handler http.Handler, nodeID, sessionID string, body api.ForkSessionRequest) (*httptest.ResponseRecorder, api.ForkSessionResponse) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal fork req: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+nodeID+"/sessions/"+sessionID+"/fork", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var out api.ForkSessionResponse
	if rec.Code == http.StatusCreated {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode fork response: %v (body=%s)", err, rec.Body.String())
		}
	}
	return rec, out
}

func seedTwoTurnSession(t *testing.T, st *store.Store, eng *engine.Engine, harness string) (domain.Session, int64, int64, int64, int64, domain.AttachmentRef) {
	t.Helper()
	ctx := context.Background()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Refactor auth",
		Harness: harness,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess := created.Session

	att, err := eng.SaveUpload(ctx, sess.ID, "spec.txt", "text/plain", strings.NewReader("attachment payload"))
	if err != nil {
		t.Fatalf("SaveUpload: %v", err)
	}

	if _, _, err := st.RecordOpenedNativeSession(ctx, sess.ID, domain.SessionStatusIdle, "native-src-1"); err != nil {
		t.Fatalf("RecordOpenedNativeSession: %v", err)
	}

	mustRaw := func(v any) json.RawMessage {
		b, mErr := json.Marshal(v)
		if mErr != nil {
			t.Fatalf("marshal: %v", mErr)
		}
		return b
	}

	now := time.Now().UTC()
	appended, err := st.AppendEvents(ctx, sess.ID, []domain.NewStreamEvent{
		{
			TurnID: "turn-1", Kind: domain.StreamEventKindMessage, CreatedAt: now.Add(-5 * time.Minute),
			PayloadJSON: mustRaw(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: "First prompt",
				Attachments: []domain.AttachmentRef{att}, DeliveryAttemptID: "att-1", DeliveryState: domain.DeliveryStateDelivered,
			}),
		},
		{
			TurnID: "turn-1", Kind: domain.StreamEventKindTurn, CreatedAt: now.Add(-5 * time.Minute),
			PayloadJSON: mustRaw(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted}),
		},
		{
			TurnID: "turn-1", Kind: domain.StreamEventKindMessage, CreatedAt: now.Add(-4 * time.Minute),
			PayloadJSON: mustRaw(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "a1", Text: "First ", Delta: true,
			}),
		},
		{
			TurnID: "turn-1", Kind: domain.StreamEventKindMessage, CreatedAt: now.Add(-4 * time.Minute),
			PayloadJSON: mustRaw(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "a1", Text: "First answer", Delta: false,
			}),
		},
		{
			TurnID: "turn-1", Kind: domain.StreamEventKindTurn, CreatedAt: now.Add(-4 * time.Minute),
			PayloadJSON: mustRaw(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted}),
		},
		{
			TurnID: "turn-2", Kind: domain.StreamEventKindMessage, CreatedAt: now.Add(-2 * time.Minute),
			PayloadJSON: mustRaw(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: "Second prompt",
				DeliveryAttemptID: "att-2", DeliveryState: domain.DeliveryStateDelivered,
			}),
		},
		{
			TurnID: "turn-2", Kind: domain.StreamEventKindTurn, CreatedAt: now.Add(-2 * time.Minute),
			PayloadJSON: mustRaw(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusStarted}),
		},
		{
			TurnID: "turn-2", Kind: domain.StreamEventKindMessage, CreatedAt: now.Add(-1 * time.Minute),
			PayloadJSON: mustRaw(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "a2", Text: "Second answer",
			}),
		},
		{
			TurnID: "turn-2", Kind: domain.StreamEventKindTurn, CreatedAt: now.Add(-1 * time.Minute),
			PayloadJSON: mustRaw(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted}),
		},
	})
	if err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}
	u1Seq := appended[0].Seq
	a1DeltaSeq := appended[2].Seq
	u2Seq := appended[5].Seq
	a2Seq := appended[7].Seq
	return sess, u1Seq, a1DeltaSeq, u2Seq, a2Seq, att
}

func TestForkSessionHTTPAndEngine(t *testing.T) {
	piDrv := &forkCapableDriver{
		handoffTestDriver: &handoffTestDriver{name: "pi", modelID: "anthropic/claude-sonnet"},
		forkResult:        "native-forked-pi-1",
	}
	agyDrv := &forkCapableDriver{
		handoffTestDriver: &handoffTestDriver{name: "agy", modelID: "pro"},
		forkErr:           domain.ErrUnsupportedCapability,
	}

	st, _, eng, handler, nodeID := setupForkTestServer(t, map[string]domain.HarnessDriver{
		"pi":  piDrv,
		"agy": agyDrv,
	})

	info, err := eng.NodeIdentity(context.Background())
	if err != nil || !info.SupportsSessionFork {
		t.Fatalf("NodeIdentity SupportsSessionFork = (%v, %v), want true", info.SupportsSessionFork, err)
	}

	srcSess, u1Seq, a1DeltaSeq, u2Seq, a2Seq, att := seedTwoTurnSession(t, st, eng, "pi")

	t.Run("native fork from user message 2 copies turn 1, copies upload, and returns prefillText", func(t *testing.T) {
		rec, resp := postForkHTTP(t, handler, nodeID, srcSess.ID, api.ForkSessionRequest{
			AnchorSeq: u2Seq,
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
		}
		if resp.Strategy != api.ForkStrategyNative {
			t.Fatalf("strategy = %q, want native", resp.Strategy)
		}
		if resp.PrefillText == nil || *resp.PrefillText != "Second prompt" {
			t.Fatalf("prefillText = %v, want Second prompt", resp.PrefillText)
		}
		if resp.Session.Title != "Refactor auth (ветка)" {
			t.Fatalf("title = %q, want default branch title", resp.Session.Title)
		}

		// Verify forked session persisted native ID, copied turn 1 only, and copied upload.
		forkedSess, err := st.GetSession(context.Background(), resp.Session.Id)
		if err != nil {
			t.Fatalf("GetSession(forked): %v", err)
		}
		if forkedSess.NativeSessionID != "native-forked-pi-1" || forkedSess.PendingHandoffPath != "" {
			t.Fatalf("forked native=%q pendingHandoff=%q", forkedSess.NativeSessionID, forkedSess.PendingHandoffPath)
		}
		snap, err := st.ReadSessionSnapshot(context.Background(), resp.Session.Id)
		if err != nil {
			t.Fatalf("ReadSessionSnapshot: %v", err)
		}
		var sawFirst, sawSecond bool
		for _, ev := range snap.Events {
			if ev.Kind == domain.StreamEventKindMessage {
				var p domain.MessageEventPayload
				if json.Unmarshal(ev.PayloadJSON, &p) == nil {
					if p.Text == "First answer" {
						sawFirst = true
					}
					if p.Text == "Second prompt" || p.Text == "Second answer" {
						sawSecond = true
					}
					if p.DeliveryAttemptID != "" {
						t.Fatalf("copied message retained transient deliveryAttemptId %q", p.DeliveryAttemptID)
					}
				}
			}
		}
		if !sawFirst || sawSecond {
			t.Fatalf("copied messages sawFirst=%v sawSecond=%v, want true/false", sawFirst, sawSecond)
		}
		if _, err := eng.GetUpload(context.Background(), resp.Session.Id, att.ID); err != nil {
			t.Fatalf("expected attachment %s to be copied into forked session: %v", att.ID, err)
		}
	})

	t.Run("fork from assistant 1 delta seq falls back to handoff when cross-harness", func(t *testing.T) {
		targetHarness := "agy"
		customTitle := "Try AGY branch"
		rec, resp := postForkHTTP(t, handler, nodeID, srcSess.ID, api.ForkSessionRequest{
			AnchorSeq: a1DeltaSeq,
			Harness:   &targetHarness,
			Title:     &customTitle,
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
		}
		if resp.Strategy != api.ForkStrategyHandoff {
			t.Fatalf("strategy = %q, want handoff", resp.Strategy)
		}
		if resp.PrefillText != nil && *resp.PrefillText != "" {
			t.Fatalf("expected empty prefillText for assistant fork, got %q", *resp.PrefillText)
		}
		if resp.TranscriptPath == nil || !strings.HasPrefix(*resp.TranscriptPath, "handoffs/") {
			t.Fatalf("expected handoffs/ transcriptPath, got %v", resp.TranscriptPath)
		}
		if resp.Session.Title != customTitle || resp.Session.Harness != "agy" {
			t.Fatalf("unexpected forked session metadata: %+v", resp.Session)
		}
		forkedSess, err := st.GetSession(context.Background(), resp.Session.Id)
		if err != nil {
			t.Fatalf("GetSession: %v", err)
		}
		if forkedSess.PendingHandoffPath == "" {
			t.Fatalf("expected PendingHandoffPath to be persisted for handoff-strategy fork")
		}
	})

	t.Run("fork before first user message creates empty session with prefillText", func(t *testing.T) {
		rec, resp := postForkHTTP(t, handler, nodeID, srcSess.ID, api.ForkSessionRequest{
			AnchorSeq: u1Seq,
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
		}
		if resp.Strategy != api.ForkStrategyEmpty {
			t.Fatalf("strategy = %q, want empty", resp.Strategy)
		}
		if resp.PrefillText == nil || *resp.PrefillText != "First prompt" {
			t.Fatalf("prefillText = %v, want First prompt", resp.PrefillText)
		}
	})

	t.Run("native fork failure transparently falls back to handoff brief", func(t *testing.T) {
		piDrv.forkMu.Lock()
		piDrv.forkErr = errors.New("simulated native fork error")
		piDrv.forkMu.Unlock()
		defer func() {
			piDrv.forkMu.Lock()
			piDrv.forkErr = nil
			piDrv.forkMu.Unlock()
		}()

		rec, resp := postForkHTTP(t, handler, nodeID, srcSess.ID, api.ForkSessionRequest{
			AnchorSeq: a2Seq,
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
		}
		if resp.Strategy != api.ForkStrategyHandoff {
			t.Fatalf("strategy = %q, want handoff fallback", resp.Strategy)
		}
	})

	t.Run("rejects fork RPC on legacy peer without SupportsSessionFork", func(t *testing.T) {
		hub := NewHub(HubConfig{})
		hub.mu.Lock()
		hub.peers["legacy-peer"] = &peerConn{
			info: domain.NodeInfo{
				NodeID:              "legacy-peer",
				State:               domain.NodeStateOnline,
				SupportsSessionFork: false,
			},
		}
		hub.mu.Unlock()

		_, err := hub.ForkSession(context.Background(), "legacy-peer", domain.ForkSessionCmd{
			SessionID: "s1",
			AnchorSeq: 1,
		})
		if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("legacy peer ForkSession err = %v, want ErrUnsupportedCapability", err)
		}
	})
}

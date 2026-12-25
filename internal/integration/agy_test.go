package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	"github.com/kaktusss123/zavod-next/internal/driver/claude"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
)

func testCodexModels() []domain.ModelInfo {
	return []domain.ModelInfo{
		{ID: "gpt-5.4", DisplayName: "GPT-5.4", ThinkingLevels: []string{"low", "medium", "high", "xhigh"}},
	}
}

func TestListNodesIncludesHarnessesWhenCLIsAreUnavailable(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenSeeded(t.Context(), filepath.Join(dir, "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	reg := driver.NewDefaultRegistry(codex.Config{Models: testCodexModels()}, agy.Config{
		BinaryPath: filepath.Join(dir, "missing-agy"),
	}, pi.Config{BinaryPath: filepath.Join(dir, "missing-pi")}, claude.Config{BinaryPath: filepath.Join(dir, "missing-claude")})
	drivers := make(map[string]domain.HarnessDriver)
	for _, name := range reg.Names() {
		drv, err := reg.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		drivers[name] = drv
	}
	eng, err := engine.New(engine.Config{NodeName: "mixed", NodeRole: domain.NodeRoleLocal, Store: st, Drivers: drivers})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	srv, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	httpServer := httptest.NewServer(srv)
	defer httpServer.Close()

	status, raw := httpJSON(t, http.MethodGet, httpServer.URL+"/api/nodes", "", nil)
	var nodes api.ListNodesResponse
	if err := json.Unmarshal(raw, &nodes); err != nil || status != http.StatusOK || len(nodes.Nodes) != 1 {
		t.Fatalf("GET /api/nodes status=%d body=%s err=%v", status, raw, err)
	}
	caps := nodes.Nodes[0].Capabilities
	if len(caps) != 4 || caps[1].Harness != "claude" || caps[0].Harness != "agy" || caps[2].Harness != "codex" || caps[3].Harness != "pi" ||
		len(caps[0].Models) != 0 || !caps[0].SupportsNativeResume || len(caps[2].Models) == 0 ||
		len(caps[3].Models) != 0 || !caps[3].SupportsNativeResume || caps[3].SupportsSubagents {
		t.Fatalf("unexpected capabilities %+v", caps)
	}
}

func TestLateSecretMarkLiveResync(t *testing.T) {
	ctx := t.Context()
	const sentinel = "SYNTHETIC_ENGINE_LATE_SECRET_5566"

	realStore, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "late-secret.sqlite"),
		store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = realStore.Close() }()

	drv := newScriptedDriver("agy")
	eng, err := engine.New(engine.Config{
		NodeName: "test", NodeRole: domain.NodeRoleLocal, Store: realStore,
		Drivers: map[string]domain.HarnessDriver{"agy": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	sess, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-secret", Title: "Secret Session", Harness: "agy",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherSess, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-other", Title: "Other Session", Harness: "agy",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start a live turn so driverSink is active for sess-secret.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: sess.Session.ID, CommandID: "cmd-start", Text: "run tool", Mode: domain.InputModeSend,
	}); err != nil {
		t.Fatal(err)
	}
	ds := drv.latestSession(sess.Session.ID)
	if ds == nil {
		t.Fatal("missing scripted session")
	}

	toolRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-late", Name: "run_command",
		Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusRunning,
		Summary: "Run " + sentinel, RawArguments: `{"cmd":"` + sentinel + `"}`,
	})
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t-late", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolRaw,
	}); err != nil {
		t.Fatal(err)
	}
	schemaRaw, _, err := domain.BuildPermissionDialog(
		domain.PermissionMetadata{TurnID: "t-late", ToolCallID: "tc-late", AnswerMode: domain.DialogAckModeWrittenToStdin},
		[]domain.PermissionDecisionOption{
			{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
			{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "dlg-late",
		SessionID:   sess.Session.ID,
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  schemaRaw,
		PayloadJSON: json.RawMessage(`{"title":"Approve ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Open ready live subscriptions on both sess-secret and sess-other.
	liveSub, err := eng.SubscribeSession(ctx, sess.Session.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer liveSub.Close()
	preMarkSeq := liveSub.Initial().Snapshot.Seq

	otherSub, err := eng.SubscribeSession(ctx, otherSess.Session.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer otherSub.Close()

	// 2. Open an in-flight StreamSessionHistory that pauses after page 0.
	page0Sent := make(chan struct{})
	releasePage := make(chan struct{})
	type historyResult struct {
		sub  domain.SessionSubscription
		done bool
		err  error
	}
	histResCh := make(chan historyResult, 1)
	go func() {
		var sawDone bool
		sub, hErr := eng.StreamSessionHistory(ctx, sess.Session.ID, "", 0, domain.SessionHistoryOpts{}, func(pageCtx context.Context, page domain.SessionHistoryPage) error {
			if page.Done {
				sawDone = true
			}
			if page.Index == 0 {
				close(page0Sent)
				select {
				case <-pageCtx.Done():
					return pageCtx.Err()
				case <-releasePage:
				}
			}
			return nil
		})
		histResCh <- historyResult{sub: sub, done: sawDone, err: hErr}
	}()
	<-page0Sent
	defer close(releasePage)

	// 3. Emit late secret mark and verify live resync + history invalidation.
	safeRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-late", Name: "tool",
		Category: domain.ToolCallCategoryOther, Status: domain.ToolCallStatusFailed,
	})
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t-late", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: safeRaw, SecretToolCallID: "tc-late",
	}); err != nil {
		t.Fatalf("late secret OnEvent failed: %v", err)
	}

	// Ready live subscription must receive seq_gap.
	select {
	case reason, ok := <-liveSub.Resync():
		if !ok || reason != domain.ResyncReasonSeqGap {
			t.Fatalf("liveSub.Resync() = (%q, %v), want (%q, true)", reason, ok, domain.ResyncReasonSeqGap)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for liveSub resync")
	}

	// In-flight StreamSessionHistory must abort before Done and return seq_gap.
	select {
	case hr := <-histResCh:
		if hr.err != nil || hr.done || hr.sub == nil || hr.sub.Initial().ResyncReason != domain.ResyncReasonSeqGap {
			t.Fatalf("in-flight StreamSessionHistory = (done=%v, sub=%v, err=%v), want ResyncReasonSeqGap without Done", hr.done, hr.sub, hr.err)
		}
		hr.sub.Close()
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight StreamSessionHistory to abort")
	}

	// Unrelated session subscription and NodeEpoch must remain untouched.
	select {
	case reason := <-otherSub.Resync():
		t.Fatalf("unrelated session unexpectedly resynced: %q", reason)
	default:
	}
	info, err := eng.NodeInfo(ctx)
	if err != nil || info.NodeEpoch != "epoch-1" {
		t.Fatalf("NodeEpoch changed unexpectedly: %+v (%v)", info, err)
	}

	// 4. Subsequent OnDialogCancel must not republish sentinel.
	if err := ds.sink.OnDialogCancel(ctx, "dlg-late"); err != nil {
		t.Fatal(err)
	}

	// 5. Cursor reconnect via legacy SubscribeSession returns seq_gap.
	cursorSub, err := eng.SubscribeSession(ctx, sess.Session.ID, "epoch-1", preMarkSeq)
	if err != nil {
		t.Fatal(err)
	}
	defer cursorSub.Close()
	if cursorSub.Initial().ResyncReason != domain.ResyncReasonSeqGap {
		t.Fatalf("cursor SubscribeSession ResyncReason = %q, want %q", cursorSub.Initial().ResyncReason, domain.ResyncReasonSeqGap)
	}

	// 6. Store holds exactly 2 committed redacted tc-late events (no duplicate from OnDialogCancel),
	// and cursor reconnect via StreamSessionHistory forces BaseSeq=0 with no sentinel and compacts
	// the two same-turn tc-late updates into a single redacted failed tool_call event.
	rawToolEvents, err := realStore.ReadToolCallEventsAfter(ctx, sess.Session.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var committedLateEvents int
	for _, ev := range rawToolEvents {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			t.Fatalf("sentinel leaked in stored tool_call event seq=%d: %s", ev.Seq, ev.PayloadJSON)
		}
		if strings.Contains(string(ev.PayloadJSON), `"tc-late"`) {
			committedLateEvents++
		}
	}
	if committedLateEvents != 2 {
		t.Fatalf("stored tc-late tool_call events = %d, want 2 (original redacted + single committed late mark, no duplicate)", committedLateEvents)
	}

	var (
		baseSeq       int64 = -1
		secretEvents  int
		compactedLast domain.ToolCallEventPayload
	)
	histSub, err := eng.StreamSessionHistory(ctx, sess.Session.ID, "epoch-1", preMarkSeq, domain.SessionHistoryOpts{}, func(_ context.Context, page domain.SessionHistoryPage) error {
		if page.Index == 0 {
			baseSeq = page.BaseSeq
		}
		for _, d := range page.Dialogs {
			if strings.Contains(string(d.PayloadJSON), sentinel) || strings.Contains(string(d.SchemaJSON), sentinel) {
				t.Fatalf("sentinel leaked in history dialog: %s", d.PayloadJSON)
			}
		}
		for _, ev := range page.Events {
			if strings.Contains(string(ev.PayloadJSON), sentinel) {
				t.Fatalf("sentinel leaked in history event seq=%d: %s", ev.Seq, ev.PayloadJSON)
			}
			if ev.Kind == domain.StreamEventKindToolCall && strings.Contains(string(ev.PayloadJSON), `"tc-late"`) {
				secretEvents++
				if err := json.Unmarshal(ev.PayloadJSON, &compactedLast); err != nil {
					t.Fatal(err)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer histSub.Close()
	if baseSeq != 0 {
		t.Fatalf("cursor StreamSessionHistory BaseSeq = %d, want 0", baseSeq)
	}
	if secretEvents != 1 || compactedLast.Status != domain.ToolCallStatusFailed {
		t.Fatalf("compacted tc-late history events = %d (last status=%q), want 1 with status=%q", secretEvents, compactedLast.Status, domain.ToolCallStatusFailed)
	}
}

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
)

func TestListNodesIncludesHarnessesWhenCLIsAreUnavailable(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(t.Context(), filepath.Join(dir, "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	reg := driver.NewDefaultRegistry(codex.Config{Models: codex.DefaultModels()}, agy.Config{
		BinaryPath: filepath.Join(dir, "missing-agy"),
	}, pi.Config{BinaryPath: filepath.Join(dir, "missing-pi")})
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
	if len(caps) != 3 || caps[0].Harness != "agy" || caps[1].Harness != "codex" || caps[2].Harness != "pi" ||
		len(caps[0].Models) != 0 || !caps[0].SupportsNativeResume || len(caps[1].Models) == 0 ||
		len(caps[2].Models) != 0 || !caps[2].SupportsNativeResume || caps[2].SupportsSubagents {
		t.Fatalf("unexpected capabilities %+v", caps)
	}
}

type oneShotFailSecretStore struct {
	*store.Store
	secretAttempts atomic.Int32
}

func (s *oneShotFailSecretStore) AppendEvents(ctx context.Context, sessionID string, events []domain.NewStreamEvent) ([]domain.StreamEvent, error) {
	for _, ev := range events {
		if ev.SecretToolCallID != "" {
			if s.secretAttempts.Add(1) == 1 {
				return nil, errors.New("injected transient sqlite write error")
			}
		}
	}
	return s.Store.AppendEvents(ctx, sessionID, events)
}

func TestLateSecretMarkRetryAndLiveResync(t *testing.T) {
	ctx := t.Context()
	const sentinel = "SYNTHETIC_ENGINE_LATE_SECRET_5566"

	realStore, err := store.Open(ctx, filepath.Join(t.TempDir(), "late-secret.sqlite"),
		store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = realStore.Close() }()

	wrapped := &oneShotFailSecretStore{Store: realStore}
	drv := newScriptedDriver("agy")
	eng, err := engine.New(engine.Config{
		NodeName: "test", NodeRole: domain.NodeRoleLocal, Store: wrapped,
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
		sub, hErr := eng.StreamSessionHistory(ctx, sess.Session.ID, "", 0, func(pageCtx context.Context, page domain.SessionHistoryPage) error {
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

	// 3. Emit late secret mark: first AppendEvents fails transiently, bounded retry recovers.
	safeRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-late", Name: "tool",
		Category: domain.ToolCallCategoryOther, Status: domain.ToolCallStatusFailed,
	})
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t-late", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: safeRaw, SecretToolCallID: "tc-late",
	}); err != nil {
		t.Fatalf("late secret OnEvent failed after single transient error: %v", err)
	}
	if got := wrapped.secretAttempts.Load(); got != 2 {
		t.Fatalf("secret AppendEvents attempts = %d, want 2", got)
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

	// 6. Cursor reconnect via StreamSessionHistory forces BaseSeq=0 and contains no sentinel.
	var (
		baseSeq      int64 = -1
		secretEvents int
	)
	histSub, err := eng.StreamSessionHistory(ctx, sess.Session.ID, "epoch-1", preMarkSeq, func(_ context.Context, page domain.SessionHistoryPage) error {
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
	if secretEvents != 2 {
		t.Fatalf("tc-late tool_call events = %d, want 2 (original redacted + single committed late mark, no duplicate)", secretEvents)
	}
}

func TestClosingLaunchLateSecretMarkAndNegativeControls(t *testing.T) {
	ctx := t.Context()
	const (
		sessionID = "sess-stop-secret"
		sentinel  = "SYNTHETIC_STOP_RACE_SECRET_9911"
	)

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "stop-secret.sqlite"),
		store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	closeEntered := make(chan struct{})
	releaseClose := make(chan struct{})
	drv := newScriptedDriver("agy")
	drv.onClose = func(_ *scriptedSession, _ context.Context) error {
		close(closeEntered)
		<-releaseClose
		return nil
	}
	eng, err := engine.New(engine.Config{
		NodeName: "test", NodeRole: domain.NodeRoleLocal, Store: st,
		Drivers: map[string]domain.HarnessDriver{"agy": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	if _, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Stop Secret Race", Harness: "agy",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: sessionID, CommandID: "cmd-stop-start", Text: "run tool", Mode: domain.InputModeSend,
	}); err != nil {
		t.Fatal(err)
	}
	ds := drv.latestSession(sessionID)
	if ds == nil {
		t.Fatal("missing scripted session")
	}

	toolT1, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-shared", Name: "run_command",
		Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusRunning,
		Summary: "Run " + sentinel, RawArguments: `{"cmd":"` + sentinel + `"}`,
	})
	toolT2, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-shared", Name: "run_command",
		Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
		Summary: "other-turn-visible", RawArguments: `{"cmd":"other-turn-visible"}`,
	})
	for _, ev := range []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolT1},
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindToolCall, PayloadJSON: toolT2},
	} {
		if err := ds.sink.OnEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	permOnlySchema, _, err := domain.BuildPermissionDialog(
		domain.PermissionMetadata{TurnID: "t1", ToolCallID: "tc-perm-only", AnswerMode: domain.DialogAckModeWrittenToStdin},
		[]domain.PermissionDecisionOption{
			{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
			{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.sink.OnDialogOpen(ctx, domain.Dialog{
		RequestID:   "dlg-perm-only",
		SessionID:   sessionID,
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  permOnlySchema,
		PayloadJSON: json.RawMessage(`{"title":"Approve ` + sentinel + `","availableDecisions":["approved","cancel"]}`),
	}); err != nil {
		t.Fatal(err)
	}

	beforeSnap, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var sawSentinelBefore bool
	for _, ev := range beforeSnap.Events {
		if strings.Contains(string(ev.PayloadJSON), sentinel) {
			sawSentinelBefore = true
			break
		}
	}
	if !sawSentinelBefore {
		t.Fatal("expected unredacted tool_call in snapshot before Stop")
	}

	if err := eng.StopSession(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closeEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for StopSession to enter Close")
	}
	defer close(releaseClose)

	snapAfterStop, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	eventCountBeforeStale := len(snapAfterStop.Events)

	liveSub, err := eng.SubscribeSession(ctx, sessionID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer liveSub.Close()

	// 1. Neighboring normal callback from closing generation creates no event.
	staleMsg, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: "stale-normal-msg",
	})
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: staleMsg,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Negative control: missing full address creates no event and does not hide t2's tc-shared.
	spoofPayload, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-shared", Name: "spoofed",
		Category: domain.ToolCallCategoryOther, Status: domain.ToolCallStatusCompleted,
		Summary: "spoofed-text", Output: "spoofed-out",
	})
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t-missing", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: spoofPayload, SecretToolCallID: "tc-shared",
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case reason, ok := <-liveSub.Resync():
		t.Fatalf("stale negative controls unexpectedly affected liveSub.Resync(): reason=%q ok=%v", reason, ok)
	default:
	}

	snapAfterNeg, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapAfterNeg.Events) != eventCountBeforeStale {
		t.Fatalf("stale normal/missing-address callbacks created events: got %d, want %d", len(snapAfterNeg.Events), eventCountBeforeStale)
	}

	// 3. Valid closing secret mark for recorded (root, t1, tc-shared) invalidates live subscriber,
	//    redacts t1 using canonical safe fields from the existing record, and ignores stale payload.
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: spoofPayload, SecretToolCallID: "tc-shared",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case reason, ok := <-liveSub.Resync():
		if !ok || reason != domain.ResyncReasonSeqGap {
			t.Fatalf("liveSub.Resync() = (%q, %v), want (%q, true)", reason, ok, domain.ResyncReasonSeqGap)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for liveSub resync on closing secret mark")
	}

	// 4. Permission-only address (root, t1, tc-perm-only) redacts the dialog without inventing a tool_call.
	if err := ds.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall,
		PayloadJSON: spoofPayload, SecretToolCallID: "tc-perm-only",
	}); err != nil {
		t.Fatal(err)
	}

	afterSnap, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var (
		t1RedactedCount int
		sawT2Visible    bool
	)
	for _, ev := range afterSnap.Events {
		raw := string(ev.PayloadJSON)
		if strings.Contains(raw, sentinel) {
			t.Fatalf("sentinel leaked after closing secret mark in seq=%d: %s", ev.Seq, raw)
		}
		if strings.Contains(raw, "spoofed") {
			t.Fatalf("stale driver payload leaked in seq=%d: %s", ev.Seq, raw)
		}
		if ev.Kind == domain.StreamEventKindToolCall {
			var tc domain.ToolCallEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &tc); err != nil {
				t.Fatal(err)
			}
			if tc.ToolCallID == "tc-perm-only" {
				t.Fatalf("permission-only closing mark invented a tool_call event: %s", raw)
			}
			if ev.TurnID == "t1" && tc.ToolCallID == "tc-shared" {
				t1RedactedCount++
				if tc.Name != "tool" || tc.Status != domain.ToolCallStatusRunning {
					t.Fatalf("closing mark altered canonical fields: got name=%q status=%q, want name=tool status=running", tc.Name, tc.Status)
				}
			}
			if ev.TurnID == "t2" && tc.ToolCallID == "tc-shared" && strings.Contains(tc.Summary, "other-turn-visible") {
				sawT2Visible = true
			}
		}
	}
	if t1RedactedCount != 2 {
		t.Fatalf("t1 tc-shared events = %d, want 2 (original redacted + canonical mark)", t1RedactedCount)
	}
	if !sawT2Visible {
		t.Fatal("other turn's matching local toolCallId was unexpectedly redacted")
	}
	for _, d := range afterSnap.Dialogs {
		if d.RequestID == "dlg-perm-only" && string(d.PayloadJSON) != `{"isSecret":true}` {
			t.Fatalf("permission-only dialog not redacted: %s", d.PayloadJSON)
		}
	}
}

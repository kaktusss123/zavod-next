package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type handoffMockStore struct {
	*mockStore
	threads map[string]domain.SessionHarnessThread
}

func newHandoffMockStore(nodeID, epoch string) *handoffMockStore {
	return &handoffMockStore{
		mockStore: newMockStore(nodeID, epoch),
		threads:   make(map[string]domain.SessionHarnessThread),
	}
}

func threadKey(sessionID, harness string) string {
	return sessionID + "\x00" + harness
}

func (s *handoffMockStore) RecordOpenedNativeSession(ctx context.Context, sessionID string, status domain.SessionStatus, nativeSessionID string) (domain.Session, domain.StreamEvent, error) {
	sess, ev, err := s.mockStore.RecordOpenedNativeSession(ctx, sessionID, status, nativeSessionID)
	if err != nil {
		return sess, ev, err
	}
	if nativeSessionID != "" {
		s.mu.Lock()
		k := threadKey(sessionID, sess.Harness)
		prev := s.threads[k]
		lastSeq := int64(0)
		if prev.NativeSessionID == nativeSessionID {
			lastSeq = prev.LastSeenSeq
		}
		s.threads[k] = domain.SessionHarnessThread{
			SessionID:       sessionID,
			Harness:         sess.Harness,
			NativeSessionID: nativeSessionID,
			LastSeenSeq:     lastSeq,
			UpdatedAt:       time.Now().UTC(),
		}
		s.mu.Unlock()
	}
	return sess, ev, nil
}

func (s *handoffMockStore) CompleteRootTurn(ctx context.Context, sessionID string, event domain.NewStreamEvent, nextStatus domain.SessionStatus, pauseQueue bool) (domain.Session, []domain.StreamEvent, error) {
	sess, events, err := s.mockStore.CompleteRootTurn(ctx, sessionID, event, nextStatus, pauseQueue)
	if err != nil {
		return sess, events, err
	}
	if sess.NativeSessionID != "" && len(events) > 0 {
		var turnSeq int64
		for _, ev := range events {
			if ev.Kind == domain.StreamEventKindTurn {
				turnSeq = ev.Seq
			}
		}
		if turnSeq > 0 {
			s.mu.Lock()
			k := threadKey(sessionID, sess.Harness)
			prev := s.threads[k]
			if prev.NativeSessionID == sess.NativeSessionID && prev.LastSeenSeq > turnSeq {
				turnSeq = prev.LastSeenSeq
			}
			s.threads[k] = domain.SessionHarnessThread{
				SessionID:       sessionID,
				Harness:         sess.Harness,
				NativeSessionID: sess.NativeSessionID,
				LastSeenSeq:     turnSeq,
				UpdatedAt:       time.Now().UTC(),
			}
			s.mu.Unlock()
		}
	}
	return sess, events, nil
}

func (s *handoffMockStore) GetSessionHarnessThread(_ context.Context, sessionID, harness string) (*domain.SessionHarnessThread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadKey(sessionID, harness)]
	if !ok {
		return nil, nil
	}
	cp := t
	return &cp, nil
}

func (s *handoffMockStore) HasSessionNativeThread(_ context.Context, sessionID, harness, nativeSessionID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadKey(sessionID, harness)]
	return ok && t.NativeSessionID == nativeSessionID && nativeSessionID != "", nil
}

func (s *handoffMockStore) CommitSessionHandoff(_ context.Context, cmd domain.CommitSessionHandoffCmd) (domain.Session, []domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[cmd.SessionID]
	if !ok || sess.DeletedAt != nil {
		return domain.Session{}, nil, domain.ErrNotFound
	}
	if cmd.FromHarness != "" && sess.Harness != cmd.FromHarness {
		return domain.Session{}, nil, domain.ErrConflict
	}
	var maxSeq int64
	for _, ev := range s.events[cmd.SessionID] {
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
	}
	if sess.NativeSessionID != "" {
		k := threadKey(cmd.SessionID, sess.Harness)
		prev := s.threads[k]
		lastSeq := maxSeq
		if sess.PendingHandoffPath != "" {
			if prev.NativeSessionID == sess.NativeSessionID {
				lastSeq = prev.LastSeenSeq
			} else {
				lastSeq = 0
			}
		} else if prev.NativeSessionID == sess.NativeSessionID && prev.LastSeenSeq > lastSeq {
			lastSeq = prev.LastSeenSeq
		}
		s.threads[k] = domain.SessionHarnessThread{
			SessionID:       cmd.SessionID,
			Harness:         sess.Harness,
			NativeSessionID: sess.NativeSessionID,
			LastSeenSeq:     lastSeq,
			UpdatedAt:       time.Now().UTC(),
		}
	}

	var outEvents []domain.StreamEvent
	now := time.Now().UTC()
	if cmd.PauseQueue && !sess.QueuePaused && len(s.queue[cmd.SessionID]) > 0 {
		sess.QueuePaused = true
		for i := range s.queue[cmd.SessionID] {
			if s.queue[cmd.SessionID][i].State == domain.QueuedMessageStateQueued {
				s.queue[cmd.SessionID][i].State = domain.QueuedMessageStatePaused
			}
		}
		qRaw, _ := json.Marshal(domain.QueueEventPayload{
			Kind:        domain.StreamEventKindQueue,
			Action:      domain.QueueActionPaused,
			QueuePaused: true,
		})
		qEv := domain.StreamEvent{
			Seq:         s.nextSeqLocked(),
			SessionID:   cmd.SessionID,
			StreamID:    cmd.SessionID + ":root",
			Kind:        domain.StreamEventKindQueue,
			PayloadJSON: qRaw,
			CreatedAt:   now,
		}
		s.events[cmd.SessionID] = append(s.events[cmd.SessionID], qEv)
		outEvents = append(outEvents, qEv)
	}

	sess.Harness = cmd.ToHarness
	sess.ModelID = cmd.ToModelID
	sess.ThinkingLevel = cmd.ToThinkingLevel
	sess.ServiceTier = cmd.ToServiceTier
	sess.PermissionMode = cmd.ToPermissionMode
	sess.NativeSessionID = cmd.ToNativeID
	sess.PendingHandoffPath = cmd.PendingHandoffPath
	sess.Status = domain.SessionStatusIdle
	sess.SandboxRestartRequired = false
	sess.UpdatedAt = now
	s.sessions[cmd.SessionID] = sess

	payload := cmd.EventPayload
	payload.Kind = domain.StreamEventKindHandoff
	hRaw, _ := json.Marshal(payload)
	hEv := domain.StreamEvent{
		Seq:         s.nextSeqLocked(),
		SessionID:   cmd.SessionID,
		StreamID:    cmd.SessionID + ":root",
		Kind:        domain.StreamEventKindHandoff,
		PayloadJSON: hRaw,
		CreatedAt:   now,
	}
	s.events[cmd.SessionID] = append(s.events[cmd.SessionID], hEv)
	outEvents = append(outEvents, hEv)

	sessCopy := sess
	sRaw, _ := json.Marshal(domain.SessionEventPayload{
		Kind:    domain.StreamEventKindSession,
		Action:  domain.SessionMutationUpdated,
		Session: &sessCopy,
	})
	sEv := domain.StreamEvent{
		Seq:         s.nextSeqLocked(),
		SessionID:   cmd.SessionID,
		StreamID:    cmd.SessionID + ":root",
		Kind:        domain.StreamEventKindSession,
		PayloadJSON: sRaw,
		CreatedAt:   now,
	}
	s.events[cmd.SessionID] = append(s.events[cmd.SessionID], sEv)
	outEvents = append(outEvents, sEv)
	return sess, outEvents, nil
}

func (s *handoffMockStore) ClearPendingHandoff(_ context.Context, sessionID, expectedPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if ok && sess.PendingHandoffPath == expectedPath {
		sess.PendingHandoffPath = ""
		s.sessions[sessionID] = sess
	}
	return nil
}

func (s *handoffMockStore) ResetStaleDeltaHandoff(_ context.Context, sessionID, harness, newPendingHandoffPath string) (domain.Session, domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.DeletedAt != nil {
		return domain.Session{}, domain.StreamEvent{}, domain.ErrNotFound
	}
	delete(s.threads, threadKey(sessionID, harness))
	sess.NativeSessionID = ""
	sess.PendingHandoffPath = newPendingHandoffPath
	sess.UpdatedAt = time.Now().UTC()
	s.sessions[sessionID] = sess

	sessCopy := sess
	raw, _ := json.Marshal(domain.SessionEventPayload{
		Kind:    domain.StreamEventKindSession,
		Action:  domain.SessionMutationUpdated,
		Session: &sessCopy,
	})
	ev := domain.StreamEvent{
		Seq:         s.nextSeqLocked(),
		SessionID:   sessionID,
		StreamID:    sessionID + ":root",
		Kind:        domain.StreamEventKindSession,
		PayloadJSON: raw,
		CreatedAt:   sess.UpdatedAt,
	}
	s.events[sessionID] = append(s.events[sessionID], ev)
	return sess, ev, nil
}

func (s *handoffMockStore) ReadHandoffSourceEvents(_ context.Context, sessionID string, afterSeq int64) ([]domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sessionID]; !ok {
		return nil, domain.ErrNotFound
	}
	rootID := sessionID + ":root"
	var out []domain.StreamEvent
	for _, ev := range s.events[sessionID] {
		if ev.StreamID != rootID || ev.Seq <= afterSeq {
			continue
		}
		if domain.HasSecretMarkerJSON(ev.PayloadJSON) {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

func (s *handoffMockStore) ReadLatestSessionPlan(_ context.Context, sessionID string) (*domain.PlanEventPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rootID := sessionID + ":root"
	evs := s.events[sessionID]
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if ev.StreamID != rootID || ev.Kind != domain.StreamEventKindPlan {
			continue
		}
		var p domain.PlanEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) == nil && len(p.Entries) > 0 {
			return &p, nil
		}
	}
	return nil, nil
}

type handoffMockWorkspace struct {
	*mockWorkspace
	handoffMu    sync.Mutex
	handoffFiles map[string][]byte
	codexViz     map[string]string // "thread/file" -> html
}

func newHandoffMockWorkspace() *handoffMockWorkspace {
	return &handoffMockWorkspace{
		mockWorkspace: &mockWorkspace{},
		handoffFiles:  make(map[string][]byte),
		codexViz:      make(map[string]string),
	}
}

func (w *handoffMockWorkspace) WriteHandoffFiles(sessionDir, handoffID string, briefContent, transcriptContent []byte) (string, string, error) {
	w.handoffMu.Lock()
	defer w.handoffMu.Unlock()
	briefRel := "handoffs/" + handoffID + "-brief.md"
	transRel := "handoffs/" + handoffID + "-transcript.md"
	w.handoffFiles[sessionDir+"\x00"+briefRel] = append([]byte(nil), briefContent...)
	w.handoffFiles[sessionDir+"\x00"+transRel] = append([]byte(nil), transcriptContent...)
	return briefRel, transRel, nil
}

func (w *handoffMockWorkspace) ReadHandoffFile(sessionDir, relPath string) ([]byte, error) {
	w.handoffMu.Lock()
	defer w.handoffMu.Unlock()
	data, ok := w.handoffFiles[sessionDir+"\x00"+relPath]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return append([]byte(nil), data...), nil
}

func (w *handoffMockWorkspace) ReadVisualizationWithAuthorizedThread(
	_ context.Context,
	sess domain.Session,
	key string,
	allowCodexThread func(threadID string) (bool, error),
) (domain.FileContent, error) {
	rest, ok := strings.CutPrefix(key, "zavod-viz:codex/")
	if !ok {
		return domain.FileContent{}, domain.ErrForbidden
	}
	threadID, _, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || threadID == "" {
		return domain.FileContent{}, domain.ErrForbidden
	}
	authorized := sess.Harness == "codex" && sess.NativeSessionID == threadID
	if !authorized && allowCodexThread != nil {
		var err error
		authorized, err = allowCodexThread(threadID)
		if err != nil {
			return domain.FileContent{}, err
		}
	}
	if !authorized {
		return domain.FileContent{}, domain.ErrForbidden
	}
	w.handoffMu.Lock()
	html, exists := w.codexViz[rest]
	w.handoffMu.Unlock()
	if !exists {
		return domain.FileContent{}, domain.ErrNotFound
	}
	return domain.FileContent{Path: key, SizeBytes: int64(len(html)), Content: html}, nil
}

type sizedMockDriver struct {
	*mockDriver
	maxTextBytes int
	checkedTexts []string
	mu           sync.Mutex
}

func (d *sizedMockDriver) CheckInputSize(text string, _ bool, _ domain.LaunchSpec, _ domain.InputMode) (func(domain.AttachmentRef) error, error) {
	d.mu.Lock()
	d.checkedTexts = append(d.checkedTexts, text)
	d.mu.Unlock()
	if d.maxTextBytes > 0 && len(text) > d.maxTextBytes {
		return nil, domain.ErrPayloadTooLarge
	}
	return nil, nil
}

func agyTestCaps() domain.Capabilities {
	return domain.Capabilities{
		Harness:               "agy",
		Availability:          domain.HarnessReady,
		SupportsThinking:      true,
		SupportsNativeResume:  true,
		DefaultModelID:        "gemini-2.5-pro",
		DefaultThinkingLevel:  "medium",
		DefaultPermissionMode: "accept-edits",
		Models: []domain.ModelInfo{
			{ID: "gemini-2.5-pro", DisplayName: "Gemini 2.5 Pro", ThinkingLevels: []string{"low", "medium", "high"}},
		},
		PermissionModes: []string{"default", "accept-edits", "auto", "plan", domain.PermissionModeZavodAutoApprove},
		PermissionModeKinds: map[string]domain.PermissionModeKind{
			"default":                             domain.PermissionModeKindManual,
			"accept-edits":                        domain.PermissionModeKindAcceptEdits,
			"auto":                                domain.PermissionModeKindAutomatic,
			"plan":                                domain.PermissionModeKindPlan,
			domain.PermissionModeZavodAutoApprove: domain.PermissionModeKindZavodAutoApprove,
		},
	}
}

func codexTestCaps() domain.Capabilities {
	return domain.Capabilities{
		Harness:               "codex",
		Availability:          domain.HarnessReady,
		SupportsThinking:      true,
		SupportsNativeResume:  true,
		DefaultModelID:        "gpt-5.4",
		DefaultThinkingLevel:  "high",
		DefaultPermissionMode: "on-request",
		Models: []domain.ModelInfo{
			{ID: "gpt-5.4", DisplayName: "GPT-5.4", ThinkingLevels: []string{"low", "medium", "high"}},
		},
		PermissionModes: []string{"read-only", "on-request", "auto", "never"},
		PermissionModeKinds: map[string]domain.PermissionModeKind{
			"read-only":  domain.PermissionModeKindReadOnly,
			"on-request": domain.PermissionModeKindWorkspaceOnRequest,
			"auto":       domain.PermissionModeKindAutomatic,
			"never":      domain.PermissionModeKindUnrestricted,
		},
	}
}

func completeMockTurn(t *testing.T, sink domain.DriverEventSink, turnID, reply string) {
	t.Helper()
	ctx := context.Background()
	msgRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: reply,
	})
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID:      turnID,
		Kind:        domain.StreamEventKindMessage,
		PayloadJSON: msgRaw,
	}); err != nil {
		t.Fatalf("OnEvent assistant: %v", err)
	}
	turnRaw, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		TurnID:      turnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: turnRaw,
	}); err != nil {
		t.Fatalf("OnEvent turn completed: %v", err)
	}
}

func TestEngineHandoffFullToDeltaRoundtripSlashEscapeAndCodexViz(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st := newHandoffMockStore("node-1", "epoch-1")
	ws := newHandoffMockWorkspace()

	var (
		agySessions   []*mockDriverSession
		codexSessions []*mockDriverSession
		agySpecs      []domain.LaunchSpec
		codexSpecs    []domain.LaunchSpec
		mu            sync.Mutex
	)

	agyDrv := &mockDriver{
		name: "agy",
		caps: agyTestCaps(),
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			mu.Lock()
			agySpecs = append(agySpecs, spec)
			mu.Unlock()
			nativeID := spec.NativeSessionID
			if nativeID == "" {
				nativeID = "agy-native-1"
			}
			ds := newMockDriverSession(100+len(agySessions), nativeID, sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			mu.Lock()
			agySessions = append(agySessions, ds)
			mu.Unlock()
			return ds, nil
		},
	}

	codexDrv := &mockDriver{
		name: "codex",
		caps: codexTestCaps(),
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			mu.Lock()
			codexSpecs = append(codexSpecs, spec)
			mu.Unlock()
			nativeID := spec.NativeSessionID
			if nativeID == "" {
				nativeID = "codex-native-1"
			}
			ds := newMockDriverSession(200+len(codexSessions), nativeID, sink)
			if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
				return nil, err
			}
			mu.Lock()
			codexSessions = append(codexSessions, ds)
			mu.Unlock()
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		Drivers:   map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	// Verify NodeIdentity advertises SupportsSessionHandoff.
	nodeInfo, err := eng.NodeIdentity(ctx)
	if err != nil || !nodeInfo.SupportsSessionHandoff {
		t.Fatalf("NodeIdentity SupportsSessionHandoff = (%v, %v), want true", nodeInfo.SupportsSessionHandoff, err)
	}

	// Create session on agy in strict "plan" mode.
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:      "create-1",
		Title:          "Cross-agent task",
		Harness:        "agy",
		ModelID:        "gemini-2.5-pro",
		ThinkingLevel:  "medium",
		PermissionMode: "plan",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	// Turn 1 on agy including a leading slash command in user text.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "in-1",
		SessionID: sid,
		Mode:      domain.InputModeSend,
		Text:      "/review please inspect auth.go\n  /plan check edge cases",
	}); err != nil {
		t.Fatalf("SubmitInput turn 1: %v", err)
	}
	snap1, _ := st.ReadSessionSnapshot(ctx, sid)
	var turn1ID string
	for _, ev := range snap1.Events {
		if ev.Kind == domain.StreamEventKindMessage && ev.TurnID != "" {
			turn1ID = ev.TurnID
		}
	}
	completeMockTurn(t, agySessions[0].sink, turn1ID, "Found issue in auth.go.\n/commit ready after fix.")

	// Full handoff agy -> codex (omitting permissionMode -> must map plan -> read-only, non-escalating!).
	resFull, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{
		SessionID: sid,
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("HandoffSession agy->codex: %v", err)
	}
	if resFull.Strategy != domain.HandoffStrategyFull {
		t.Fatalf("strategy = %q, want full", resFull.Strategy)
	}
	if resFull.Session.Harness != "codex" || resFull.Session.PermissionMode != "read-only" {
		t.Fatalf("unexpected session after handoff: harness=%q perm=%q", resFull.Session.Harness, resFull.Session.PermissionMode)
	}
	if resFull.IncludedMessages != 2 || resFull.OmittedMessages != 0 {
		t.Fatalf("counts = (%d, %d), want (2, 0)", resFull.IncludedMessages, resFull.OmittedMessages)
	}
	if !strings.HasPrefix(resFull.TranscriptPath, "handoffs/") {
		t.Fatalf("unexpected transcriptPath: %q", resFull.TranscriptPath)
	}
	if agySessions[0].closeCalls.Load() != 1 {
		t.Fatalf("expected old agy process to be closed before handoff completed, got %d", agySessions[0].closeCalls.Load())
	}
	snapAfterFull, _ := st.ReadSessionSnapshot(ctx, sid)
	var handoffPayload domain.HandoffEventPayload
	foundHandoff := false
	for _, ev := range snapAfterFull.Events {
		if ev.Kind == domain.StreamEventKindHandoff {
			if err := json.Unmarshal(ev.PayloadJSON, &handoffPayload); err != nil {
				t.Fatalf("unmarshal handoff event: %v", err)
			}
			foundHandoff = true
		}
	}
	if !foundHandoff ||
		handoffPayload.FromHarness != "agy" || handoffPayload.ToHarness != "codex" ||
		handoffPayload.FromModelID != "gemini-2.5-pro" || handoffPayload.FromThinkingLevel != "medium" ||
		handoffPayload.ToModelID != "gpt-5.4" || handoffPayload.ToThinkingLevel != "high" {
		t.Fatalf("unexpected handoff event payload: found=%v payload=%+v", foundHandoff, handoffPayload)
	}

	// Send Turn 2 on codex: driver receives brief + user text with U+2060 slash escaping,
	// while persisted user event contains ONLY clean user text!
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "in-2",
		SessionID: sid,
		Mode:      domain.InputModeSend,
		Text:      "Fix auth.go now",
	}); err != nil {
		t.Fatalf("SubmitInput turn 2 on codex: %v", err)
	}
	if len(codexSessions) != 1 || len(codexSessions[0].sentInputs) != 1 {
		t.Fatalf("expected 1 codex sent input, got sessions=%d", len(codexSessions))
	}
	sentToCodex := codexSessions[0].sentInputs[0]
	if !strings.Contains(sentToCodex, "# ZAVOD Session Handoff") {
		t.Fatalf("codex input missing handoff brief:\n%s", sentToCodex)
	}
	if !strings.Contains(sentToCodex, "/\u2060review please inspect auth.go") {
		t.Fatalf("codex brief missing U+2060 slash escape for /review:\n%s", sentToCodex)
	}
	if !strings.Contains(sentToCodex, "  /\u2060plan check edge cases") {
		t.Fatalf("codex brief missing U+2060 slash escape for indented /plan:\n%s", sentToCodex)
	}
	if !strings.Contains(sentToCodex, "/\u2060commit ready after fix.") {
		t.Fatalf("codex brief missing U+2060 slash escape for assistant /commit:\n%s", sentToCodex)
	}
	if !strings.HasSuffix(sentToCodex, "\n\n---\n\nUser message:\nFix auth.go now") {
		t.Fatalf("codex input missing clean user message suffix:\n%s", sentToCodex)
	}

	// Persisted user message in stream_events must NOT contain brief wrapper.
	snap2, _ := st.ReadSessionSnapshot(ctx, sid)
	var turn2ID, persistedTurn2Text string
	for _, ev := range snap2.Events {
		if ev.Kind == domain.StreamEventKindMessage {
			var p domain.MessageEventPayload
			_ = json.Unmarshal(ev.PayloadJSON, &p)
			if p.CommandID == "in-2" {
				turn2ID = ev.TurnID
				persistedTurn2Text = p.Text
			}
		}
	}
	if persistedTurn2Text != "Fix auth.go now" {
		t.Fatalf("persisted user text = %q, want clean 'Fix auth.go now'", persistedTurn2Text)
	}
	if afterDeliver, _ := st.GetSession(ctx, sid); afterDeliver.PendingHandoffPath != "" {
		t.Fatalf("pending_handoff_path not cleared after Delivered: %q", afterDeliver.PendingHandoffPath)
	}

	// Register a Codex visualization under codex-native-1 and complete Turn 2.
	ws.handoffMu.Lock()
	ws.codexViz["codex-native-1/report.html"] = "<html><body>codex viz</body></html>"
	ws.handoffMu.Unlock()
	completeMockTurn(t, codexSessions[0].sink, turn2ID, "Fixed auth.go and ran tests.")

	// Delta handoff back codex -> agy!
	resDelta, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{
		SessionID: sid,
		Harness:   "agy",
	})
	if err != nil {
		t.Fatalf("HandoffSession codex->agy: %v", err)
	}
	if resDelta.Strategy != domain.HandoffStrategyDelta {
		t.Fatalf("strategy = %q, want delta", resDelta.Strategy)
	}
	if resDelta.Session.NativeSessionID != "agy-native-1" {
		t.Fatalf("delta handoff did not restore agy-native-1: %q", resDelta.Session.NativeSessionID)
	}
	if resDelta.Session.PermissionMode != "plan" {
		t.Fatalf("codex read-only should map back to agy plan, got %q", resDelta.Session.PermissionMode)
	}

	// Historical Codex visualization MUST remain readable after switching back to agy!
	viz, err := eng.ReadFile(ctx, sid, "zavod-viz:codex/codex-native-1/report.html")
	if err != nil {
		t.Fatalf("historical Codex visualization ReadFile failed after switching to agy: %v", err)
	}
	if !strings.Contains(viz.Content, "codex viz") {
		t.Fatalf("unexpected viz content: %q", viz.Content)
	}
	// An unrelated Codex thread must still be forbidden.
	if _, err := eng.ReadFile(ctx, sid, "zavod-viz:codex/foreign-thread/report.html"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign codex viz err = %v, want ErrForbidden", err)
	}

	// Turn 3 on agy resumes agy-native-1 and delivers ONLY delta turns (Turn 2, not Turn 1)!
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "in-3",
		SessionID: sid,
		Mode:      domain.InputModeSend,
		Text:      "Summarize next steps",
	}); err != nil {
		t.Fatalf("SubmitInput turn 3 on agy: %v", err)
	}
	if len(agySpecs) < 2 || agySpecs[1].NativeSessionID != "agy-native-1" {
		t.Fatalf("expected second agy launch to resume agy-native-1, got %+v", agySpecs)
	}
	sentToAgy := agySessions[1].sentInputs[0]
	if !strings.Contains(sentToAgy, "Fixed auth.go and ran tests.") {
		t.Fatalf("delta brief missing Turn 2 codex reply:\n%s", sentToAgy)
	}
	if strings.Contains(sentToAgy, "Found issue in auth.go.") {
		t.Fatalf("delta brief should not duplicate Turn 1 already seen by agy:\n%s", sentToAgy)
	}
}

func TestEngineHandoffWaitsForRetiredProcessAndRejectsUnconfirmedExit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("waits until old driver Close completes before committing", func(t *testing.T) {
		t.Parallel()
		st := newHandoffMockStore("node-1", "epoch-1")
		ws := newHandoffMockWorkspace()

		closeStarted := make(chan struct{})
		allowClose := make(chan struct{})
		var closeCompleted atomic.Bool

		agyDrv := &mockDriver{
			name: "agy",
			caps: agyTestCaps(),
			onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				ds := newMockDriverSession(301, "agy-1", sink)
				ds.closeHook = func(context.Context) error {
					close(closeStarted)
					<-allowClose
					closeCompleted.Store(true)
					return nil
				}
				if err := onSpawned(domain.RuntimeLease{PID: 301, PGID: 301}); err != nil {
					return nil, err
				}
				return ds, nil
			},
		}
		codexDrv := &mockDriver{name: "codex", caps: codexTestCaps()}

		eng, _ := engine.New(engine.Config{
			Store: st, Workspace: ws,
			Drivers: map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
		})
		_ = eng.Start(ctx)
		defer func() { _ = eng.Shutdown(ctx) }()

		created, _ := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "c1", Harness: "agy"})
		_, _ = eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "i1", SessionID: created.Session.ID, Mode: domain.InputModeSend, Text: "running"})

		doneCh := make(chan error, 1)
		go func() {
			_, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{SessionID: created.Session.ID, Harness: "codex"})
			doneCh <- err
		}()

		<-closeStarted
		select {
		case err := <-doneCh:
			t.Fatalf("HandoffSession returned early before old process exited: %v", err)
		case <-time.After(60 * time.Millisecond):
		}

		// Session in store must STILL be on agy until Close finishes.
		midSess, _ := st.GetSession(ctx, created.Session.ID)
		if midSess.Harness != "agy" {
			t.Fatalf("harness switched prematurely to %q before old process exited", midSess.Harness)
		}

		close(allowClose)
		if err := <-doneCh; err != nil {
			t.Fatalf("HandoffSession failed: %v", err)
		}
		if !closeCompleted.Load() {
			t.Fatalf("expected closeCompleted=true before HandoffSession returned")
		}
		finalSess, _ := st.GetSession(ctx, created.Session.ID)
		if finalSess.Harness != "codex" {
			t.Fatalf("final harness = %q, want codex", finalSess.Harness)
		}
	})

	t.Run("unconfirmedExit returns ErrConflict without switching harness", func(t *testing.T) {
		t.Parallel()
		st := newHandoffMockStore("node-1", "epoch-1")
		ws := newHandoffMockWorkspace()

		agyDrv := &mockDriver{
			name: "agy",
			caps: agyTestCaps(),
			onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				ds := newMockDriverSession(302, "agy-2", sink)
				ds.closeHook = func(context.Context) error {
					return domain.ErrCloseFailed
				}
				if err := onSpawned(domain.RuntimeLease{PID: 302, PGID: 302}); err != nil {
					return nil, err
				}
				return ds, nil
			},
		}
		codexDrv := &mockDriver{name: "codex", caps: codexTestCaps()}

		eng, _ := engine.New(engine.Config{
			Store: st, Workspace: ws,
			Drivers: map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
		})
		_ = eng.Start(ctx)
		defer func() { _ = eng.Shutdown(ctx) }()

		created, _ := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "c2", Harness: "agy"})
		_, _ = eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "i2", SessionID: created.Session.ID, Mode: domain.InputModeSend, Text: "running"})

		_, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{SessionID: created.Session.ID, Harness: "codex"})
		if !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("HandoffSession with unconfirmedExit err = %v, want ErrConflict", err)
		}
		after, _ := st.GetSession(ctx, created.Session.ID)
		if after.Harness != "agy" {
			t.Fatalf("harness mutated to %q despite unconfirmedExit", after.Harness)
		}
	})
}

func TestEngineHandoffBriefSizeCheckDeliveryClearingAndQueueInjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("direct SubmitInput checks combined brief size and preserves path on NotSent, clears on Uncertain", func(t *testing.T) {
		t.Parallel()
		st := newHandoffMockStore("node-1", "epoch-1")
		ws := newHandoffMockWorkspace()

		var agyDS *mockDriverSession
		agyDrv := &mockDriver{
			name: "agy",
			caps: agyTestCaps(),
			onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				agyDS = newMockDriverSession(401, "agy-1", sink)
				_ = onSpawned(domain.RuntimeLease{PID: 401, PGID: 401})
				return agyDS, nil
			},
		}

		var codexOutcomes []domain.DeliveryState
		var codexSent []string
		codexBase := &mockDriver{
			name: "codex",
			caps: codexTestCaps(),
			onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				ds := newMockDriverSession(402, "codex-1", sink)
				ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
					codexSent = append(codexSent, input.Text)
					state := codexOutcomes[0]
					codexOutcomes = codexOutcomes[1:]
					return domain.DeliveryOutcome{State: state}
				}
				_ = onSpawned(domain.RuntimeLease{PID: 402, PGID: 402})
				return ds, nil
			},
		}
		codexDrv := &sizedMockDriver{mockDriver: codexBase, maxTextBytes: 1200}

		eng, _ := engine.New(engine.Config{
			Store: st, Workspace: ws,
			Drivers: map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
		})
		_ = eng.Start(ctx)
		defer func() { _ = eng.Shutdown(ctx) }()

		created, _ := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "c1", Harness: "agy"})
		sid := created.Session.ID
		_, _ = eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "i1", SessionID: sid, Mode: domain.InputModeSend, Text: "initial context message"})
		snap, _ := st.ReadSessionSnapshot(ctx, sid)
		completeMockTurn(t, agyDS.sink, snap.Events[len(snap.Events)-2].TurnID, "done")

		if _, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{SessionID: sid, Harness: "codex"}); err != nil {
			t.Fatalf("HandoffSession: %v", err)
		}

		// Oversized combined (brief + user message) must fail CheckInputSize BEFORE delivery!
		_, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "i-too-big",
			SessionID: sid,
			Mode:      domain.InputModeSend,
			Text:      strings.Repeat("x", 900),
		})
		if !errors.Is(err, domain.ErrPayloadTooLarge) {
			t.Fatalf("expected ErrPayloadTooLarge when brief+text exceeds limit, got %v", err)
		}
		if len(codexDrv.checkedTexts) == 0 || !strings.Contains(codexDrv.checkedTexts[0], "# ZAVOD Session Handoff") {
			t.Fatalf("CheckInputSize did not receive brief-prefixed text: %+v", codexDrv.checkedTexts)
		}

		// DeliveryStateNotSent preserves pending_handoff_path; DeliveryStateUncertain clears it.
		codexOutcomes = []domain.DeliveryState{domain.DeliveryStateNotSent, domain.DeliveryStateUncertain}
		res1, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "i-notsent", SessionID: sid, Mode: domain.InputModeSend, Text: "try 1"})
		if err != nil || res1.DeliveryState != domain.DeliveryStateNotSent {
			t.Fatalf("res1 = (%+v, %v), want NotSent", res1, err)
		}
		sAfterNotSent, _ := st.GetSession(ctx, sid)
		if sAfterNotSent.PendingHandoffPath == "" {
			t.Fatalf("pending_handoff_path was cleared on NotSent; retries would lose context")
		}

		res2, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "i-uncertain", SessionID: sid, Mode: domain.InputModeSend, Text: "try 2"})
		if err != nil || res2.DeliveryState != domain.DeliveryStateUncertain {
			t.Fatalf("res2 = (%+v, %v), want Uncertain", res2, err)
		}
		sAfterUncertain, _ := st.GetSession(ctx, sid)
		if sAfterUncertain.PendingHandoffPath != "" {
			t.Fatalf("pending_handoff_path was NOT cleared on Uncertain: %q", sAfterUncertain.PendingHandoffPath)
		}
		if len(codexSent) != 2 || !strings.Contains(codexSent[1], "# ZAVOD Session Handoff") {
			t.Fatalf("second attempt after NotSent did not receive brief: %+v", codexSent)
		}
	})

	t.Run("queued dispatch injects brief before CheckInputSize and delivers it", func(t *testing.T) {
		t.Parallel()
		st := newHandoffMockStore("node-1", "epoch-1")
		ws := newHandoffMockWorkspace()

		var agyDS *mockDriverSession
		agyDrv := &mockDriver{
			name: "agy",
			caps: agyTestCaps(),
			onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				agyDS = newMockDriverSession(501, "agy-q", sink)
				_ = onSpawned(domain.RuntimeLease{PID: 501, PGID: 501})
				return agyDS, nil
			},
		}

		deliveredCh := make(chan string, 1)
		codexBase := &mockDriver{
			name: "codex",
			caps: codexTestCaps(),
			onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
				ds := newMockDriverSession(502, "codex-q", sink)
				ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
					deliveredCh <- input.Text
					return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
				}
				_ = onSpawned(domain.RuntimeLease{PID: 502, PGID: 502})
				return ds, nil
			},
		}
		codexDrv := &sizedMockDriver{mockDriver: codexBase, maxTextBytes: 4096}

		eng, _ := engine.New(engine.Config{
			Store: st, Workspace: ws,
			Drivers: map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
		})
		_ = eng.Start(ctx)
		defer func() { _ = eng.Shutdown(ctx) }()

		created, _ := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "cq1", Harness: "agy"})
		sid := created.Session.ID
		_, _ = eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "iq1", SessionID: sid, Mode: domain.InputModeSend, Text: "turn 1 on agy"})
		// Enqueue a follow-up while turn 1 is still running.
		_, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "iq2", SessionID: sid, Mode: domain.InputModeQueue, Text: "queued follow-up"})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}

		// Hand off with PauseQueue=true, then resume queue so queue.go dispatches on codex.
		res, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{SessionID: sid, Harness: "codex", PauseQueue: true})
		if err != nil {
			t.Fatalf("HandoffSession: %v", err)
		}
		if !res.Session.QueuePaused {
			t.Fatalf("expected queuePaused=true after handoff with PauseQueue=true")
		}
		if err := eng.ResumeQueue(ctx, sid); err != nil {
			t.Fatalf("ResumeQueue: %v", err)
		}

		select {
		case gotText := <-deliveredCh:
			if !strings.Contains(gotText, "# ZAVOD Session Handoff") || !strings.HasSuffix(gotText, "queued follow-up") {
				t.Fatalf("queued dispatch missing handoff brief or message:\n%s", gotText)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for queued delivery on codex")
		}

		codexDrv.mu.Lock()
		checked := append([]string(nil), codexDrv.checkedTexts...)
		codexDrv.mu.Unlock()
		if len(checked) == 0 || !strings.Contains(checked[0], "# ZAVOD Session Handoff") {
			t.Fatalf("queue CheckInputSize did not include handoff brief: %+v", checked)
		}
	})
}

func TestEngineHandoffStaleDeltaFallbackToFullBrief(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st := newHandoffMockStore("node-1", "epoch-1")
	ws := newHandoffMockWorkspace()

	var (
		agyLaunches int
		agySent     []string
		agyDS1      *mockDriverSession
		codexDS1    *mockDriverSession
	)
	agyDrv := &mockDriver{
		name: "agy",
		caps: agyTestCaps(),
		onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			agyLaunches++
			// Simulate the saved agy native thread being deleted on disk when delta-resuming.
			if agyLaunches == 2 && spec.NativeSessionID == "agy-stale-1" {
				return nil, domain.ErrNativeSessionNotFound
			}
			nativeID := spec.NativeSessionID
			if nativeID == "" {
				nativeID = fmt.Sprintf("agy-stale-%d", agyLaunches)
			}
			ds := newMockDriverSession(600+agyLaunches, nativeID, sink)
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				agySent = append(agySent, input.Text)
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			_ = onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()})
			if agyLaunches == 1 {
				agyDS1 = ds
			}
			return ds, nil
		},
	}
	codexDrv := &mockDriver{
		name: "codex",
		caps: codexTestCaps(),
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			codexDS1 = newMockDriverSession(701, "codex-1", sink)
			_ = onSpawned(domain.RuntimeLease{PID: 701, PGID: 701})
			return codexDS1, nil
		},
	}

	eng, _ := engine.New(engine.Config{
		Store: st, Workspace: ws,
		Drivers: map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
	})
	_ = eng.Start(ctx)
	defer func() { _ = eng.Shutdown(ctx) }()

	created, _ := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "c1", Harness: "agy"})
	sid := created.Session.ID

	// Turn 1 on agy.
	_, _ = eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "t1", SessionID: sid, Mode: domain.InputModeSend, Text: "VERY_FIRST_AGY_INSTRUCTION"})
	snap1, _ := st.ReadSessionSnapshot(ctx, sid)
	completeMockTurn(t, agyDS1.sink, snap1.Events[len(snap1.Events)-2].TurnID, "agy turn 1 reply")

	// Switch agy -> codex and run Turn 2.
	if _, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{SessionID: sid, Harness: "codex"}); err != nil {
		t.Fatalf("handoff agy->codex: %v", err)
	}
	_, _ = eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "t2", SessionID: sid, Mode: domain.InputModeSend, Text: "codex task"})
	snap2, _ := st.ReadSessionSnapshot(ctx, sid)
	var t2ID string
	for _, ev := range snap2.Events {
		if ev.Kind == domain.StreamEventKindMessage {
			var p domain.MessageEventPayload
			_ = json.Unmarshal(ev.PayloadJSON, &p)
			if p.CommandID == "t2" {
				t2ID = ev.TurnID
			}
		}
	}
	completeMockTurn(t, codexDS1.sink, t2ID, "codex reply")

	// Switch codex -> agy (delta).
	resDelta, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{SessionID: sid, Harness: "agy"})
	if err != nil || resDelta.Strategy != domain.HandoffStrategyDelta {
		t.Fatalf("handoff codex->agy = (%+v, %v), want delta", resDelta, err)
	}

	// Turn 3 on agy triggers ErrNativeSessionNotFound on agy-stale-1 -> must fallback
	// to a fresh full brief containing VERY_FIRST_AGY_INSTRUCTION and start a fresh native thread!
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: "t3", SessionID: sid, Mode: domain.InputModeSend, Text: "continue work"}); err != nil {
		t.Fatalf("SubmitInput with stale delta fallback failed: %v", err)
	}
	if agyLaunches != 3 {
		t.Fatalf("agyLaunches = %d, want 3 (initial + stale fail + fresh fallback)", agyLaunches)
	}
	fallbackSent := agySent[len(agySent)-1]
	if !strings.Contains(fallbackSent, "**Strategy**: `full`") || !strings.Contains(fallbackSent, "VERY_FIRST_AGY_INSTRUCTION") {
		t.Fatalf("stale delta fallback did not compile fresh full brief:\n%s", fallbackSent)
	}
	if strings.Contains(fallbackSent, "### User\ncontinue work") {
		t.Fatalf("fallback brief must not duplicate current turn message inside history:\n%s", fallbackSent)
	}
}

func TestEngineHandoffPauseQueueAllowsImmediateDirectSendWithBrief(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st := newHandoffMockStore("node-1", "epoch-1")
	ws := newHandoffMockWorkspace()

	var agyDS *mockDriverSession
	agyDrv := &mockDriver{
		name: "agy",
		caps: agyTestCaps(),
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			agyDS = newMockDriverSession(801, "agy-pq", sink)
			_ = onSpawned(domain.RuntimeLease{PID: 801, PGID: 801})
			return agyDS, nil
		},
	}

	var codexMu sync.Mutex
	var codexSent []string
	codexDrv := &mockDriver{
		name: "codex",
		caps: codexTestCaps(),
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(802, "codex-pq", sink)
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				codexMu.Lock()
				codexSent = append(codexSent, input.Text)
				codexMu.Unlock()
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			_ = onSpawned(domain.RuntimeLease{PID: 802, PGID: 802})
			return ds, nil
		},
	}

	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		Drivers:   map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "c-pq", Harness: "agy"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	// Start turn 1 on agy, enqueue a message written for agy, then finish turn 1 while queue is paused
	// via Stop/enqueue or directly enqueue during turn 1 and hand off with PauseQueue=true.
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "i-pq-1", SessionID: sid, Mode: domain.InputModeSend, Text: "initial agy turn",
	}); err != nil {
		t.Fatalf("SubmitInput turn 1: %v", err)
	}
	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "i-pq-queued", SessionID: sid, Mode: domain.InputModeQueue, Text: "old queued message for agy",
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	res, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{
		SessionID:  sid,
		Harness:    "codex",
		PauseQueue: true,
	})
	if err != nil {
		t.Fatalf("HandoffSession: %v", err)
	}
	if !res.Session.QueuePaused {
		t.Fatalf("expected queuePaused=true when handoff pauses non-empty queue")
	}

	// Immediately send a fresh direct message on codex: old queued message must NOT
	// race ahead, steal turnActive or pending_handoff_path, or trigger session_busy.
	sendRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "i-pq-direct",
		SessionID: sid,
		Mode:      domain.InputModeSend,
		Text:      "fresh message for codex",
	})
	if err != nil {
		t.Fatalf("SubmitInput direct after handoff failed: %v", err)
	}
	if sendRes.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("deliveryState = %q, want delivered", sendRes.DeliveryState)
	}

	codexMu.Lock()
	sent := append([]string(nil), codexSent...)
	codexMu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("expected exactly 1 delivery on codex, got %d: %+v", len(sent), sent)
	}
	if !strings.Contains(sent[0], "# ZAVOD Session Handoff") || !strings.HasSuffix(sent[0], "fresh message for codex") {
		t.Fatalf("direct send did not receive handoff brief + fresh message:\n%s", sent[0])
	}
	if strings.Contains(sent[0], "old queued message for agy") {
		t.Fatalf("old queued message raced ahead of direct send:\n%s", sent[0])
	}

	after, err := st.GetSession(ctx, sid)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if after.PendingHandoffPath != "" {
		t.Fatalf("pending_handoff_path not cleared after direct send: %q", after.PendingHandoffPath)
	}
	if !after.QueuePaused {
		t.Fatalf("queue should remain paused while old queued message is still pending")
	}
}

type handoffIntakeMockStore struct {
	*handoffMockStore
	pending  []domain.PendingIntake
	accepted map[string]domain.AcceptedInput
}

func (s *handoffIntakeMockStore) GetIntakeReceipt(context.Context, domain.IntakeAddress) (domain.IntakeReceipt, string, error) {
	return domain.IntakeReceipt{}, "", domain.ErrNotFound
}

func (s *handoffIntakeMockStore) AttachProjectCommand(ctx context.Context, sid string, p domain.ProjectRef, prep bool, _ *domain.IntakeIdentity) (domain.ProjectRef, domain.StreamEvent, error) {
	return s.AttachProject(ctx, sid, p, prep)
}

func (s *handoffIntakeMockStore) DetachProjectCommand(ctx context.Context, sid, name string, prep bool, _ *domain.IntakeIdentity) (domain.StreamEvent, error) {
	return s.DetachProject(ctx, sid, name, prep)
}

func (s *handoffIntakeMockStore) DeleteSessionCommand(ctx context.Context, sid string, _ *domain.IntakeIdentity) (domain.DeleteResult, error) {
	return s.DeleteSession(ctx, sid)
}

func (s *handoffIntakeMockStore) UpdateQueuedMessageCommand(ctx context.Context, sid, id string, v int64, text string, _ *domain.IntakeIdentity) (domain.QueuedMessage, domain.StreamEvent, error) {
	return s.UpdateQueuedMessageVersion(ctx, sid, id, v, text)
}

func (s *handoffIntakeMockStore) DeleteQueuedMessageCommand(ctx context.Context, sid, id string, v int64, _ *domain.IntakeIdentity) (domain.StreamEvent, error) {
	return s.DeleteQueuedMessageVersion(ctx, sid, id, v)
}

func (s *handoffIntakeMockStore) RevokeLaunchCommand(ctx context.Context, sid string, dialogs []string, pause bool, _ *domain.IntakeIdentity) ([]domain.StreamEvent, error) {
	return s.RevokeLaunch(ctx, sid, dialogs, pause)
}

func (s *handoffIntakeMockStore) BeginIntakeUpload(context.Context, domain.IntakeIdentity, string, string) error {
	return nil
}

func (s *handoffIntakeMockStore) CompleteStandaloneIntake(context.Context, domain.IntakeAddress, domain.IntakeState, string) error {
	return nil
}

func (s *handoffIntakeMockStore) MarkIntakeWritePossible(context.Context, domain.IntakeAddress) (bool, error) {
	return true, nil
}

func (s *handoffIntakeMockStore) PendingIntakeWork(context.Context) ([]domain.PendingIntake, error) {
	return append([]domain.PendingIntake(nil), s.pending...), nil
}

func (s *handoffIntakeMockStore) GetAcceptedInput(_ context.Context, _ string, attemptID string) (domain.AcceptedInput, error) {
	in, ok := s.accepted[attemptID]
	if !ok {
		return domain.AcceptedInput{}, domain.ErrNotFound
	}
	return in, nil
}

func (s *handoffIntakeMockStore) GetUnwrittenQueuedLease(context.Context, string) (*domain.QueuedDispatchLease, error) {
	return nil, nil
}

func (s *handoffIntakeMockStore) PauseRestoredIntakeQueues(context.Context) error {
	return nil
}

func (s *handoffIntakeMockStore) ListRunnableIntakeQueues(context.Context) ([]string, error) {
	return nil, nil
}

func TestEngineRecoverIntakeInputInjectsAndClearsPendingHandoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st := &handoffIntakeMockStore{
		handoffMockStore: newHandoffMockStore("node-1", "epoch-1"),
		accepted:         make(map[string]domain.AcceptedInput),
	}
	ws := newHandoffMockWorkspace()

	var agyDS *mockDriverSession
	agyDrv := &mockDriver{
		name: "agy",
		caps: agyTestCaps(),
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			agyDS = newMockDriverSession(901, "agy-rec", sink)
			_ = onSpawned(domain.RuntimeLease{PID: 901, PGID: 901})
			return agyDS, nil
		},
	}

	deliveredCh := make(chan string, 1)
	codexDrv := &mockDriver{
		name: "codex",
		caps: codexTestCaps(),
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			ds := newMockDriverSession(902, "codex-rec", sink)
			ds.sendHook = func(_ context.Context, input domain.TurnInput, _ domain.DeliveryGuard) domain.DeliveryOutcome {
				deliveredCh <- input.Text
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			_ = onSpawned(domain.RuntimeLease{PID: 902, PGID: 902})
			return ds, nil
		},
	}

	// Phase 1: run one turn on agy, commit handoff to codex (leaving pending_handoff_path set),
	// then shut down before any user message is delivered on codex.
	eng1, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		Drivers:   map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
	})
	if err != nil {
		t.Fatalf("engine.New 1: %v", err)
	}
	if err := eng1.Start(ctx); err != nil {
		t.Fatalf("eng1.Start: %v", err)
	}

	created, err := eng1.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "c-rec", Harness: "agy"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID
	if _, err := eng1.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "i-rec-1", SessionID: sid, Mode: domain.InputModeSend, Text: "RECOVER_CONTEXT_ORIGIN",
	}); err != nil {
		t.Fatalf("SubmitInput turn 1: %v", err)
	}
	snap1, _ := st.ReadSessionSnapshot(ctx, sid)
	completeMockTurn(t, agyDS.sink, snap1.Events[len(snap1.Events)-2].TurnID, "origin completed")

	if _, err := eng1.HandoffSession(ctx, domain.HandoffSessionCmd{SessionID: sid, Harness: "codex"}); err != nil {
		t.Fatalf("HandoffSession: %v", err)
	}
	beforeCrash, _ := st.GetSession(ctx, sid)
	if beforeCrash.PendingHandoffPath == "" {
		t.Fatalf("expected non-empty PendingHandoffPath before simulated crash")
	}
	if err := eng1.Shutdown(ctx); err != nil {
		t.Fatalf("eng1.Shutdown: %v", err)
	}

	// Simulate an accepted direct-send intake that crashed before writing to the codex driver.
	attemptID := "att-recover-handoff"
	turnID := "turn-recover-handoff"
	st.mu.Lock()
	st.attempts[attemptID] = domain.DeliveryAttempt{
		AttemptID:  attemptID,
		SessionID:  sid,
		SourceKind: domain.DeliverySourceInput,
		SourceID:   "cmd-recover-handoff",
		State:      domain.DeliveryStateDispatching,
		CreatedAt:  time.Now().UTC(),
	}
	st.mu.Unlock()
	st.pending = []domain.PendingIntake{
		{
			Address: domain.IntakeAddress{
				NodeID:    "node-1",
				NodeEpoch: "epoch-1",
				CommandID: "cmd-recover-handoff",
			},
			Operation:     domain.IntakeInput,
			SessionID:     sid,
			AttemptID:     attemptID,
			TargetCurrent: true,
			WritePossible: false,
		},
	}
	st.accepted[attemptID] = domain.AcceptedInput{
		TurnID: turnID,
		Text:   "recovered prompt after crash",
	}

	// Phase 2: fresh engine starts and runs recoverIntakeInput.
	eng2, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		Drivers:   map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
	})
	if err != nil {
		t.Fatalf("engine.New 2: %v", err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatalf("eng2.Start: %v", err)
	}
	defer func() { _ = eng2.Shutdown(ctx) }()

	select {
	case gotText := <-deliveredCh:
		if !strings.Contains(gotText, "# ZAVOD Session Handoff") || !strings.Contains(gotText, "RECOVER_CONTEXT_ORIGIN") {
			t.Fatalf("recovered intake did not inject handoff brief:\n%s", gotText)
		}
		if !strings.HasSuffix(gotText, "\n\n---\n\nUser message:\nrecovered prompt after crash") {
			t.Fatalf("recovered intake missing user prompt suffix:\n%s", gotText)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for recovered intake delivery")
	}

	// Wait briefly for post-SendInput FinishDelivery + ClearPendingHandoff to commit.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sessAfter, _ := st.GetSession(ctx, sid)
		if sessAfter.PendingHandoffPath == "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	sessAfter, _ := st.GetSession(ctx, sid)
	t.Fatalf("pending_handoff_path was not cleared after recovered intake delivery: %q", sessAfter.PendingHandoffPath)
}

type hookCapsDriver struct {
	*mockDriver
	onCaps func(context.Context)
}

func (d *hookCapsDriver) Capabilities(ctx context.Context) (domain.Capabilities, error) {
	if d.onCaps != nil {
		d.onCaps(ctx)
	}
	return d.mockDriver.Capabilities(ctx)
}

func TestEngineHandoffRechecksPendingDeliveryBeforeRetiringProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st := newHandoffMockStore("node-1", "epoch-1")
	ws := newHandoffMockWorkspace()

	var agyDS *mockDriverSession
	agyDrv := &mockDriver{
		name: "agy",
		caps: agyTestCaps(),
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			agyDS = newMockDriverSession(951, "agy-toctou", sink)
			_ = onSpawned(domain.RuntimeLease{PID: 951, PGID: 951})
			return agyDS, nil
		},
	}

	var sid string
	codexDrv := &hookCapsDriver{
		mockDriver: &mockDriver{name: "codex", caps: codexTestCaps()},
		onCaps: func(context.Context) {
			// Simulate a concurrent SubmitInput inserting a dispatching attempt
			// while HandoffSession is awaiting targetDriver.Capabilities(ctx).
			st.mu.Lock()
			st.attempts["att-racing"] = domain.DeliveryAttempt{
				AttemptID:  "att-racing",
				SessionID:  sid,
				SourceKind: domain.DeliverySourceInput,
				SourceID:   "cmd-racing",
				State:      domain.DeliveryStateDispatching,
				CreatedAt:  time.Now().UTC(),
			}
			st.mu.Unlock()
		},
	}

	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		Drivers:   map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "c-toctou", Harness: "agy"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid = created.Session.ID

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "i-toctou-1", SessionID: sid, Mode: domain.InputModeSend, Text: "keep alive",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	snap, _ := st.ReadSessionSnapshot(ctx, sid)
	completeMockTurn(t, agyDS.sink, snap.Events[len(snap.Events)-2].TurnID, "done")

	_, err = eng.HandoffSession(ctx, domain.HandoffSessionCmd{SessionID: sid, Harness: "codex"})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("HandoffSession err = %v, want ErrConflict", err)
	}
	if agyDS.closeCalls.Load() != 0 {
		t.Fatalf("live agy process was retired (%d close calls) despite racing pending delivery", agyDS.closeCalls.Load())
	}
	after, _ := st.GetSession(ctx, sid)
	if after.Harness != "agy" {
		t.Fatalf("harness mutated to %q despite ErrConflict", after.Harness)
	}
}

func TestEngineUpdateQueuedMessageChecksPendingHandoffBriefSize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st := newHandoffMockStore("node-1", "epoch-1")
	ws := newHandoffMockWorkspace()

	var agyDS *mockDriverSession
	agyDrv := &mockDriver{
		name: "agy",
		caps: agyTestCaps(),
		onStart: func(_ context.Context, _ domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
			agyDS = newMockDriverSession(961, "agy-qsize", sink)
			_ = onSpawned(domain.RuntimeLease{PID: 961, PGID: 961})
			return agyDS, nil
		},
	}
	codexDrv := &sizedMockDriver{
		mockDriver:   &mockDriver{name: "codex", caps: codexTestCaps()},
		maxTextBytes: 1200,
	}

	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		Drivers:   map[string]domain.HarnessDriver{"agy": agyDrv, "codex": codexDrv},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "c-qs", Harness: "agy"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "i-qs-1", SessionID: sid, Mode: domain.InputModeSend, Text: "context for handoff brief",
	}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	qRes, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "i-qs-q", SessionID: sid, Mode: domain.InputModeQueue, Text: "short queued item",
	})
	if err != nil || qRes.QueuedMessage == nil {
		t.Fatalf("enqueue = (%+v, %v)", qRes, err)
	}
	if _, err := eng.HandoffSession(ctx, domain.HandoffSessionCmd{
		SessionID:  sid,
		Harness:    "codex",
		PauseQueue: true,
	}); err != nil {
		t.Fatalf("HandoffSession: %v", err)
	}

	// 900 bytes alone fits under 1200, but combined with the pending handoff brief it exceeds 1200.
	_, err = eng.UpdateQueuedMessage(ctx, sid, qRes.QueuedMessage.ID, strings.Repeat("z", 900))
	if !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("UpdateQueuedMessage err = %v, want ErrPayloadTooLarge", err)
	}
	codexDrv.mu.Lock()
	checked := append([]string(nil), codexDrv.checkedTexts...)
	codexDrv.mu.Unlock()
	if len(checked) == 0 || !strings.Contains(checked[0], "# ZAVOD Session Handoff") {
		t.Fatalf("UpdateQueuedMessage did not include pending handoff brief in CheckInputSize: %+v", checked)
	}
}

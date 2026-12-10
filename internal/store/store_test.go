package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func openTestStore(t *testing.T, opts ...Option) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "zavod.sqlite")
	s, err := OpenSeeded(context.Background(), dbPath, opts...)
	if err != nil {
		t.Fatalf("OpenSeeded(%q): %v", dbPath, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close(): %v", err)
		}
	})
	return s
}

func TestRecoverEmptySessionStatusAndPreserveItWhenRecordingNativeID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	const sessionID = "legacy-empty-status"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, Title: "Legacy session", Harness: "codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writer.ExecContext(ctx, "UPDATE sessions SET status = '', queue_paused = 1 WHERE id = ?", sessionID); err != nil {
		t.Fatal(err)
	}
	if count, err := st.MarkInflightUncertain(ctx); err != nil || count != 1 {
		t.Fatalf("recovered %d rows: %v", count, err)
	}
	updated, event, err := st.RecordOpenedNativeSession(ctx, sessionID, "", "native")
	if err != nil || updated.Status != domain.SessionStatusInterrupted || !updated.QueuePaused || updated.NativeSessionID != "native" {
		t.Fatalf("record native ID should preserve recovered state: %+v, %v", updated, err)
	}
	var payload domain.SessionEventPayload
	if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil || payload.Session == nil || payload.Session.Status != updated.Status {
		t.Fatalf("session event does not describe the recovered status: %s, %v", event.PayloadJSON, err)
	}
	if count, err := st.MarkInflightUncertain(ctx); err != nil || count != 0 {
		t.Fatalf("repeated recovery changed %d rows: %v", count, err)
	}
}

func TestRecoveryInterruptsOrphanedChildOfIdleSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	const sessionID = "legacy-idle"
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID, CommandID: "legacy-create", BodyHash: "legacy-hash", Title: "Legacy session", Harness: "codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID: "legacy-child", SessionID: sessionID, Role: domain.StreamRoleSubagent,
		ParentStreamID: "root", ParentToolCallID: "spawn-legacy",
	}); err != nil {
		t.Fatal(err)
	}

	if count, err := st.MarkInflightUncertain(ctx); err != nil || count != 1 {
		t.Fatalf("recovered %d rows: %v", count, err)
	}
	if count, err := st.MarkInflightUncertain(ctx); err != nil || count != 0 {
		t.Fatalf("repeated recovery changed %d rows: %v", count, err)
	}
	snapshot, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Session.Status != domain.SessionStatusIdle {
		t.Fatalf("idle session changed to %s", snapshot.Session.Status)
	}
	var finished time.Time
	for _, stream := range snapshot.Streams {
		switch stream.ID {
		case rootStreamID(sessionID):
			if stream.Status != domain.StreamStatusRunning || stream.FinishedAt != nil {
				t.Fatalf("recovery changed the root stream: %+v", stream)
			}
		case "legacy-child":
			if stream.Status != domain.StreamStatusInterrupted || stream.FinishedAt == nil {
				t.Fatalf("orphaned child not finalized: %+v", stream)
			}
			finished = *stream.FinishedAt
		}
	}
	var finalizations int
	for _, event := range snapshot.Events {
		if event.StreamID != "legacy-child" {
			continue
		}
		if event.Kind == domain.StreamEventKindTurn {
			t.Fatalf("recovery created a turn without a native start: %+v", event)
		}
		if event.Kind != domain.StreamEventKindStream {
			continue
		}
		var payload domain.StreamLifecycleEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Stream.Status != domain.StreamStatusInterrupted {
			continue
		}
		finalizations++
		if finished.IsZero() || payload.Stream.FinishedAt == nil || !finished.Equal(*payload.Stream.FinishedAt) {
			t.Fatalf("finalization event disagrees with child row: %+v", payload.Stream)
		}
	}
	if finalizations != 1 {
		t.Fatalf("want one child finalization, got %d", finalizations)
	}
}

func TestOpenPragmasAndNodeMeta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "zavod.sqlite")
	s, err := Open(ctx, dbPath, WithNodeID("node-local-1"), WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatalf("Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close(): %v", err)
		}
	})

	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	if meta.NodeID != "node-local-1" || meta.NodeEpoch != "epoch-1" {
		t.Fatalf("unexpected node meta: %+v", meta)
	}

	var journalMode string
	if err := s.writer.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected journal_mode=wal, got %q", journalMode)
	}

	var fk int
	if err := s.writer.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", fk)
	}

	var busyTimeout int
	if err := s.writer.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("expected busy_timeout=5000, got %d", busyTimeout)
	}

	var syncMode int
	if err := s.writer.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode); err != nil {
		t.Fatalf("PRAGMA synchronous: %v", err)
	}
	if syncMode != 1 { // NORMAL = 1
		t.Fatalf("expected synchronous=1 (NORMAL), got %d", syncMode)
	}
}

func TestCreateSessionIdempotencyRootStreamAndProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	cmd := domain.CreateSessionCmd{
		CommandID:      "cmd-create-1",
		BodyHash:       "hash-create-1",
		SessionID:      "sess-1",
		Title:          "Pilot Task",
		Harness:        "pi",
		WorkspaceDir:   "/tmp/sess-1",
		ModelID:        "sonnet",
		ThinkingLevel:  "high",
		PermissionMode: "default",
		Projects: []domain.ProjectRef{
			{
				Name:            "zavod-next",
				CanonicalPath:   "/repos/zavod-next",
				Kind:            domain.ProjectKindRepo,
				AgentKitTaskRef: "TASK-1",
			},
		},
	}

	res1, err := s.CreateSession(ctx, cmd)
	if err != nil {
		t.Fatalf("CreateSession #1: %v", err)
	}
	if !res1.Created || res1.Event == nil || res1.Session.ID != "sess-1" {
		t.Fatalf("unexpected CreateSession #1 result: %+v", res1)
	}
	if res1.Event.StreamID != "sess-1:root" {
		t.Fatalf("expected root stream id sess-1:root, got %q", res1.Event.StreamID)
	}

	// Idempotent replay with same CommandID + BodyHash (even with different SessionID).
	replayCmd := cmd
	replayCmd.SessionID = "sess-other"
	res2, err := s.CreateSession(ctx, replayCmd)
	if err != nil {
		t.Fatalf("CreateSession replay: %v", err)
	}
	if res2.Created || res2.Event != nil || res2.Session.ID != "sess-1" {
		t.Fatalf("unexpected replay result: %+v", res2)
	}

	// Conflict with same CommandID + different BodyHash.
	conflictCmd := cmd
	conflictCmd.BodyHash = "hash-different"
	if _, err := s.CreateSession(ctx, conflictCmd); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on body_hash mismatch, got %v", err)
	}

	// Snapshot must include root stream, initial event, and initial project.
	snap, err := s.ReadSessionSnapshot(ctx, "sess-1")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if len(snap.Streams) != 1 || snap.Streams[0].ID != "sess-1:root" || snap.Streams[0].Role != domain.StreamRoleRoot {
		t.Fatalf("unexpected streams in snapshot: %+v", snap.Streams)
	}
	if len(snap.Events) != 1 || snap.Events[0].Seq != res1.Event.Seq {
		t.Fatalf("unexpected events in snapshot: %+v", snap.Events)
	}
	if len(snap.Projects) != 1 || snap.Projects[0].Name != "zavod-next" {
		t.Fatalf("unexpected projects in snapshot: %+v", snap.Projects)
	}
	if snap.Seq != res1.Event.Seq {
		t.Fatalf("expected snapshot seq=%d, got %d", res1.Event.Seq, snap.Seq)
	}
}

func TestDeleteSessionCascadesAllDependentTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	// Create session A (to be deleted) and session B (must survive untouched).
	for _, id := range []string{"sess-a", "sess-b"} {
		_, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			CommandID: "cmd-create-" + id,
			BodyHash:  "hash-" + id,
			SessionID: id,
			Title:     "Session " + id,
			Harness:   "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession %s: %v", id, err)
		}

		res, err := s.ReserveLaunch(ctx, id)
		if err != nil {
			t.Fatalf("ReserveLaunch %s: %v", id, err)
		}
		valid, err := s.RecordRuntimeLease(ctx, res, domain.RuntimeLease{
			SessionID:       id,
			LaunchAttemptID: res.LaunchAttemptID,
			PID:             1234,
			PGID:            1234,
			ProcessIdentity: "start-time-" + id,
		})
		if err != nil || !valid {
			t.Fatalf("RecordRuntimeLease %s: valid=%v err=%v", id, valid, err)
		}

		if _, _, err := s.AttachProject(ctx, id, domain.ProjectRef{
			Name:          "proj-" + id,
			CanonicalPath: "/repos/" + id,
			Kind:          domain.ProjectKindRepo,
		}, false); err != nil {
			t.Fatalf("AttachProject %s: %v", id, err)
		}

		if _, err := s.UpsertStream(ctx, domain.Stream{
			ID:             id + ":sub-1",
			SessionID:      id,
			ParentStreamID: id + ":root",
			Role:           domain.StreamRoleSubagent,
			Title:          "Subagent",
			Harness:        "codex",
			Status:         domain.StreamStatusRunning,
		}); err != nil {
			t.Fatalf("UpsertStream %s: %v", id, err)
		}

		if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
			{
				StreamID:    "root",
				TurnID:      "turn-1",
				Kind:        domain.StreamEventKindThinking,
				PayloadJSON: json.RawMessage(`{"kind":"thinking","text":"hmm"}`),
			},
		}); err != nil {
			t.Fatalf("AppendEvents %s: %v", id, err)
		}

		if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
			CommandID: "cmd-enq-" + id,
			BodyHash:  "hash-enq-" + id,
			SessionID: id,
			Text:      "queued " + id,
		}); err != nil {
			t.Fatalf("EnqueueMessage %s: %v", id, err)
		}

		if _, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
			CommandID: "cmd-inp-" + id,
			BodyHash:  "hash-inp-" + id,
			SessionID: id,
			StreamID:  "",
			TurnID:    "turn-1",
			Mode:      domain.InputModeSend,
			Text:      "direct " + id,
		}); err != nil {
			t.Fatalf("BeginDirectInput %s: %v", id, err)
		}

		if _, err := s.OpenDialog(ctx, domain.Dialog{
			RequestID:   "dlg-" + id,
			SessionID:   id,
			StreamID:    "root",
			Kind:        "confirm",
			SchemaJSON:  json.RawMessage(`{}`),
			PayloadJSON: json.RawMessage(`{"prompt":"ok?"}`),
		}); err != nil {
			t.Fatalf("OpenDialog %s: %v", id, err)
		}
	}

	shellBefore, err := s.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatalf("ListShellSnapshot before delete: %v", err)
	}
	if len(shellBefore.Items) != 2 {
		t.Fatalf("expected 2 sessions before delete, got %d", len(shellBefore.Items))
	}

	delRes, err := s.DeleteSession(ctx, "sess-a")
	if err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if !delRes.Deleted || delRes.SessionID != "sess-a" || delRes.Seq <= shellBefore.Seq {
		t.Fatalf("unexpected DeleteResult: %+v (before seq=%d)", delRes, shellBefore.Seq)
	}

	// Verify 0 rows for sess-a across all cascaded dependent tables,
	// while runtime_leases is preserved until explicit ClearRuntimeLease.
	tables := []struct {
		table string
		col   string
	}{
		{"sessions", "id"},
		{"session_projects", "session_id"},
		{"streams", "session_id"},
		{"stream_events", "session_id"},
		{"queued_messages", "session_id"},
		{"dialogs", "session_id"},
		{"delivery_attempts", "session_id"},
		{"command_receipts", "session_id"},
	}
	for _, tc := range tables {
		var count int
		q := "SELECT COUNT(*) FROM " + tc.table + " WHERE " + tc.col + " = ?"
		if err := s.readers.QueryRowContext(ctx, q, "sess-a").Scan(&count); err != nil {
			t.Fatalf("count %s for sess-a: %v", tc.table, err)
		}
		if count != 0 {
			t.Fatalf("expected 0 rows in %s for deleted sess-a, got %d", tc.table, count)
		}

		var countB int
		if err := s.readers.QueryRowContext(ctx, q, "sess-b").Scan(&countB); err != nil {
			t.Fatalf("count %s for sess-b: %v", tc.table, err)
		}
		if countB == 0 {
			t.Fatalf("expected surviving rows in %s for sess-b, got 0", tc.table)
		}
	}

	// runtime_leases must survive DeleteSession until explicit ClearRuntimeLease.
	leasesAfterDelete, err := s.ListStaleLeases(ctx)
	if err != nil {
		t.Fatalf("ListStaleLeases after delete: %v", err)
	}
	if len(leasesAfterDelete) != 2 {
		t.Fatalf("expected both runtime leases to survive DeleteSession until ClearRuntimeLease, got %+v", leasesAfterDelete)
	}
	var foundLeaseA bool
	for _, l := range leasesAfterDelete {
		if l.SessionID == "sess-a" {
			foundLeaseA = true
			if l.ProcessIdentity != "start-time-sess-a" {
				t.Fatalf("expected preserved ProcessIdentity for sess-a, got %+v", l)
			}
		}
	}
	if !foundLeaseA {
		t.Fatalf("expected sess-a lease to survive DeleteSession, got %+v", leasesAfterDelete)
	}

	if err := s.ClearRuntimeLease(ctx, "sess-a", 0); err != nil {
		t.Fatalf("ClearRuntimeLease(sess-a) after delete: %v", err)
	}
	leasesAfterClear, err := s.ListStaleLeases(ctx)
	if err != nil {
		t.Fatalf("ListStaleLeases after clear: %v", err)
	}
	if len(leasesAfterClear) != 1 || leasesAfterClear[0].SessionID != "sess-b" || leasesAfterClear[0].ProcessIdentity != "start-time-sess-b" {
		t.Fatalf("expected only sess-b lease after ClearRuntimeLease(sess-a), got %+v", leasesAfterClear)
	}

	shellAfter, err := s.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatalf("ListShellSnapshot after delete: %v", err)
	}
	if len(shellAfter.Items) != 1 || shellAfter.Items[0].ID != "sess-b" || shellAfter.Seq < delRes.Seq {
		t.Fatalf("unexpected shell snapshot after delete: %+v", shellAfter)
	}

	if _, err := s.DeleteSession(ctx, "sess-a"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting already-deleted session, got %v", err)
	}
}

func TestPatchRuntimeProjectsEventsAndMarkInflightUncertain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	_, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-1",
		Title:     "Original",
		Harness:   "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_, err = s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-idle",
		Title:     "Idle",
		Harness:   "pi",
	})
	if err != nil {
		t.Fatalf("CreateSession idle: %v", err)
	}

	newTitle := "Renamed"
	archived := true
	patched, patchEv, err := s.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sess-1",
		Title:     &newTitle,
		Archived:  &archived,
	})
	if err != nil {
		t.Fatalf("PatchSession: %v", err)
	}
	if patched.Title != "Renamed" || patched.ArchivedAt == nil || patchEv.Kind != domain.StreamEventKindSession {
		t.Fatalf("unexpected patch result: sess=%+v ev=%+v", patched, patchEv)
	}

	nativeID := "native-xyz"
	updated, rtEv, err := s.UpdateSessionRuntime(ctx, "sess-1", domain.SessionStatusRunning, &nativeID)
	if err != nil {
		t.Fatalf("UpdateSessionRuntime: %v", err)
	}
	if updated.Status != domain.SessionStatusRunning || updated.NativeSessionID != "native-xyz" || rtEv.Seq <= patchEv.Seq {
		t.Fatalf("unexpected runtime update: sess=%+v ev=%+v", updated, rtEv)
	}

	// Active lease -> AttachProject/DetachProject sets sandboxRestartRequired=true.
	res, err := s.ReserveLaunch(ctx, "sess-1")
	if err != nil {
		t.Fatalf("ReserveLaunch: %v", err)
	}
	if valid, err := s.RecordRuntimeLease(ctx, res, domain.RuntimeLease{
		SessionID:       "sess-1",
		LaunchAttemptID: res.LaunchAttemptID,
		PID:             9001,
		PGID:            9001,
	}); err != nil || !valid {
		t.Fatalf("RecordRuntimeLease: valid=%v err=%v", valid, err)
	}

	_, attEv, err := s.AttachProject(ctx, "sess-1", domain.ProjectRef{
		Name:          "repo-a",
		CanonicalPath: "/tmp/repo-a",
		Kind:          domain.ProjectKindRepo,
	}, false)
	if err != nil {
		t.Fatalf("AttachProject: %v", err)
	}
	if attEv.Kind != domain.StreamEventKindSession {
		t.Fatalf("expected session event on attach, got %+v", attEv)
	}
	gotSess, err := s.GetSession(ctx, "sess-1")
	if err != nil || !gotSess.SandboxRestartRequired {
		t.Fatalf("expected SandboxRestartRequired=true after attach with live lease: sess=%+v err=%v", gotSess, err)
	}

	projs, err := s.ListProjects(ctx, "sess-1")
	if err != nil || len(projs) != 1 || projs[0].Name != "repo-a" {
		t.Fatalf("unexpected projects: %+v err=%v", projs, err)
	}

	if _, err := s.DetachProject(ctx, "sess-1", "repo-a", false); err != nil {
		t.Fatalf("DetachProject: %v", err)
	}
	projs, err = s.ListProjects(ctx, "sess-1")
	if err != nil || len(projs) != 0 {
		t.Fatalf("expected 0 projects after detach, got %+v err=%v", projs, err)
	}

	// AppendEvents + ReadEventsAfter pagination.
	appended, err := s.AppendEvents(ctx, "sess-1", []domain.NewStreamEvent{
		{StreamID: "", TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: json.RawMessage(`{"kind":"thinking","text":"1"}`)},
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: json.RawMessage(`{"kind":"thinking","text":"2"}`)},
		{StreamID: "sess-1:root", TurnID: "t1", Kind: domain.StreamEventKindThinking, PayloadJSON: json.RawMessage(`{"kind":"thinking","text":"3"}`)},
	})
	if err != nil || len(appended) != 3 {
		t.Fatalf("AppendEvents: len=%d err=%v", len(appended), err)
	}
	for _, ev := range appended {
		if ev.StreamID != "sess-1:root" {
			t.Fatalf("expected normalized root stream id, got %q", ev.StreamID)
		}
	}

	page1, hasMore, err := s.ReadEventsAfter(ctx, "sess-1", appended[0].Seq-1, 2)
	if err != nil || len(page1) != 2 || !hasMore {
		t.Fatalf("ReadEventsAfter page1: len=%d hasMore=%v err=%v", len(page1), hasMore, err)
	}
	page2, hasMore, err := s.ReadEventsAfter(ctx, "sess-1", page1[1].Seq, 2)
	if err != nil || len(page2) != 1 || hasMore {
		t.Fatalf("ReadEventsAfter page2: len=%d hasMore=%v err=%v", len(page2), hasMore, err)
	}

	// Direct input + queue dispatching + dialog answering -> MarkInflightUncertain.
	directLease, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "direct-1",
		BodyHash:  "dh-1",
		SessionID: "sess-1",
		Mode:      domain.InputModeSend,
		TurnID:    "direct-turn",
		Text:      "hello",
	})
	if err != nil || directLease.Replayed {
		t.Fatalf("BeginDirectInput: %+v err=%v", directLease, err)
	}
	// Replay direct input returns saved receipt.
	directReplay, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "direct-1",
		BodyHash:  "dh-1",
		SessionID: "sess-1",
		Mode:      domain.InputModeSend,
		Text:      "hello",
	})
	if err != nil || !directReplay.Replayed || directReplay.Event != nil {
		t.Fatalf("BeginDirectInput replay: %+v err=%v", directReplay, err)
	}

	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "q-1",
		BodyHash:  "qh-1",
		SessionID: "sess-1",
		Text:      "queued msg",
	}); err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	queuedLease, err := s.ClaimNextQueuedForDispatch(ctx, "sess-1")
	if err != nil || queuedLease == nil {
		t.Fatalf("ClaimNextQueuedForDispatch: %v", err)
	}

	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID: "dlg-inflight",
		SessionID: "sess-1",
		Kind:      "confirm",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}
	if _, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
		CommandID:  "ans-1",
		BodyHash:   "ah-1",
		SessionID:  "sess-1",
		RequestID:  "dlg-inflight",
		AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
	}); err != nil {
		t.Fatalf("BeginDialogAnswer: %v", err)
	}

	affected, err := s.MarkInflightUncertain(ctx)
	if err != nil {
		t.Fatalf("MarkInflightUncertain: %v", err)
	}
	// 3 delivery_attempts (direct, queue, dialog) + 1 queued_message + 1 dialog + 1 running session = 6
	if affected != 6 {
		t.Fatalf("expected 6 affected rows from MarkInflightUncertain, got %d", affected)
	}

	snap, err := s.ReadSessionSnapshot(ctx, "sess-1")
	if err != nil {
		t.Fatalf("ReadSessionSnapshot: %v", err)
	}
	if snap.Session.Status != domain.SessionStatusInterrupted || !snap.Session.HasUncertain {
		t.Fatalf("expected interrupted + HasUncertain=true, got %+v", snap.Session)
	}
	if len(snap.Queue) != 1 || snap.Queue[0].State != domain.QueuedMessageStateUncertain {
		t.Fatalf("expected queued message uncertain, got %+v", snap.Queue)
	}
	if len(snap.Dialogs) != 1 || snap.Dialogs[0].State != domain.DialogStateUncertain {
		t.Fatalf("expected dialog uncertain, got %+v", snap.Dialogs)
	}

	wantTurns := map[string]string{
		directLease.Attempt.AttemptID: "direct-turn",
		queuedLease.AttemptID:         queuedLease.TurnID,
	}
	for _, event := range snap.Events {
		if event.Kind != domain.StreamEventKindTurn {
			continue
		}
		var payload domain.TurnEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		want, found := wantTurns[payload.DeliveryAttemptID]
		if !found {
			continue
		}
		if event.TurnID != want || payload.DeliveryState != domain.DeliveryStateUncertain || payload.ErrorCode != "process_restarted" {
			t.Fatalf("recovered turn %q: %+v", event.TurnID, payload)
		}
		delete(wantTurns, payload.DeliveryAttemptID)
	}
	if len(wantTurns) != 0 {
		t.Fatalf("snapshot lacks delivery events for %v", wantTurns)
	}

	idleSess, err := s.GetSession(ctx, "sess-idle")
	if err != nil || idleSess.Status != domain.SessionStatusIdle {
		t.Fatalf("expected idle session untouched, got %+v err=%v", idleSess, err)
	}

	// LookupReceipt direct verification: miss, hit, conflict.
	missingRec, err := s.LookupReceipt(ctx, "unknown-cmd", opSubmitInput, "sess-1", "dh-1")
	if err != nil || missingRec != nil {
		t.Fatalf("expected nil receipt for miss, got %+v err=%v", missingRec, err)
	}
	hitRec, err := s.LookupReceipt(ctx, "direct-1", opSubmitInput, "sess-1", "dh-1")
	if err != nil || hitRec == nil || hitRec.CommandID != "direct-1" {
		t.Fatalf("expected hit receipt, got %+v err=%v", hitRec, err)
	}
	if _, err := s.LookupReceipt(ctx, "direct-1", opSubmitInput, "sess-1", "wrong-hash"); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonIdempotencyKeyConflict {
		t.Fatalf("expected ErrConflict(idempotency_key_conflict) from LookupReceipt, got %v (reason=%q)", err, domain.ConflictReasonOf(err))
	}
	if _, err := s.LookupInputReplay(ctx, domain.SubmitInputCmd{
		CommandID: "direct-1", SessionID: "sess-1", Mode: domain.InputModeSend, Text: "other",
	}, "wrong-hash"); !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonIdempotencyKeyConflict {
		t.Fatalf("expected ErrConflict(idempotency_key_conflict) from LookupInputReplay, got %v (reason=%q)", err, domain.ConflictReasonOf(err))
	}

	// FinishDelivery for direct input attempt writes and returns a single turn StreamEvent.
	if evs, err := s.FinishDelivery(ctx, directLease.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil || len(evs) != 1 || evs[0].Kind != domain.StreamEventKindTurn {
		t.Fatalf("FinishDelivery direct input: evs=%+v err=%v", evs, err)
	}
}

func TestCanReplaceMissingNativeSessionOnlyWithKnownEmptyHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		origin  bool
		attempt domain.DeliveryState
		legacy  bool
		want    bool
	}{
		{name: "unknown_old_thread"},
		{name: "unknown_old_thread_with_not_sent", attempt: domain.DeliveryStateNotSent},
		{name: "legacy_history_with_not_sent", attempt: domain.DeliveryStateNotSent, legacy: true},
		{name: "new_thread_without_attempt", origin: true, want: true},
		{name: "new_thread_with_not_sent", origin: true, attempt: domain.DeliveryStateNotSent, want: true},
		{name: "new_thread_with_uncertain", origin: true, attempt: domain.DeliveryStateUncertain},
		{name: "new_thread_with_delivered", origin: true, attempt: domain.DeliveryStateDelivered},
		{name: "new_thread_dispatching", origin: true, attempt: domain.DeliveryStateDispatching},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := openTestStore(t)
			const sessionID = "known-empty"
			if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sessionID, Harness: "codex"}); err != nil {
				t.Fatal(err)
			}
			native := "old-native"
			var err error
			if tc.origin {
				_, _, err = s.RecordOpenedNativeSession(ctx, sessionID, domain.SessionStatusIdle, native)
			} else {
				_, _, err = s.UpdateSessionRuntime(ctx, sessionID, domain.SessionStatusIdle, &native)
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				_, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
					StreamID: "root", TurnID: "older-turn", Kind: domain.StreamEventKindMessage,
					PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","text":"old history"}`),
				}})
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.attempt != "" {
				lease, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
					SessionID: sessionID, Mode: domain.InputModeSend, Text: "input",
				})
				if err != nil {
					t.Fatal(err)
				}
				if tc.attempt != domain.DeliveryStateDispatching {
					if _, err := s.FinishDelivery(ctx, lease.Attempt.AttemptID, tc.attempt, ""); err != nil {
						t.Fatal(err)
					}
				}
			}
			assertReplacing := func(pending string, want bool) {
				t.Helper()
				if allowed, err := s.CanReplaceMissingNativeSession(ctx, sessionID, pending); err != nil || allowed != want {
					t.Fatalf("replace missing native (%q) = %t, %v; want %t", pending, allowed, err, want)
				}
			}
			assertReplacing("", tc.want)
			if tc.want {
				if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
					SessionID: sessionID, MessageID: "queued", CommandID: "enqueue", Text: "queued",
				}); err != nil {
					t.Fatal(err)
				}
				queued, err := s.ClaimNextQueuedForDispatch(ctx, sessionID)
				if err != nil || queued == nil {
					t.Fatalf("claim queue: %+v %v", queued, err)
				}
				assertReplacing("", false)
				assertReplacing(queued.AttemptID, true)
			}
		})
	}
}

func TestCanReplaceMissingNativeSessionAllowsPreWriteIntakeDirectInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const sessionID = "intake-empty"
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sessionID, Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RecordOpenedNativeSession(ctx, sessionID, domain.SessionStatusIdle, "old-native"); err != nil {
		t.Fatal(err)
	}
	addr := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: "01950000-0000-7000-8000-000000000001"}
	lease, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		Intake:    &domain.IntakeIdentity{Address: addr, Operation: domain.IntakeInput, Fingerprint: "fp-1"},
		SessionID: sessionID,
		CommandID: addr.CommandID,
		Mode:      domain.InputModeSend,
		Text:      "hello",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Own pre-write dispatching attempt does not block replacing a missing empty native session.
	if allowed, err := s.CanReplaceMissingNativeSession(ctx, sessionID, lease.Attempt.AttemptID); err != nil || !allowed {
		t.Fatalf("pre-write own direct input attempt: allowed=%t err=%v, want true", allowed, err)
	}
	// Passing empty preWriteAttemptID still blocks.
	if allowed, err := s.CanReplaceMissingNativeSession(ctx, sessionID, ""); err != nil || allowed {
		t.Fatalf("empty preWriteAttemptID: allowed=%t err=%v, want false", allowed, err)
	}
	// After crossing the write-possible boundary, replacement must be blocked.
	if marked, err := s.MarkIntakeWritePossible(ctx, addr); err != nil || !marked {
		t.Fatalf("MarkIntakeWritePossible: marked=%t err=%v", marked, err)
	}
	if allowed, err := s.CanReplaceMissingNativeSession(ctx, sessionID, lease.Attempt.AttemptID); err != nil || allowed {
		t.Fatalf("post-write-possible own direct input attempt: allowed=%t err=%v, want false", allowed, err)
	}
}

func TestCanReplaceMissingNativeSessionBlockedByOtherHistoryWithPreWriteIntake(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const sessionID = "intake-with-history"
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{SessionID: sessionID, Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RecordOpenedNativeSession(ctx, sessionID, domain.SessionStatusIdle, "old-native"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindMessage,
		PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","text":"existing reply"}`),
	}}); err != nil {
		t.Fatal(err)
	}
	addr := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: "01950000-0000-7000-8000-000000000002"}
	lease, err := s.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		Intake:    &domain.IntakeIdentity{Address: addr, Operation: domain.IntakeInput, Fingerprint: "fp-2"},
		SessionID: sessionID,
		CommandID: addr.CommandID,
		Mode:      domain.InputModeSend,
		Text:      "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := s.CanReplaceMissingNativeSession(ctx, sessionID, lease.Attempt.AttemptID); err != nil || allowed {
		t.Fatalf("with other actual history: allowed=%t err=%v, want false", allowed, err)
	}
}

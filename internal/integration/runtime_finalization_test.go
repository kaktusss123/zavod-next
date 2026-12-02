package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestDriverFinalizationSettlesDialogsAndTurn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantState domain.SessionStatus
		wantTurn  domain.TurnStatus
	}{
		{"natural_exit", domain.SessionStatusError, domain.TurnStatusFailed},
		{"stop", domain.SessionStatusInterrupted, domain.TurnStatusInterrupted},
		{"close_failed_then_terminal", domain.SessionStatusInterrupted, domain.TurnStatusCompleted},
		{"close_failed_then_exit", domain.SessionStatusInterrupted, domain.TurnStatusInterrupted},
		{"shutdown", domain.SessionStatusInterrupted, domain.TurnStatusInterrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			drv := newScriptedDriver("codex")
			closeFailed := tc.name == "close_failed_then_terminal" || tc.name == "close_failed_then_exit"
			if closeFailed {
				drv.onClose = func(*scriptedSession, context.Context) error { return domain.ErrCloseFailed }
			}
			st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
			defer func() {
				_ = eng.Shutdown(ctx)
				_ = st.Close()
			}()
			id := createInputSession(t, ctx, eng)
			sub, err := eng.SubscribeSession(ctx, id, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Close()

			send := func(commandID string) (domain.SubmitInputResult, error) {
				return eng.SubmitInput(ctx, domain.SubmitInputCmd{
					SessionID: id, CommandID: commandID, Text: commandID, Mode: domain.InputModeSend,
				})
			}
			if out, err := send("first-turn"); err != nil || out.DeliveryState != domain.DeliveryStateDelivered {
				t.Fatalf("initial send = %+v, %v", out, err)
			}
			proc := drv.latestSession(id)
			active := proc.inputs()[0].TurnID
			open := func(proc *scriptedSession, requestID string) {
				t.Helper()
				if err := proc.sink.OnDialogOpen(ctx, domain.Dialog{RequestID: requestID, Kind: "confirm"}); err != nil {
					t.Fatal(err)
				}
			}
			open(proc, "pending")
			open(proc, "answered")
			if out, err := eng.RespondDialog(ctx, domain.RespondDialogCmd{
				SessionID: id, RequestID: "answered", CommandID: "answer", AnswerJSON: json.RawMessage(`{"decision":"accept"}`),
			}); err != nil || out.State != domain.DialogStateAnswered {
				t.Fatalf("answer = %+v, %v", out, err)
			}
			upsertChild := func(proc *scriptedSession, id string, status domain.StreamStatus, finishedAt *time.Time) {
				t.Helper()
				if err := proc.sink.OnStreamUpsert(ctx, domain.Stream{
					ID: id, Role: domain.StreamRoleSubagent, Status: status,
					ParentStreamID: "root", ParentToolCallID: "spawn-" + id, FinishedAt: finishedAt,
				}); err != nil {
					t.Fatal(err)
				}
			}
			finishedAt := time.Now().UTC()
			upsertChild(proc, "active-child", domain.StreamStatusRunning, nil)
			upsertChild(proc, "finished-child", domain.StreamStatusCompleted, &finishedAt)
			upsertChild(proc, "completed-turn-child", domain.StreamStatusRunning, nil)
			upsertChild(proc, "resumed-child", domain.StreamStatusCompleted, &finishedAt)
			const activeChildTurn, completedChildTurn = "active-child-turn", "completed-child-turn"
			const resumedChildTurn = "resumed-child-turn"
			emitChildTurn := func(streamID, turnID string, status domain.TurnStatus) {
				t.Helper()
				payload, err := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: status})
				if err != nil {
					t.Fatal(err)
				}
				if err := proc.sink.OnEvent(ctx, domain.NewStreamEvent{
					StreamID: streamID, TurnID: turnID, Kind: domain.StreamEventKindTurn, PayloadJSON: payload,
				}); err != nil {
					t.Fatal(err)
				}
			}
			emitChildTurn("active-child", activeChildTurn, domain.TurnStatusStarted)
			emitChildTurn("completed-turn-child", completedChildTurn, domain.TurnStatusStarted)
			emitChildTurn("completed-turn-child", completedChildTurn, domain.TurnStatusCompleted)
			emitChildTurn("resumed-child", resumedChildTurn, domain.TurnStatusStarted)

			beforeClose, err := st.ReadSessionSnapshot(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			completed := assertChildStream(t, beforeClose, "completed-turn-child", domain.StreamStatusCompleted, nil)
			terminalCompleted := assertChildLifecycleEvent(t, beforeClose, completed)
			if !slices.ContainsFunc(beforeClose.Events, func(event domain.StreamEvent) bool {
				return event.StreamID == completed.ID && event.TurnID == completedChildTurn &&
					event.Seq+1 == terminalCompleted.Seq && event.CreatedAt.Equal(*completed.FinishedAt) &&
					slices.Equal(terminalStatuses([]domain.StreamEvent{event}, completedChildTurn), []domain.TurnStatus{domain.TurnStatusCompleted})
			}) {
				t.Fatal("completed child turn and its stream transition disagree")
			}
			assertChildStream(t, beforeClose, "resumed-child", domain.StreamStatusRunning, nil)

			switch tc.name {
			case "natural_exit":
				proc.sink.OnProcessExit(ctx, proc.launchID, errors.New("process died"))
			case "shutdown":
				if err := eng.Shutdown(ctx); err != nil {
					t.Fatal(err)
				}
			default:
				if err := eng.StopSession(ctx, id); err != nil {
					t.Fatal(err)
				}
				// Stop revocation and pending dialog cancellation are already committed.
				snap, err := st.ReadSessionSnapshot(ctx, id)
				if err != nil || countDialogState(snap.Events, "pending", domain.DialogStateCancelled) != 1 {
					t.Fatalf("pending dialog not settled by Stop: %+v, %v", snap.Dialogs, err)
				}
				if closeFailed {
					waitUntil(t, time.Second, "Close failure published", func() bool {
						session, _ := st.GetSession(ctx, id)
						return session.Status == domain.SessionStatusError
					})
					snap, err := st.ReadSessionSnapshot(ctx, id)
					if err != nil || len(terminalStatuses(snap.Events, active)) != 0 {
						t.Fatalf("Close failure settled an unconfirmed turn: %v, %v", terminalStatuses(snap.Events, active), err)
					}
					if got := terminalStatuses(snap.Events, activeChildTurn); len(got) != 0 {
						t.Fatalf("Close failure settled an unconfirmed child turn: %v", got)
					}
					assertChildStream(t, snap, "active-child", domain.StreamStatusRunning, nil)
					if _, err := send("blocked-while-unconfirmed"); !errors.Is(err, domain.ErrConflict) {
						t.Fatalf("send on unconfirmed process = %v", err)
					}
					if tc.name == "close_failed_then_terminal" {
						if err := proc.completeLatestTurn(ctx, "late terminal"); err != nil {
							t.Fatal(err)
						}
					}
					proc.sink.OnProcessExit(ctx, proc.launchID, nil)
				}
			}

			waitUntil(t, time.Second, "runtime status and lease settled", func() bool {
				session, _ := st.GetSession(ctx, id)
				leases, _ := st.ListStaleLeases(ctx)
				return session.Status == tc.wantState && len(leases) == 0
			})
			proc.sink.OnProcessExit(ctx, proc.launchID, nil)
			snap, err := st.ReadSessionSnapshot(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got := terminalStatuses(snap.Events, active); len(got) != 1 || got[0] != tc.wantTurn {
				t.Fatalf("terminal events for %s = %v, want [%s]", active, got, tc.wantTurn)
			}
			child := assertChildStream(t, snap, "active-child", domain.StreamStatusInterrupted, nil)
			assertChildStream(t, snap, "finished-child", domain.StreamStatusCompleted, &finishedAt)
			assertChildStream(t, snap, "completed-turn-child", domain.StreamStatusCompleted, completed.FinishedAt)
			assertChildStream(t, snap, "resumed-child", domain.StreamStatusInterrupted, nil)
			terminalChild := assertChildLifecycleEvent(t, snap, child)
			if got := terminalStatuses(snap.Events, activeChildTurn); !slices.Equal(got, []domain.TurnStatus{domain.TurnStatusInterrupted}) {
				t.Fatalf("active child turn terminal events = %v, want [interrupted]", got)
			}
			if got := terminalStatuses(snap.Events, completedChildTurn); !slices.Equal(got, []domain.TurnStatus{domain.TurnStatusCompleted}) {
				t.Fatalf("completed child turn terminal events = %v, want [completed]", got)
			}
			if got := terminalStatuses(snap.Events, resumedChildTurn); !slices.Equal(got, []domain.TurnStatus{domain.TurnStatusInterrupted}) {
				t.Fatalf("resumed child turn terminal events = %v, want [interrupted]", got)
			}
			if got := countDialogState(snap.Events, "pending", domain.DialogStateCancelled); got != 1 {
				t.Fatalf("pending cancellation count = %d", got)
			}
			if got := countDialogState(snap.Events, "answered", domain.DialogStateCancelled); got != 0 {
				t.Fatalf("answered dialog changed on exit: %d cancellations", got)
			}
			if !slices.ContainsFunc(snap.Dialogs, func(dialog domain.Dialog) bool {
				return dialog.RequestID == "pending" && dialog.State == domain.DialogStateCancelled && dialog.ResolvedAt != nil
			}) {
				t.Fatalf("pending dialog not resolved in SQLite: %+v", snap.Dialogs)
			}

			deadline := time.After(time.Second)
			turnDelivered, childDelivered, childTurnDelivered := false, false, false
			completionDelivered, completedStreamDelivered := false, false
			var lastSeq int64
			for !turnDelivered || !childDelivered || !childTurnDelivered || !completionDelivered || !completedStreamDelivered {
				select {
				case event, ok := <-sub.Events():
					if !ok {
						t.Fatal("subscription closed before turn and child finalization")
					}
					if event.Seq <= lastSeq {
						t.Fatalf("event %d after %d", event.Seq, lastSeq)
					}
					lastSeq = event.Seq
					turnDelivered = turnDelivered || len(terminalStatuses([]domain.StreamEvent{event}, active)) == 1
					if event.StreamID == child.ID && len(terminalStatuses([]domain.StreamEvent{event}, activeChildTurn)) == 1 {
						childTurnDelivered = event.CreatedAt.Equal(*child.FinishedAt)
					}
					if event.Seq == terminalChild.Seq {
						childDelivered = slices.Equal(event.PayloadJSON, terminalChild.PayloadJSON)
					}
					if event.Seq+1 == terminalCompleted.Seq && event.StreamID == completed.ID && event.TurnID == completedChildTurn {
						completionDelivered = slices.Equal(terminalStatuses([]domain.StreamEvent{event}, completedChildTurn), []domain.TurnStatus{domain.TurnStatusCompleted})
					}
					if event.Seq == terminalCompleted.Seq {
						completedStreamDelivered = slices.Equal(event.PayloadJSON, terminalCompleted.PayloadJSON)
					}
				case <-deadline:
					t.Fatal("turn or child finalization persisted without live delivery")
				}
			}
			if tc.name == "shutdown" {
				return
			}
			if _, err := send("replacement-turn"); err != nil {
				t.Fatal(err)
			}
			replacement := drv.latestSession(id)
			open(replacement, "new-pending")
			upsertChild(replacement, "active-child", domain.StreamStatusRunning, nil)
			proc.sink.OnProcessExit(ctx, proc.launchID, nil)
			upsertChild(proc, "active-child", domain.StreamStatusFailed, &finishedAt)
			if err := proc.sink.OnDialogCancel(ctx, "new-pending"); err != nil {
				t.Fatal(err)
			}
			snap, err = st.ReadSessionSnapshot(ctx, id)
			if err != nil || !slices.ContainsFunc(snap.Dialogs, func(dialog domain.Dialog) bool {
				return dialog.RequestID == "new-pending" && dialog.State == domain.DialogStatePending
			}) {
				t.Fatalf("stale launch changed replacement dialog: %+v, %v", snap.Dialogs, err)
			}
			assertChildStream(t, snap, "active-child", domain.StreamStatusRunning, nil)
		})
	}
}

func assertChildStream(t *testing.T, snap domain.SessionSnapshot, id string, status domain.StreamStatus, finishedAt *time.Time) domain.Stream {
	t.Helper()
	for _, stream := range snap.Streams {
		if stream.ID != id {
			continue
		}
		if stream.Role != domain.StreamRoleSubagent || stream.Status != status ||
			(stream.FinishedAt == nil) != (status == domain.StreamStatusRunning) ||
			(finishedAt != nil && !finishedAt.Equal(*stream.FinishedAt)) {
			t.Fatalf("child stream %s = %+v, want %s and matching finish time", id, stream, status)
		}
		return stream
	}
	t.Fatalf("missing child stream %s", id)
	return domain.Stream{}
}

func assertChildLifecycleEvent(t *testing.T, snap domain.SessionSnapshot, child domain.Stream) domain.StreamEvent {
	t.Helper()
	var terminal domain.StreamEvent
	for _, event := range snap.Events {
		if event.Kind != domain.StreamEventKindStream || event.StreamID != child.ID {
			continue
		}
		var payload domain.StreamLifecycleEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Stream.Status != child.Status {
			continue
		}
		if terminal.Seq > 0 || payload.Stream.ID != child.ID || payload.Stream.FinishedAt == nil ||
			!payload.Stream.FinishedAt.Equal(*child.FinishedAt) || payload.Stream.ParentStreamID != child.ParentStreamID ||
			payload.Stream.ParentToolCallID != child.ParentToolCallID || !payload.Stream.StartedAt.Equal(child.StartedAt) {
			t.Fatalf("duplicate or inconsistent child lifecycle event: %+v for %+v", payload.Stream, child)
		}
		terminal = event
	}
	if terminal.Seq == 0 {
		t.Fatalf("missing %s event for %s", child.Status, child.ID)
	}
	return terminal
}

func countDialogState(events []domain.StreamEvent, requestID string, state domain.DialogState) int {
	count := 0
	for _, event := range events {
		if event.Kind != domain.StreamEventKindDialog {
			continue
		}
		var payload domain.DialogEventPayload
		if json.Unmarshal(event.PayloadJSON, &payload) == nil && payload.Dialog.RequestID == requestID && payload.Dialog.State == state {
			count++
		}
	}
	return count
}

func terminalStatuses(events []domain.StreamEvent, turnID string) []domain.TurnStatus {
	var statuses []domain.TurnStatus
	for _, event := range events {
		if event.Kind != domain.StreamEventKindTurn || event.TurnID != turnID {
			continue
		}
		var payload domain.TurnEventPayload
		if json.Unmarshal(event.PayloadJSON, &payload) == nil && payload.DeliveryAttemptID == "" && payload.Status != domain.TurnStatusStarted {
			statuses = append(statuses, payload.Status)
		}
	}
	return statuses
}

func TestUncertainStartOwnsTurnUntilTerminal(t *testing.T) {
	for _, initialMode := range []domain.InputMode{domain.InputModeSend, domain.InputModeQueue} {
		t.Run(string(initialMode), func(t *testing.T) {
			ctx := context.Background()
			drv := newScriptedDriver("codex")
			received := make(chan domain.TurnInput, 3)
			drv.onSend = func(_ *scriptedSession, _ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				received <- input
				if input.Text == "first" {
					return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "rpc_timeout"}
				}
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
			defer func() {
				_ = eng.Shutdown(ctx)
				_ = st.Close()
			}()
			id := createInputSession(t, ctx, eng)
			submit := func(text string, mode domain.InputMode) (domain.SubmitInputResult, error) {
				return eng.SubmitInput(ctx, domain.SubmitInputCmd{
					SessionID: id, CommandID: text, Text: text, Mode: mode,
				})
			}
			if _, err := submit("first", initialMode); err != nil {
				t.Fatal(err)
			}
			receive := func() domain.TurnInput {
				t.Helper()
				select {
				case input := <-received:
					return input
				case <-time.After(time.Second):
					t.Fatal("driver did not receive expected input")
					return domain.TurnInput{}
				}
			}
			first := receive()
			waitUntil(t, time.Second, "first delivery uncertain in SQLite", func() bool {
				session, _ := st.GetSession(ctx, id)
				return session.HasUncertain
			})
			session, err := st.GetSession(ctx, id)
			if err != nil || session.Status != domain.SessionStatusRunning {
				t.Fatalf("uncertain active session = %+v, %v", session, err)
			}
			if _, err := submit("blocked", domain.InputModeSend); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("second direct send while start uncertain = %v", err)
			}
			queued, err := submit("next-in-queue", domain.InputModeQueue)
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.ResumeQueue(ctx, id); err != nil {
				t.Fatal(err)
			}
			item, err := st.GetQueuedMessage(ctx, id, queued.QueuedMessage.ID)
			if err != nil || item.State != domain.QueuedMessageStateQueued {
				t.Fatalf("next item changed before terminal: %+v, %v", item, err)
			}

			proc := drv.latestSession(id)
			if err := proc.emitAssistantMessageAndComplete(ctx, first.TurnID, "late completion"); err != nil {
				t.Fatal(err)
			}
			if input := receive(); input.Text != "next-in-queue" || input.TurnID == first.TurnID {
				t.Fatalf("next input after true terminal = %+v", input)
			}
			waitUntil(t, time.Second, "queued successor delivered", func() bool {
				_, err := st.GetQueuedMessage(ctx, id, item.ID)
				return errors.Is(err, domain.ErrNotFound)
			})
			if got := drv.sendCount.Load(); got != 2 {
				t.Fatalf("driver sends = %d, want original and queued successor", got)
			}
		})
	}
}

func TestProjectChangesDuringLaunchKeepSandboxRestartRequired(t *testing.T) {
	for _, point := range []engine.FailpointPoint{engine.FailpointAfterReserveLaunch, engine.FailpointAfterRecordLease} {
		t.Run(string(point), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			reached := make(chan struct{})
			release := make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			var handshake sync.Once
			fp := func(ctx context.Context, at engine.FailpointPoint, _ string) error {
				if at == point {
					handshake.Do(func() {
						close(reached)
						select {
						case <-release:
						case <-ctx.Done():
						}
					})
				}
				return nil
			}
			drv := newScriptedDriver("codex")
			st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, fp)
			defer func() {
				resume()
				_ = eng.Shutdown(ctx)
				_ = st.Close()
			}()
			id := createInputSession(t, ctx, eng)
			makeProject := func(name string) string {
				t.Helper()
				path := filepath.Join(t.TempDir(), name)
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				return path
			}
			oldRoot := makeProject("old-root")
			newRoot := makeProject("new-root")
			old, err := eng.AttachProject(ctx, id, oldRoot)
			if err != nil {
				t.Fatal(err)
			}
			send := func(commandID string) error {
				out, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
					SessionID: id, CommandID: commandID, Text: commandID, Mode: domain.InputModeSend,
				})
				if err == nil && out.DeliveryState != domain.DeliveryStateDelivered {
					t.Errorf("send %s: %+v", commandID, out)
				}
				return err
			}
			first := make(chan error, 1)
			go func() { first <- send("first") }()
			select {
			case <-reached:
			case <-ctx.Done():
				t.Fatal("launch did not reach handshake")
			}
			if err := eng.DetachProject(ctx, id, old.Name); err != nil {
				t.Fatal(err)
			}
			next, err := eng.AttachProject(ctx, id, newRoot)
			if err != nil {
				t.Fatal(err)
			}
			resume()
			if err := <-first; err != nil {
				t.Fatal(err)
			}
			proc := drv.latestSession(id)
			if len(proc.projects) != 1 || proc.projects[0].CanonicalPath != old.CanonicalPath {
				t.Fatalf("first process sandbox roots = %+v, want old root", proc.projects)
			}
			view, err := eng.InspectWorkspace(ctx, id)
			if err != nil || !view.SandboxRestartRequired {
				t.Fatalf("inspector after project change in handshake = %+v, %v", view, err)
			}
			snap, err := st.ReadSessionSnapshot(ctx, id)
			if err != nil || !snap.Session.SandboxRestartRequired || len(snap.Projects) != 1 || snap.Projects[0].CanonicalPath != next.CanonicalPath {
				t.Fatalf("persisted sandbox after handshake = %+v, projects = %+v, %v", snap.Session, snap.Projects, err)
			}

			if err := eng.StopSession(ctx, id); err != nil {
				t.Fatal(err)
			}
			if err := send("replacement"); err != nil {
				t.Fatal(err)
			}
			proc = drv.latestSession(id)
			if len(proc.projects) != 1 || proc.projects[0].CanonicalPath != next.CanonicalPath {
				t.Fatalf("replacement process sandbox roots = %+v, want new root", proc.projects)
			}
			view, err = eng.InspectWorkspace(ctx, id)
			if err != nil || view.SandboxRestartRequired {
				t.Fatalf("restarted sandbox view = %+v, %v", view, err)
			}
		})
	}
}

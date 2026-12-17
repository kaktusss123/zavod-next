package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/migrations"
)

func TestUpdateResumeExcludedFromFTS5AndPersistsOrigin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := Open(ctx, filepath.Join(t.TempDir(), "updates-fts.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sess, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Regular Session Title",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "resume-cmd-1",
		BodyHash:  "hash-resume-1",
		SessionID: sess.Session.ID,
		StreamID:  rootStreamID(sess.Session.ID),
		TurnID:    "turn-resume-1",
		AttemptID: "attempt-resume-1",
		Mode:      domain.InputModeSend,
		Text:      "UniqueSyntheticUpdateResumeToken9911 please inspect workspace",
		Origin:    domain.MessageOriginUpdateResume,
	})
	if err != nil {
		t.Fatalf("BeginDirectInput(update_resume): %v", err)
	}
	if lease.Event == nil {
		t.Fatalf("expected committed message event")
	}
	var payload domain.MessageEventPayload
	if err := json.Unmarshal(lease.Event.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Origin != domain.MessageOriginUpdateResume {
		t.Fatalf("persisted origin = %q, want %q", payload.Origin, domain.MessageOriginUpdateResume)
	}

	// Normal user message in the same session MUST remain searchable.
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "normal-cmd-1",
		BodyHash:  "hash-normal-1",
		SessionID: sess.Session.ID,
		StreamID:  rootStreamID(sess.Session.ID),
		TurnID:    "turn-normal-1",
		AttemptID: "attempt-normal-1",
		Mode:      domain.InputModeSend,
		Text:      "NormalSearchableUserToken8822 check logs",
	}); err != nil {
		t.Fatalf("BeginDirectInput(normal): %v", err)
	}

	resumeHits, err := st.SearchSessions(ctx, "local", "UniqueSyntheticUpdateResumeToken9911", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions(resume): %v", err)
	}
	if len(resumeHits.Hits) != 0 {
		t.Fatalf("expected 0 FTS5 hits for update_resume message, got %+v", resumeHits.Hits)
	}

	normalHits, err := st.SearchSessions(ctx, "local", "NormalSearchableUserToken8822", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions(normal): %v", err)
	}
	if len(normalHits.Hits) != 1 || normalHits.Hits[0].SessionID != sess.Session.ID {
		t.Fatalf("expected 1 FTS5 hit for normal user message, got %+v", normalHits.Hits)
	}
}

func TestCountUpdateActivityAndPendingDeliveries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := Open(ctx, filepath.Join(t.TempDir(), "updates-activity.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	createWithStatus := func(title string, status domain.SessionStatus) string {
		t.Helper()
		res, err := st.CreateSession(ctx, domain.CreateSessionCmd{Title: title, Harness: "codex"})
		if err != nil {
			t.Fatalf("CreateSession(%s): %v", title, err)
		}
		if status != domain.SessionStatusIdle {
			if _, _, err := st.UpdateSessionRuntime(ctx, res.Session.ID, status, nil); err != nil {
				t.Fatalf("UpdateSessionRuntime(%s): %v", title, err)
			}
		}
		return res.Session.ID
	}

	runningID := createWithStatus("run-1", domain.SessionStatusRunning)
	_ = createWithStatus("run-2", domain.SessionStatusRunning)
	_ = createWithStatus("wait-1", domain.SessionStatusWaitingInput)
	_ = createWithStatus("stop-1", domain.SessionStatusStopping)
	_ = createWithStatus("idle-1", domain.SessionStatusIdle)
	_ = createWithStatus("int-1", domain.SessionStatusInterrupted)
	_ = createWithStatus("err-1", domain.SessionStatusError)
	deletedRunningID := createWithStatus("del-run", domain.SessionStatusRunning)
	if _, err := st.DeleteSession(ctx, deletedRunningID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	act, err := st.CountUpdateActivity(ctx)
	if err != nil {
		t.Fatalf("CountUpdateActivity: %v", err)
	}
	want := domain.UpdateActivity{
		RunningSessions:       2,
		WaitingInputSessions:  1,
		OtherBlockingSessions: 1,
	}
	if !reflect.DeepEqual(act, want) {
		t.Fatalf("CountUpdateActivity = %+v, want %+v", act, want)
	}

	// Verify SessionHasPendingOrUncertainDelivery across dispatching -> delivered -> uncertain.
	hasPending, err := st.SessionHasPendingOrUncertainDelivery(ctx, runningID)
	if err != nil || hasPending {
		t.Fatalf("initial SessionHasPendingOrUncertainDelivery = (%v, %v), want (false, nil)", hasPending, err)
	}

	lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-a",
		BodyHash:  "hash-a",
		SessionID: runningID,
		TurnID:    "turn-a",
		AttemptID: "attempt-a",
		Mode:      domain.InputModeSend,
		Text:      "hello",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput: %v", err)
	}
	hasPending, err = st.SessionHasPendingOrUncertainDelivery(ctx, runningID)
	if err != nil || !hasPending {
		t.Fatalf("dispatching SessionHasPendingOrUncertainDelivery = (%v, %v), want (true, nil)", hasPending, err)
	}

	if _, err := st.FinishDelivery(ctx, lease.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatalf("FinishDelivery(delivered): %v", err)
	}
	hasPending, err = st.SessionHasPendingOrUncertainDelivery(ctx, runningID)
	if err != nil || hasPending {
		t.Fatalf("delivered SessionHasPendingOrUncertainDelivery = (%v, %v), want (false, nil)", hasPending, err)
	}

	lease2, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-b",
		BodyHash:  "hash-b",
		SessionID: runningID,
		TurnID:    "turn-b",
		AttemptID: "attempt-b",
		Mode:      domain.InputModeSend,
		Text:      "world",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput 2: %v", err)
	}
	if _, err := st.FinishDelivery(ctx, lease2.Attempt.AttemptID, domain.DeliveryStateUncertain, "broken_pipe"); err != nil {
		t.Fatalf("FinishDelivery(uncertain): %v", err)
	}
	hasPending, err = st.SessionHasPendingOrUncertainDelivery(ctx, runningID)
	if err != nil || !hasPending {
		t.Fatalf("uncertain SessionHasPendingOrUncertainDelivery = (%v, %v), want (true, nil)", hasPending, err)
	}
}

func TestCurrentSchemaVersionMatchesEmbeddedMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := Open(ctx, filepath.Join(t.TempDir(), "schema-ver.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	got, err := st.CurrentSchemaVersion(ctx)
	if err != nil {
		t.Fatalf("CurrentSchemaVersion: %v", err)
	}
	want := migrations.LatestVersion()
	if got != want || got < 21 {
		t.Fatalf("CurrentSchemaVersion() = %d, want %d (>= 21)", got, want)
	}
}

func TestBeginDirectInputClearsStaleEmptyQueuePause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := Open(ctx, filepath.Join(t.TempDir(), "empty-pause.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Stop on empty queue",
		Harness: "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	// Stop sets queue_paused=true even though no messages are queued.
	if _, err := st.RevokeLaunch(ctx, sid, nil, true); err != nil {
		t.Fatalf("RevokeLaunch: %v", err)
	}
	sess, err := st.GetSession(ctx, sid)
	if err != nil || !sess.QueuePaused {
		t.Fatalf("after Stop GetSession = (%+v, %v), want QueuePaused=true", sess, err)
	}

	// Synthetic update_resume send must NOT clear queue_paused.
	resumeLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-update-resume",
		BodyHash:  "hash-update-resume",
		SessionID: sid,
		StreamID:  rootStreamID(sid),
		TurnID:    "turn-update-resume",
		AttemptID: "att-update-resume",
		Mode:      domain.InputModeSend,
		Text:      "ZAVOD server restarted",
		Origin:    domain.MessageOriginUpdateResume,
	})
	if err != nil {
		t.Fatalf("BeginDirectInput(update_resume): %v", err)
	}
	if resumeLease.QueueEvent != nil {
		t.Fatalf("update_resume must not emit QueueEvent, got %+v", resumeLease.QueueEvent)
	}
	sess, err = st.GetSession(ctx, sid)
	if err != nil || !sess.QueuePaused {
		t.Fatalf("after update_resume GetSession = (%+v, %v), want QueuePaused=true", sess, err)
	}

	// Steer mode on an empty paused queue must also preserve queue_paused=true.
	steerLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-steer-empty",
		BodyHash:  "hash-steer-empty",
		SessionID: sid,
		StreamID:  rootStreamID(sid),
		TurnID:    "turn-steer-empty",
		AttemptID: "att-steer-empty",
		Mode:      domain.InputModeSteer,
		Text:      "steer while paused",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput(steer): %v", err)
	}
	if steerLease.QueueEvent != nil {
		t.Fatalf("steer without promotion must not emit QueueEvent, got %+v", steerLease.QueueEvent)
	}
	sess, err = st.GetSession(ctx, sid)
	if err != nil || !sess.QueuePaused {
		t.Fatalf("after steer GetSession = (%+v, %v), want QueuePaused=true", sess, err)
	}

	// User direct send on an empty queue clears the stale queue_paused flag and emits QueueActionResumed.
	userReq := domain.BeginDirectInputReq{
		CommandID: "cmd-user-send",
		BodyHash:  "hash-user-send",
		SessionID: sid,
		StreamID:  rootStreamID(sid),
		TurnID:    "turn-user-send",
		AttemptID: "att-user-send",
		Mode:      domain.InputModeSend,
		Text:      "continue working",
	}
	userLease, err := st.BeginDirectInput(ctx, userReq)
	if err != nil {
		t.Fatalf("BeginDirectInput(user send): %v", err)
	}
	if userLease.QueueEvent == nil || userLease.Event == nil {
		t.Fatalf("expected both QueueEvent and Event on clearing empty pause, got queue=%+v ev=%+v", userLease.QueueEvent, userLease.Event)
	}
	if userLease.QueueEvent.Seq >= userLease.Event.Seq {
		t.Fatalf("QueueEvent.Seq=%d must precede Event.Seq=%d", userLease.QueueEvent.Seq, userLease.Event.Seq)
	}
	var qPayload domain.QueueEventPayload
	if err := json.Unmarshal(userLease.QueueEvent.PayloadJSON, &qPayload); err != nil {
		t.Fatalf("unmarshal QueueEvent: %v", err)
	}
	if qPayload.Action != domain.QueueActionResumed || qPayload.QueuePaused {
		t.Fatalf("QueueEvent payload = %+v, want action=resumed queuePaused=false", qPayload)
	}
	sess, err = st.GetSession(ctx, sid)
	if err != nil || sess.QueuePaused {
		t.Fatalf("after user send GetSession = (%+v, %v), want QueuePaused=false", sess, err)
	}

	// Idempotent replay must not emit a duplicate queue event.
	replayLease, err := st.BeginDirectInput(ctx, userReq)
	if err != nil {
		t.Fatalf("BeginDirectInput(replay): %v", err)
	}
	if !replayLease.Replayed || replayLease.QueueEvent != nil {
		t.Fatalf("replay lease = %+v, want Replayed=true QueueEvent=nil", replayLease)
	}

	// A follow-up enqueued message now enters as runnable queued (not paused).
	enqueued, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-enq-1",
		BodyHash:  "hash-enq-1",
		SessionID: sid,
		Text:      "follow-up",
	})
	if err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	if enqueued.State != domain.QueuedMessageStateQueued {
		t.Fatalf("enqueued.State = %q, want %q", enqueued.State, domain.QueuedMessageStateQueued)
	}

	// When the queue is non-empty and paused, a user direct send MUST preserve queue_paused=true.
	if _, err := st.SetQueuePaused(ctx, sid, true); err != nil {
		t.Fatalf("SetQueuePaused(true): %v", err)
	}
	nonEmptyLease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-user-send-with-queue",
		BodyHash:  "hash-user-send-with-queue",
		SessionID: sid,
		StreamID:  rootStreamID(sid),
		TurnID:    "turn-user-send-with-queue",
		AttemptID: "att-user-send-with-queue",
		Mode:      domain.InputModeSend,
		Text:      "one-off direct message",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput(with non-empty queue): %v", err)
	}
	if nonEmptyLease.QueueEvent != nil {
		t.Fatalf("non-empty paused queue must not emit QueueEvent on direct send, got %+v", nonEmptyLease.QueueEvent)
	}
	sess, err = st.GetSession(ctx, sid)
	if err != nil || !sess.QueuePaused {
		t.Fatalf("with non-empty queue GetSession = (%+v, %v), want QueuePaused=true", sess, err)
	}
}

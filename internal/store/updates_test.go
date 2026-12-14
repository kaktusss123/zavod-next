package store

import (
	"context"
	"encoding/json"
	"path/filepath"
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
	if act != want {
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

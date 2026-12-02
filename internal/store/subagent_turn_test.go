package store

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func TestSubagentTurnRollsBackWhenLifecycleInsertFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	sessionID := createSubagentTestSession(t, st)
	at := time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		id     string
		before domain.StreamStatus
		after  domain.TurnStatus
	}{
		{"initial", domain.StreamStatusRunning, domain.TurnStatusCompleted},
		{"resumed", domain.StreamStatusCompleted, domain.TurnStatusStarted},
	} {
		var finished *time.Time
		if tc.before != domain.StreamStatusRunning {
			finished = &at
		}
		if _, err := st.UpsertStream(ctx, domain.Stream{
			ID: tc.id, SessionID: sessionID, Role: domain.StreamRoleSubagent,
			ParentStreamID: "root", ParentToolCallID: "spawn-" + tc.id,
			Status: tc.before, FinishedAt: finished,
		}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.writer.ExecContext(ctx, `
		CREATE TRIGGER reject_lifecycle BEFORE INSERT ON stream_events
		WHEN NEW.kind = 'stream'
		BEGIN SELECT RAISE(ABORT, 'reject child lifecycle'); END
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id     string
		status domain.TurnStatus
	}{
		{"initial", domain.TurnStatusCompleted},
		{"resumed", domain.TurnStatusStarted},
	} {
		raw, err := json.Marshal(domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: tc.status})
		if err != nil {
			t.Fatal(err)
		}
		events, err := st.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
			StreamID: tc.id, TurnID: tc.id + "-turn", Kind: domain.StreamEventKindTurn, PayloadJSON: raw,
			CreatedAt: at.Add(time.Second),
		}})
		if err == nil || len(events) != 0 {
			t.Fatalf("append %s after lifecycle failure: events=%+v, err=%v", tc.status, events, err)
		}
	}
	after, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("failed lifecycle insert changed persisted snapshot: before=%+v, after=%+v, err=%v", before, after, err)
	}
}

func TestRecoveryRepairsLegacySubagentTurnCommitGaps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 22, 0, 0, 0, time.UTC)
	st := openTestStore(t, WithClock(func() time.Time { return now }))
	sessionID := createSubagentTestSession(t, st)
	startedAt, finishedAt := now.Add(-time.Hour), now.Add(-time.Minute)
	tests := []struct {
		id        string
		before    domain.StreamStatus
		turn      domain.TurnStatus
		later     domain.StreamStatus
		want      domain.StreamStatus
		wantTurn  domain.TurnStatus
		wantAt    time.Time
		wantExtra int
	}{
		{"completed", domain.StreamStatusRunning, domain.TurnStatusCompleted, "", domain.StreamStatusCompleted, domain.TurnStatusCompleted, finishedAt, 1},
		{"failed", domain.StreamStatusRunning, domain.TurnStatusFailed, "", domain.StreamStatusFailed, domain.TurnStatusFailed, finishedAt, 1},
		{"resumed", domain.StreamStatusCompleted, domain.TurnStatusStarted, "", domain.StreamStatusInterrupted, domain.TurnStatusInterrupted, now, 2},
		{"superseded", domain.StreamStatusRunning, domain.TurnStatusStarted, domain.StreamStatusFailed, domain.StreamStatusFailed, domain.TurnStatusStarted, now, 0},
	}
	for _, tc := range tests {
		stream := domain.Stream{
			ID: tc.id, SessionID: sessionID, Role: domain.StreamRoleSubagent,
			Status: tc.before, StartedAt: startedAt, ParentStreamID: "root", ParentToolCallID: "spawn-" + tc.id,
			Title: "Child " + tc.id, Harness: "codex",
		}
		if tc.before != domain.StreamStatusRunning {
			old := finishedAt.Add(-time.Minute)
			stream.FinishedAt = &old
		}
		if _, err := st.UpsertStream(ctx, stream); err != nil {
			t.Fatal(err)
		}
		// Seed a durable prefix written by a driver that committed each half separately.
		if err := st.withWriterTx(ctx, func(q *db.Queries) error {
			_, err := st.appendEventTx(ctx, q, sessionID, tc.id, tc.id+"-turn", domain.StreamEventKindTurn,
				domain.TurnEventPayload{Kind: domain.StreamEventKindTurn, Status: tc.turn, ErrorCode: "native_code"}, finishedAt)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if tc.later != "" {
			stream.Status, stream.FinishedAt = tc.later, &now
			if _, err := st.UpsertStream(ctx, stream); err != nil {
				t.Fatal(err)
			}
		}
	}
	before, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if affected, err := st.MarkInflightUncertain(ctx); affected != 3 || err != nil {
		t.Fatalf("recover legacy stream state: affected=%d, err=%v", affected, err)
	}
	after, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range tests {
		i := slices.IndexFunc(after.Streams, func(stream domain.Stream) bool { return stream.ID == tc.id })
		if i == -1 {
			t.Fatalf("missing child %s", tc.id)
		}
		child := after.Streams[i]
		if child.Status != tc.want || child.FinishedAt == nil || !child.FinishedAt.Equal(tc.wantAt) ||
			child.ParentToolCallID != "spawn-"+tc.id || child.ParentStreamID != rootStreamID(sessionID) || !child.StartedAt.Equal(startedAt) {
			t.Fatalf("recovered child %s: %+v", tc.id, child)
		}
		var latestTurn domain.TurnEventPayload
		var latestLifecycle domain.StreamLifecycleEventPayload
		var extra int
		for _, ev := range after.Events {
			if ev.StreamID != tc.id {
				continue
			}
			if ev.Seq > before.Seq {
				extra++
			}
			switch ev.Kind {
			case domain.StreamEventKindTurn:
				if err := json.Unmarshal(ev.PayloadJSON, &latestTurn); err != nil {
					t.Fatal(err)
				}
			case domain.StreamEventKindStream:
				if err := json.Unmarshal(ev.PayloadJSON, &latestLifecycle); err != nil {
					t.Fatal(err)
				}
			}
		}
		errorCode := "native_code"
		if tc.wantTurn == domain.TurnStatusInterrupted {
			errorCode = "process_restarted"
		}
		if extra != tc.wantExtra || latestTurn.Status != tc.wantTurn || latestTurn.ErrorCode != errorCode ||
			!reflect.DeepEqual(latestLifecycle.Stream, child) {
			t.Fatalf("recovered journal for %s: %d new events, turn %+v, lifecycle %+v", tc.id, extra, latestTurn, latestLifecycle)
		}
	}
	if affected, err := st.MarkInflightUncertain(ctx); affected != 0 || err != nil {
		t.Fatalf("repeated recovery changed %d rows: %v", affected, err)
	}
}

func createSubagentTestSession(t *testing.T, st *Store) string {
	t.Helper()
	const sessionID = "subagent-session"
	if _, err := st.CreateSession(context.Background(), domain.CreateSessionCmd{
		SessionID: sessionID, CommandID: "create", BodyHash: "request", Title: "Subagent session", Harness: "codex",
	}); err != nil {
		t.Fatal(err)
	}
	return sessionID
}

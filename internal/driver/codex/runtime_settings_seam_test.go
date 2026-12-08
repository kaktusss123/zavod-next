package codex_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestRuntimeSettingsAcrossTurnsAndChildStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	sink := newRecordingSink()
	sess, err := fakeDriver("runtime_settings_seam", nil).Start(ctx, domain.LaunchSpec{
		SessionID:       "s-rs-seam",
		LaunchAttemptID: 1,
		Harness:         "codex",
		WorkspaceDir:    t.TempDir(),
		ModelID:         "gpt-5.4",
	}, nil, sink)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	turnPayloads := func(streamID, turnID string) []domain.TurnEventPayload {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		var out []domain.TurnEventPayload
		for _, ev := range sink.events {
			if ev.Kind != domain.StreamEventKindTurn || ev.StreamID != streamID || ev.TurnID != turnID {
				continue
			}
			var p domain.TurnEventPayload
			if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
				t.Fatalf("unmarshal turn payload: %v", err)
			}
			if p.DeliveryAttemptID == "" {
				out = append(out, p)
			}
		}
		return out
	}

	for _, turn := range []struct{ id, text string }{{"local-1", "turn-1"}, {"local-2", "turn-2"}, {"local-3", "turn-3"}} {
		if out := sess.SendInput(ctx, domain.TurnInput{TurnID: turn.id, Text: turn.text}, domain.DeliveryGuard{}); out.State != domain.DeliveryStateDelivered {
			t.Fatalf("SendInput %s: %+v", turn.id, out)
		}
		waitUntil(t, 3*time.Second, func() bool {
			for _, p := range turnPayloads("root", turn.id) {
				if p.Status == domain.TurnStatusCompleted {
					return true
				}
			}
			return false
		})
	}

	wantLaunch := domain.ExecutionSettings{Harness: "codex", ModelID: "gpt-5.4"}
	wantSent := domain.ExecutionSettings{ModelID: "gpt-5.4", PermissionMode: "on-request"}
	wantObs1 := domain.ExecutionSettings{ModelID: "gpt-5.4", ThinkingLevel: "high", PermissionMode: "on-request"}
	wantObs3 := domain.ExecutionSettings{ModelID: "gpt-5.4-mini"}

	checkRoot := func(turnID string, statuses []domain.TurnStatus, wantObs domain.ExecutionSettings) {
		t.Helper()
		got := turnPayloads("root", turnID)
		if len(got) != len(statuses) {
			t.Fatalf("%s: got %d turn events, want %d: %+v", turnID, len(got), len(statuses), got)
		}
		for i, p := range got {
			rs := p.RuntimeSettings
			if p.Status != statuses[i] || rs == nil ||
				rs.Launch == nil || *rs.Launch != wantLaunch ||
				rs.Sent == nil || *rs.Sent != wantSent ||
				rs.Observed == nil || *rs.Observed != wantObs ||
				rs.Scope != domain.RuntimeSettingsScopeThread {
				t.Fatalf("%s[%d]: status=%q rs=%+v", turnID, i, p.Status, rs)
			}
		}
	}

	checkRoot("local-1", []domain.TurnStatus{domain.TurnStatusStarted, domain.TurnStatusCompleted}, wantObs1)
	checkRoot("local-2", []domain.TurnStatus{domain.TurnStatusCompleted}, wantObs1)
	checkRoot("local-3", []domain.TurnStatus{domain.TurnStatusStarted, domain.TurnStatusCompleted}, wantObs3)

	childEvents := turnPayloads("sub-thread-rs", "sub-turn-1")
	if len(childEvents) != 2 {
		t.Fatalf("child turn events = %+v, want 2", childEvents)
	}
	wantChildObs := domain.ExecutionSettings{ModelID: "gpt-5.3-codex", ThinkingLevel: "low"}
	for i, p := range childEvents {
		rs := p.RuntimeSettings
		if rs == nil || rs.Launch != nil || rs.Sent != nil ||
			rs.Observed == nil || *rs.Observed != wantChildObs ||
			rs.Scope != domain.RuntimeSettingsScopeThread {
			t.Fatalf("child[%d]: rs=%+v", i, rs)
		}
	}
}

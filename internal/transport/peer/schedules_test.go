package peer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type scheduleReadEngine struct {
	domain.EngineService
	domain.ScheduleReader
	state domain.SessionSchedules
}

func (e *scheduleReadEngine) SessionSchedules(context.Context, string) (domain.SessionSchedules, error) {
	return e.state, nil
}

func TestLegacyShellDoesNotDescribeWatchesAsTimers(t *testing.T) {
	seq := int64(3)
	rows := []domain.SessionSummary{
		{ID: "timer", ScheduleSeq: &seq, ScheduleAlert: domain.ScheduleReminder},
		{ID: "changed", ScheduleSeq: &seq, ScheduleAlert: domain.ScheduleChanged, Schedule: &domain.ScheduleSummary{Kind: "review", Count: 1}},
		{ID: "unchanged", ScheduleSeq: &seq, ScheduleAlert: domain.ScheduleUnchanged},
	}
	engine := &stubPeerShellEngine{onSubscribe: func(context.Context) (domain.ShellSubscription, error) {
		return &stubPeerShellSub{snap: domain.ShellSnapshot{Items: rows}, events: make(chan domain.ShellDelta)}, nil
	}}
	legacy := &localResponder{engine: engine}
	got, err := legacy.dispatchRPC(t.Context(), MethodShellSnapshot, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	items := got.(domain.ShellSnapshot).Items
	if len(items) != len(rows) || items[0].ID != rows[0].ID {
		t.Fatalf("ordinary timer or sessions lost: %+v", items)
	}
	for _, item := range items {
		if item.ScheduleSeq != nil || item.Schedule != nil || item.ScheduleAlert != "" {
			t.Errorf("unsupported schedule for %s visible on a legacy hub", item.ID)
		}
	}
	if rows[1].Schedule == nil || rows[1].ScheduleAlert != domain.ScheduleChanged || rows[2].ScheduleAlert != domain.ScheduleUnchanged {
		t.Fatal("legacy projection mutated the owner's snapshot")
	}
}

func TestSchedulePeerRequiresMatchingCapabilities(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	svc := &scheduleReadEngine{state: domain.SessionSchedules{SessionID: "s"}}
	for _, v := range []int{0, scheduleVersion - 1, scheduleVersion, scheduleVersion + 1} {
		r := localResponder{engine: svc, scheduleVersion: v}
		res, err := r.dispatchRPC(ctx, MethodSessionSchedules, []byte(`{"sessionId":"s"}`), nil)
		if v == scheduleVersion {
			if err != nil || res.(domain.SessionSchedules).SessionID != "s" {
				t.Fatalf("current read: %v, %v", res, err)
			}
		} else if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("incompatible read at %d: %v", v, err)
		}
	}
	hub, _ := dialRawTestPeer(t, ctx, "old-node")
	if _, err := hub.SessionSchedules(ctx, "old-node", "s", 0); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("old owner: %v", err)
	}
	for _, action := range []string{"create", "watch", "approve_inbox", "save_playbook"} {
		_, err := hub.AcceptCommand(ctx, domain.IntakeSubmission{Address: domain.IntakeAddress{NodeID: "old-node", NodeEpoch: "ep-1", CommandID: "command"},
			Request: []byte(`{"operation":"change_schedule","sessionId":"s","body":{"action":"` + action + `"}}`)})
		if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("old owner accepted %s: %v", action, err)
		}
	}
}

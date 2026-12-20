package peer

import (
	"context"
	"encoding/json"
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

func TestScheduleSignalVersion(t *testing.T) {
	seq := int64(42)
	for alert, minVersion := range map[string]int{
		"changed":            watchReadVersion,
		"analysis_completed": analysisVersion,
		"analysis_limit":     isolatedAnalysisVersion,
		"analysis_deleted":   isolatedAnalysisVersion,
		"work_failed":        continuationVersion,
	} {
		rows := []domain.SessionSummary{{ID: "owner", ScheduleSeq: &seq, ScheduleAlert: alert}}
		for v := 1; v <= continuationVersion; v++ {
			s := localResponder{scheduleVersion: v}
			got := s.scheduleSummaries(rows)
			if len(got) != 1 || rows[0].ScheduleAlert != alert || rows[0].ScheduleSeq == nil {
				t.Fatalf("version %d dropped or modified the source of %q", v, alert)
			}
			if v < minVersion {
				if got[0].ScheduleAlert != "" || got[0].ScheduleSeq != nil {
					t.Errorf("version %d was sent unsupported %q", v, alert)
				}
			} else if got[0].ScheduleAlert != alert || got[0].ScheduleSeq == nil {
				t.Errorf("version %d lost supported %q", v, alert)
			}
		}
	}
}

func TestLegacyShellDoesNotDescribeWatchesAsTimers(t *testing.T) {
	seq := int64(3)
	rows := []domain.SessionSummary{
		{ID: "timer", ScheduleSeq: &seq, ScheduleAlert: domain.ScheduleReminder},
		{ID: "changed", ScheduleSeq: &seq, ScheduleAlert: domain.ScheduleChanged},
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
	if len(items) != len(rows) || items[0].ScheduleSeq == nil || items[0].ScheduleAlert != domain.ScheduleReminder {
		t.Fatalf("ordinary timer or sessions lost: %+v", items)
	}
	for _, item := range items[1:] {
		if item.ScheduleSeq != nil || item.ScheduleAlert != "" {
			t.Errorf("unsupported schedule for %s visible on a legacy hub", item.ID)
		}
	}
	if rows[1].ScheduleAlert != domain.ScheduleChanged || rows[2].ScheduleAlert != domain.ScheduleUnchanged {
		t.Fatal("legacy projection mutated the owner's snapshot")
	}
}

func TestAnalysisRequiresOwnerAndHubSupport(t *testing.T) {
	svc := &scheduleReadEngine{state: domain.SessionSchedules{AnalysisOnly: true}}
	rows := []domain.SessionSummary{{ID: "private", AnalysisOnly: true}, {ID: "ordinary"}}
	for _, v := range []int{0, watchReadVersion, analysisVersion} {
		s := localResponder{scheduleVersion: v}
		got := s.scheduleSummaries(rows)
		view, err := readPeerSchedules(t.Context(), svc, scheduleRequest{SessionID: "private", ReadVersion: v})
		if v == analysisVersion {
			if err != nil || !view.AnalysisOnly || len(got) != 2 {
				t.Fatalf("current operator: %+v %v", view, err)
			}
		} else if !errors.Is(err, domain.ErrUnsupportedCapability) || len(got) != 1 || got[0].ID != "ordinary" {
			t.Fatalf("legacy projection v%d: %+v %v", v, got, err)
		}
	}
}

func TestContinuationRequiresAwareHub(t *testing.T) {
	for _, version := range []int{watchReadVersion, isolatedAnalysisVersion, 6, continuationVersion} {
		responder := localResponder{scheduleVersion: version}
		if domain.IsLegacySchedulePeer(responder.accessContext(t.Context(), true)) != (version < continuationVersion) {
			t.Errorf("wrong command access for v%d", version)
		}
	}
	for _, state := range []domain.SessionSchedules{
		{Rules: []domain.Schedule{{Continuation: "waiting"}}},
		{Rules: []domain.Schedule{{Spec: domain.ScheduleSpec{WorkingInbox: true}}}},
		{Results: []domain.ScheduleResult{{Trigger: "continuation"}}},
	} {
		svc := &scheduleReadEngine{state: state}
		for _, version := range []int{isolatedAnalysisVersion, 6} {
			if _, err := readPeerSchedules(t.Context(), svc, scheduleRequest{SessionID: "s", ReadVersion: version}); !errors.Is(err, domain.ErrUnsupportedCapability) {
				t.Fatalf("v%d: %v", version, err)
			}
		}
		if _, err := readPeerSchedules(t.Context(), svc, scheduleRequest{SessionID: "s", ReadVersion: continuationVersion}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScheduleReadVersion(t *testing.T) {
	const legacy = `{"sessionId":"s"}`
	const current = `{"sessionId":"s","readVersion":2}`
	for _, tc := range []struct {
		name     string
		state    domain.SessionSchedules
		legacyOK bool
	}{
		{"timed", domain.SessionSchedules{Rules: []domain.Schedule{{ID: "r"}}, Results: []domain.ScheduleResult{{Outcome: "unavailable"}}}, true},
		{"watch", domain.SessionSchedules{Rules: []domain.Schedule{{ID: "w", Watch: &domain.ScheduleWatch{Head: "A"}}}}, false},
		{"past event", domain.SessionSchedules{Results: []domain.ScheduleResult{{Outcome: "changed", Hidden: true}}}, false},
		{"past deadline", domain.SessionSchedules{Results: []domain.ScheduleResult{{Outcome: "unchanged"}}}, false},
		{"past failure", domain.SessionSchedules{Results: []domain.ScheduleResult{{Outcome: "unavailable", ProjectName: "project"}}}, false},
		{"unknown outcome", domain.SessionSchedules{Results: []domain.ScheduleResult{{Outcome: "future"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.state.SupportsWatch = true
			r := localResponder{engine: &scheduleReadEngine{state: tc.state}}
			out, err := r.dispatchRPC(t.Context(), MethodSessionSchedules, []byte(legacy), nil)
			if tc.legacyOK {
				if err != nil || out == nil || out.(domain.SessionSchedules).SupportsWatch {
					t.Fatalf("legacy reminder read failed: %v", err)
				}
			} else if !errors.Is(err, domain.ErrUnsupportedCapability) || out != nil {
				t.Fatalf("lossy legacy response: %+v err=%v", out, err)
			}
			out, err = r.dispatchRPC(t.Context(), MethodSessionSchedules, []byte(current), nil)
			if err != nil || !out.(domain.SessionSchedules).SupportsWatch {
				t.Fatalf("current read failed: %v", err)
			}
		})
	}
}

func TestScheduleReadLegacyOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	hub, conn := dialRawTestPeer(t, ctx, "old-node")
	done := make(chan error, 1)
	go func() {
		state, err := hub.SessionSchedules(ctx, "old-node", "s", 0)
		if err == nil && (state.SupportsWatch || len(state.Rules) != 1 || state.Rules[0].ID != "timer") {
			t.Errorf("wrong capabilities or lost reminder: %+v", state)
		}
		done <- err
	}()
	req := readTextEnvelope(t, ctx, conn)
	var query scheduleRequest
	if req.Method != MethodSessionSchedules || json.Unmarshal(req.Payload, &query) != nil || query.ReadVersion != 2 {
		t.Fatalf("missing read version: %s", req.Payload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID, Error: encodeRPCError(domain.ErrBadRequest)}, nil)
	req = readTextEnvelope(t, ctx, conn)
	if req.Method != MethodSessionSchedules || string(req.Payload) != `{"sessionId":"s"}` {
		t.Fatalf("incompatible retry: %s", req.Payload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.SessionSchedules{
		NodeID: "old-node", NodeEpoch: "ep-1", SessionID: "s", Rules: []domain.Schedule{{ID: "timer"}},
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedAnalysisRequiresMatchingConsent(t *testing.T) {
	ctx := t.Context()
	svc := &scheduleReadEngine{state: domain.SessionSchedules{
		AnalysisTarget: &domain.AnalysisTarget{Fresh: true}, ReplacementPlan: "replace",
		Rules: []domain.Schedule{{ID: "watch", Watch: &domain.ScheduleWatch{}, AnalysisPlan: "approve"}},
	}}
	for _, v := range []int{analysisVersion, playbookVersion} {
		responder := localResponder{scheduleVersion: v, engine: svc}
		view, err := readPeerSchedules(ctx, svc, scheduleRequest{SessionID: "owner", ReadVersion: v})
		if err != nil || view.Rules[0].AnalysisPlan != "" || view.AnalysisTarget != nil || view.ReplacementPlan != "" || view.Rules[0].Watch == nil {
			t.Fatalf("unexpected legacy offer at version %d: %+v, %v", v, view, err)
		}
		if _, err := responder.dispatchRPC(ctx, MethodSessionSchedules, []byte(`{"sessionId":"owner","readVersion":5}`), nil); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("unsupported negotiated version: %v", err)
		}
	}
	if svc.state.Rules[0].AnalysisPlan != "approve" {
		t.Fatal("legacy projection modified the shared slice")
	}
	for _, action := range []string{"approve_analysis", "confirm_analysis_target"} {
		if !intakeUsesPlaybook([]byte(`{"operation":"change_schedule","body":{"action":"` + action + `"}}`)) {
			t.Fatalf("%s cannot go to older nodes", action)
		}
	}
}

func TestPlaybookPeerBoundary(t *testing.T) {
	ctx := t.Context()
	rows := []domain.SessionSummary{{ID: "owner"}, {ID: "target", AnalysisOnly: true, Background: &domain.Background{OwnerSessionID: "owner"}}}
	old := localResponder{scheduleVersion: analysisVersion}
	if visible := old.scheduleSummaries(rows); len(visible) != 1 || visible[0].ID != "owner" || rows[1].ID != "target" {
		t.Fatalf("legacy shell: %+v", visible)
	}
	svc := &scheduleReadEngine{state: domain.SessionSchedules{SupportsPlaybooks: true, Playbooks: []domain.Playbook{{ID: "book", Text: "Private"}}}}
	old.engine = svc
	if _, err := readPeerSchedules(ctx, svc, scheduleRequest{SessionID: "owner", ReadVersion: analysisVersion}); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("legacy page: %v", err)
	}
	if _, err := old.dispatchRPC(ctx, MethodSessionSchedules, []byte(`{"sessionId":"owner","readVersion":4}`), nil); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("forged version: %v", err)
	}
	if !domain.IsLegacyPeer(old.accessContext(ctx, true)) {
		t.Fatal("operator lost negotiated capabilities")
	}
	if !intakeUsesPlaybook([]byte(`{"operation":"change_schedule","body":{"action":"create","spec":{"playbookId":"book","playbookVersion":1}}}`)) {
		t.Fatal("draft would become a reminder on an older node")
	}
	if !intakeUsesPlaybook([]byte(`{"operation":"change_schedule","body":{"action":"rerun_playbook","ruleId":"r","resultSeq":5,"versionId":"2","plan":"p"}}`)) {
		t.Fatal("rerun_playbook must be blocked on older peers")
	}
	current := localResponder{scheduleVersion: isolatedAnalysisVersion}
	if len(current.scheduleSummaries(rows)) != 2 || !domain.IsAgent(current.accessContext(ctx, false)) {
		t.Fatal("incorrect projection on current hub")
	}
	// Combined background+owner upserts still hide the background row from pre-isolation peers
	// while keeping the owner card (and stripping unknown alerts on pre-watch hubs).
	alertSeq := int64(42)
	mixed := []domain.SessionSummary{
		{ID: "target", AnalysisOnly: true, Background: &domain.Background{OwnerSessionID: "owner"}},
		{ID: "owner", ScheduleSeq: &alertSeq, ScheduleAlert: "analysis_completed"},
	}
	if got := old.scheduleSummaries(mixed); len(got) != 1 || got[0].ID != "owner" || got[0].ScheduleAlert != "analysis_completed" {
		t.Fatalf("version %d filtered mixed delta unexpectedly: %+v", analysisVersion, got)
	}
	preWatch := localResponder{scheduleVersion: 1}
	if got := preWatch.scheduleSummaries(mixed); len(got) != 1 || got[0].ID != "owner" || got[0].ScheduleAlert != "" || got[0].ScheduleSeq != nil {
		t.Fatalf("pre-watch peer leaked schedule alert: %+v", got)
	}
}

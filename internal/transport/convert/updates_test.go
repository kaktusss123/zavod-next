package convert

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestNodeUpdateStatusAndMessageOriginConversion(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	next := now.Add(30 * time.Minute)
	st := domain.NodeUpdateStatus{
		Channel:          domain.UpdateChannelEdge,
		State:            domain.UpdateStateDownloading,
		CanSelfUpdate:    true,
		DisabledReason:   "",
		NoStableReleases: true,
		Current: domain.UpdateBuildInfo{
			Version: "edge",
			Commit:  "1111111111111111111111111111111111111111",
			BuiltAt: "2026-06-01T10:00:00Z",
			OS:      "linux",
			Arch:    "amd64",
		},
		Available: &domain.UpdateRelease{
			Tag:         "edge",
			Version:     "edge",
			Commit:      "2222222222222222222222222222222222222222",
			BuiltAt:     "2026-06-01T11:30:00Z",
			PublishedAt: &now,
			HTMLURL:     "https://github.com/org/repo/releases/tag/edge",
			Prerelease:  true,
			IsDowngrade: true,
		},
		Progress: &domain.UpdateProgress{
			Phase:           "downloading",
			BytesDownloaded: 1024,
			BytesTotal:      4096,
		},
		Activity: domain.UpdateActivity{
			RunningSessions:       2,
			WaitingInputSessions:  1,
			OtherBlockingSessions: 3,
		},
		LastCheckedAt: &now,
		NextCheckAt:   &next,
	}

	got := NodeUpdateStatusToAPI(st)
	if got.Channel != api.UpdateChannelEdge || got.State != api.UpdateStateDownloading || !got.CanSelfUpdate {
		t.Fatalf("converted status = %+v", got)
	}
	if got.NoStableReleases == nil || !*got.NoStableReleases {
		t.Fatalf("converted noStableReleases = %v, want true", got.NoStableReleases)
	}
	if got.Available == nil || got.Available.Commit != st.Available.Commit || got.Available.Prerelease == nil || !*got.Available.Prerelease || got.Available.IsDowngrade == nil || !*got.Available.IsDowngrade {
		t.Fatalf("converted available = %+v", got.Available)
	}
	if got.Progress == nil || got.Progress.BytesDownloaded == nil || *got.Progress.BytesDownloaded != 1024 || *got.Progress.BytesTotal != 4096 {
		t.Fatalf("converted progress = %+v", got.Progress)
	}
	if got.Activity.RunningSessions != 2 || got.Activity.WaitingInputSessions != 1 || got.Activity.OtherBlockingSessions != 3 {
		t.Fatalf("converted activity = %+v", got.Activity)
	}
	if got.Activity.ResumableSessions != nil || got.Activity.NonResumableReasons != nil {
		t.Fatalf("nil resumable preview fields must stay omitted, got %+v", got.Activity)
	}

	// Explicit resumable preview fields (including 0) and non-resumable reasons map cleanly.
	resumableOne := 1
	withBreakdown := NodeUpdateStatusToAPI(domain.NodeUpdateStatus{
		Channel: domain.UpdateChannelEdge,
		State:   domain.UpdateStateAvailable,
		Activity: domain.UpdateActivity{
			RunningSessions:       2,
			WaitingInputSessions:  1,
			OtherBlockingSessions: 0,
			ResumableSessions:     &resumableOne,
			NonResumableReasons:   map[string]int{"empty_native_session_id": 1},
		},
	})
	if withBreakdown.Activity.ResumableSessions == nil || *withBreakdown.Activity.ResumableSessions != 1 {
		t.Fatalf("resumableSessions = %v, want 1", withBreakdown.Activity.ResumableSessions)
	}
	if withBreakdown.Activity.NonResumableReasons["empty_native_session_id"] != 1 {
		t.Fatalf("nonResumableReasons = %+v, want empty_native_session_id=1", withBreakdown.Activity.NonResumableReasons)
	}

	resumableZero := 0
	withZero := NodeUpdateStatusToAPI(domain.NodeUpdateStatus{
		Channel: domain.UpdateChannelEdge,
		State:   domain.UpdateStateAvailable,
		Activity: domain.UpdateActivity{
			RunningSessions:   0,
			ResumableSessions: &resumableZero,
		},
	})
	if withZero.Activity.ResumableSessions == nil || *withZero.Activity.ResumableSessions != 0 {
		t.Fatalf("resumableSessions(0) = %v, want non-nil 0", withZero.Activity.ResumableSessions)
	}
	rawZero, err := json.Marshal(withZero.Activity)
	if err != nil {
		t.Fatal(err)
	}
	var decodedZero map[string]any
	if err := json.Unmarshal(rawZero, &decodedZero); err != nil {
		t.Fatal(err)
	}
	if _, ok := decodedZero["resumableSessions"]; !ok {
		t.Fatalf("expected explicit 0 resumableSessions in JSON, got %s", rawZero)
	}
	if _, ok := decodedZero["nonResumableReasons"]; ok {
		t.Fatalf("expected empty nonResumableReasons omitted in JSON, got %s", rawZero)
	}

	// NodeInfo supportsUpdates mapping
	nodeAPI := NodeInfoToAPI(domain.NodeInfo{NodeID: "n1", SupportsUpdates: true})
	if nodeAPI.SupportsUpdates == nil || !*nodeAPI.SupportsUpdates {
		t.Fatalf("NodeInfoToAPI supportsUpdates = %v, want true", nodeAPI.SupportsUpdates)
	}

	// MessageEventPayload origin="update_resume" mapping
	rawMsg, err := json.Marshal(domain.MessageEventPayload{
		Kind:   domain.StreamEventKindMessage,
		Role:   "user",
		Text:   "resume text",
		Origin: domain.MessageOriginUpdateResume,
	})
	if err != nil {
		t.Fatal(err)
	}
	apiEv, err := StreamEventToAPI(domain.StreamEvent{
		Seq:         1,
		SessionID:   "s1",
		StreamID:    "s1:root",
		Kind:        domain.StreamEventKindMessage,
		PayloadJSON: rawMsg,
		CreatedAt:   now,
	})
	if err != nil {
		t.Fatalf("StreamEventToAPI: %v", err)
	}
	msg, err := apiEv.Payload.AsMessageEventPayload()
	if err != nil {
		t.Fatalf("AsMessageEventPayload: %v", err)
	}
	if msg.Origin == nil || *msg.Origin != api.MessageOriginUpdateResume {
		t.Fatalf("converted origin = %v, want update_resume", msg.Origin)
	}
}

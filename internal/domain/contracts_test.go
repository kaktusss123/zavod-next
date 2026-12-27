package domain_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSentinelErrorsDistinct(t *testing.T) {
	errs := []error{
		domain.ErrBadRequest,
		domain.ErrUnauthorized,
		domain.ErrForbidden,
		domain.ErrNotFound,
		domain.ErrConflict,
		domain.ErrPayloadTooLarge,
		domain.ErrNodeOffline,
		domain.ErrPeerUncertain,
		domain.ErrLaunchSuperseded,
		domain.ErrQueuePaused,
		domain.ErrUnsupportedCapability,
		domain.ErrCloseFailed,
	}
	for i := range errs {
		for j := i + 1; j < len(errs); j++ {
			if errors.Is(errs[i], errs[j]) {
				t.Fatalf("sentinel errors %d and %d must be distinct", i, j)
			}
		}
	}
}

func TestStreamEventPayloadKindsRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	payloads := []struct {
		wantKind domain.StreamEventKind
		value    any
	}{
		{
			wantKind: domain.StreamEventKindMessage,
			value: domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: "hello",
				DeliveryAttemptID: "att-1", DeliveryState: domain.DeliveryStateDispatching,
			},
		},
		{
			wantKind: domain.StreamEventKindThinking,
			value: domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Text: "reasoning...", Delta: true,
			},
		},
		{
			wantKind: domain.StreamEventKindToolCall,
			value: domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-1", Name: "bash",
				Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
			},
		},
		{
			wantKind: domain.StreamEventKindTurn,
			value: domain.TurnEventPayload{
				Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
				Usage: &domain.TokenUsage{InputTokens: 10, OutputTokens: 20},
			},
		},
		{
			wantKind: domain.StreamEventKindStream,
			value: domain.StreamLifecycleEventPayload{
				Kind: domain.StreamEventKindStream,
				Stream: domain.Stream{
					ID: "sub-1", SessionID: "s-1", Role: domain.StreamRoleSubagent,
					Title: "Research", Harness: "codex", Status: domain.StreamStatusRunning, StartedAt: now,
				},
			},
		},
		{
			wantKind: domain.StreamEventKindDialog,
			value: domain.DialogEventPayload{
				Kind: domain.StreamEventKindDialog,
				Dialog: domain.Dialog{
					RequestID: "req-1", SessionID: "s-1", StreamID: "root",
					Kind: "confirm", SchemaJSON: json.RawMessage(`{}`), PayloadJSON: json.RawMessage(`{}`),
					State: domain.DialogStatePending, CreatedAt: now,
				},
			},
		},
		{
			wantKind: domain.StreamEventKindQueue,
			value: domain.QueueEventPayload{
				Kind: domain.StreamEventKindQueue, Action: domain.QueueActionPaused, QueuePaused: true,
			},
		},
		{
			wantKind: domain.StreamEventKindSession,
			value: domain.SessionEventPayload{
				Kind: domain.StreamEventKindSession, Action: domain.SessionMutationProjectDetached,
				ProjectName: "repo-a",
			},
		},
		{
			wantKind: domain.StreamEventKindPlan,
			value:    domain.PlanEventPayload{Kind: domain.StreamEventKindPlan, Entries: []domain.PlanEntry{}},
		},
		{
			wantKind: domain.StreamEventKindCompaction,
			value:    domain.CompactionEventPayload{Kind: domain.StreamEventKindCompaction},
		},
		{
			wantKind: domain.StreamEventKindContext,
			value:    domain.ContextEventPayload{Kind: domain.StreamEventKindContext, ContextUsed: 15, ContextLimit: 100},
		},
		{
			wantKind: domain.StreamEventKindHandoff,
			value:    domain.HandoffEventPayload{Kind: domain.StreamEventKindHandoff, FromHarness: "codex", ToHarness: "pi", Strategy: "full"},
		},
	}

	for _, tc := range payloads {
		raw, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.wantKind, err)
		}
		var env struct {
			Kind domain.StreamEventKind `json:"kind"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal %s: %v", tc.wantKind, err)
		}
		if env.Kind != tc.wantKind {
			t.Fatalf("kind mismatch: got %q, want %q", env.Kind, tc.wantKind)
		}
	}
}

func TestPickFreeProjectName(t *testing.T) {
	set := func(names ...string) map[string]struct{} {
		m := make(map[string]struct{}, len(names))
		for _, n := range names {
			m[n] = struct{}{}
		}
		return m
	}

	cases := []struct {
		name      string
		preferred string
		taken     map[string]struct{}
		reserved  map[string]struct{}
		want      string
	}{
		{name: "free preferred", preferred: "repo", want: "repo"},
		{name: "preferred taken", preferred: "repo", taken: set("repo"), want: "repo-2"},
		{name: "skip taken suffix", preferred: "repo", taken: set("repo", "repo-2"), want: "repo-3"},
		{name: "skip reserved batch suffix", preferred: "repo", taken: set("repo"), reserved: set("repo-2"), want: "repo-3"},
		{name: "reuse freed base name", preferred: "repo", taken: set("repo-2"), want: "repo"},
		{name: "reuse freed middle suffix", preferred: "repo", taken: set("repo", "repo-3"), want: "repo-2"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := domain.PickFreeProjectName(tc.preferred, tc.taken, tc.reserved); got != tc.want {
				t.Fatalf("PickFreeProjectName(%q) = %q, want %q", tc.preferred, got, tc.want)
			}
		})
	}
}

func TestSteerSessionCmdValidateAndBodyHash(t *testing.T) {
	strPtr := func(s string) *string { return &s }

	invalid := []struct {
		name string
		cmd  domain.SteerSessionCmd
	}{
		{"missing sessionId", domain.SteerSessionCmd{CommandID: "c1", ExpectedTurnID: "t1", Text: strPtr("hi")}},
		{"missing commandId", domain.SteerSessionCmd{SessionID: "s1", ExpectedTurnID: "t1", Text: strPtr("hi")}},
		{"missing expectedTurnId", domain.SteerSessionCmd{SessionID: "s1", CommandID: "c1", Text: strPtr("hi")}},
		{"whitespace expectedTurnId", domain.SteerSessionCmd{SessionID: "s1", CommandID: "c1", ExpectedTurnID: " t1 ", Text: strPtr("hi")}},
		{"neither text attachments nor queuedMessage", domain.SteerSessionCmd{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1"}},
		{"empty attachments without text", domain.SteerSessionCmd{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Attachments: []domain.AttachmentRef{}}},
		{"queuedMessage combined with text", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			Text: strPtr(""), QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1},
		}},
		{"queuedMessage combined with empty attachments", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			Attachments: []domain.AttachmentRef{}, QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1},
		}},
		{"queuedMessage missing id", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			QueuedMessage: &domain.SteerQueuedMessageRef{ID: "", Version: 1},
		}},
		{"queuedMessage version zero", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 0},
		}},
		{"queuedMessage negative version", domain.SteerSessionCmd{
			SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
			QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: -2},
		}},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if err := tc.cmd.Validate(); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("Validate() = %v, want ErrBadRequest", err)
			}
		})
	}

	valid := []domain.SteerSessionCmd{
		{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Text: strPtr("focus")},
		{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Attachments: []domain.AttachmentRef{{ID: "att-1"}}},
		{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Text: strPtr("see"), Attachments: []domain.AttachmentRef{{ID: "att-1"}}},
		{SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1}},
	}
	for i, cmd := range valid {
		if err := cmd.Validate(); err != nil {
			t.Fatalf("valid[%d].Validate() = %v", i, err)
		}
	}

	hTextT1, err := (domain.SteerSessionCmd{
		SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1", Text: strPtr("focus"),
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	hTextT2, err := (domain.SteerSessionCmd{
		SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t2", Text: strPtr("focus"),
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	if hTextT1 == hTextT2 {
		t.Fatal("body hash must bind expectedTurnId")
	}
	if domain.UsesLegacyInputBodyHash(hTextT1) || domain.IsInputV2BodyHash(hTextT1) {
		t.Fatalf("unexpected hash classification for %q", hTextT1)
	}

	hQueueV1, err := (domain.SteerSessionCmd{
		SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 1},
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	hQueueV2, err := (domain.SteerSessionCmd{
		SessionID: "s1", CommandID: "c1", ExpectedTurnID: "t1",
		QueuedMessage: &domain.SteerQueuedMessageRef{ID: "m1", Version: 2},
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	if hQueueV1 == hQueueV2 || hQueueV1 == hTextT1 {
		t.Fatal("queuedMessage hash must bind version and remain distinct from direct text hash")
	}

	hLegacyInput, err := (domain.SubmitInputCmd{
		SessionID: "s1", CommandID: "c1", Mode: domain.InputModeSteer, Text: "focus",
	}).RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	if hLegacyInput == hTextT1 {
		t.Fatal("steer endpoint body hash must remain distinct from /input body hash")
	}
}

func TestConflictReasonParsingAndError(t *testing.T) {
	valid := []struct {
		raw  string
		want domain.ConflictReason
	}{
		{"session_busy", domain.ConflictReasonSessionBusy},
		{"idempotency_key_conflict", domain.ConflictReasonIdempotencyKeyConflict},
		{"restart_required", domain.ConflictReasonRestartRequired},
		{"worktree_branch_busy", domain.ConflictReasonWorktreeBranchBusy},
		{"schedule_limit", domain.ConflictReasonScheduleLimit},
	}
	for _, tc := range valid {
		got, ok := domain.ParseConflictReason(tc.raw)
		if !ok || got != tc.want {
			t.Fatalf("ParseConflictReason(%q) = (%q, %v), want (%q, true)", tc.raw, got, ok, tc.want)
		}
	}

	for _, raw := range []string{"", "unknown_reason", "steer_left_pending_restart_required", " restart_required "} {
		if got, ok := domain.ParseConflictReason(raw); ok || got != "" {
			t.Fatalf("ParseConflictReason(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
		}
	}

	err := &domain.ConflictError{
		Reason:  domain.ConflictReasonRestartRequired,
		Message: "session process requires restart before accepting new input",
	}
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("ConflictError must match domain.ErrConflict")
	}
	if got := domain.ConflictReasonOf(err); got != domain.ConflictReasonRestartRequired {
		t.Fatalf("ConflictReasonOf = %q, want %q", got, domain.ConflictReasonRestartRequired)
	}
	if got := err.Error(); got != "conflict: session process requires restart before accepting new input" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestIsSafeUploadRelativePath(t *testing.T) {
	valid := []string{
		"uploads/att-1-report.json",
		"uploads/att-1-report.meta.json",
		"uploads/report.meta.json",
		"uploads/nested/report.meta.json",
	}
	for _, rel := range valid {
		if !domain.IsSafeUploadRelativePath(rel) {
			t.Errorf("IsSafeUploadRelativePath(%q) = false, want true", rel)
		}
	}

	invalid := []string{
		"",
		"uploads",
		"uploads/",
		"uploads/dir/",
		"other/report.json",
		"/uploads/report.json",
		"uploads/../secret.txt",
		"uploads/a/../b.txt",
		"uploads/file..meta.json",
		"uploads/./report.json",
		"uploads//report.json",
		`uploads\report.json`,
		"uploads/a\\b.json",
		"uploads/a\x00b.json",
	}
	for _, rel := range invalid {
		if domain.IsSafeUploadRelativePath(rel) {
			t.Errorf("IsSafeUploadRelativePath(%q) = true, want false", rel)
		}
	}
}

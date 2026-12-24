package convert_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func TestMapError(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   api.ErrorCode
	}{
		{"node_offline", fmt.Errorf("wrap: %w", domain.ErrNodeOffline), http.StatusServiceUnavailable, api.ErrorCodeNodeOffline},
		{"peer_uncertain", fmt.Errorf("wrap: %w", domain.ErrPeerUncertain), http.StatusBadGateway, api.ErrorCodePeerOutcomeUncertain},
		{"bad_request", domain.ErrBadRequest, http.StatusBadRequest, api.ErrorCodeBadRequest},
		{"unsupported_capability", domain.ErrUnsupportedCapability, http.StatusBadRequest, api.ErrorCodeBadRequest},
		{"unauthorized", domain.ErrUnauthorized, http.StatusUnauthorized, api.ErrorCodeUnauthorized},
		{"forbidden", domain.ErrForbidden, http.StatusForbidden, api.ErrorCodeForbidden},
		{"not_found", domain.ErrNotFound, http.StatusNotFound, api.ErrorCodeNotFound},
		{"conflict", domain.ErrConflict, http.StatusConflict, api.ErrorCodeConflict},
		{"queue_paused", domain.ErrQueuePaused, http.StatusConflict, api.ErrorCodeConflict},
		{"launch_superseded", domain.ErrLaunchSuperseded, http.StatusConflict, api.ErrorCodeLaunchSuperseded},
		{"payload_too_large", domain.ErrPayloadTooLarge, http.StatusRequestEntityTooLarge, api.ErrorCodePayloadTooLarge},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, resp := convert.MapError(tc.err)
			if status != tc.wantStatus {
				t.Fatalf("status: got %d, want %d", status, tc.wantStatus)
			}
			if resp.Code != tc.wantCode {
				t.Fatalf("code: got %q, want %q", resp.Code, tc.wantCode)
			}
			if resp.Message == "" {
				t.Fatal("expected non-empty error message")
			}
			if resp.Details != nil {
				t.Fatalf("expected nil details for plain error, got %+v", resp.Details)
			}
		})
	}
}

func TestMapErrorConflictReasons(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantReason string
	}{
		{
			name:       "session_busy",
			err:        &domain.ConflictError{Reason: domain.ConflictReasonSessionBusy, Message: "session is busy"},
			wantReason: "session_busy",
		},
		{
			name:       "idempotency_key_conflict",
			err:        fmt.Errorf("wrapped: %w", &domain.ConflictError{Reason: domain.ConflictReasonIdempotencyKeyConflict, Message: "body hash mismatch"}),
			wantReason: "idempotency_key_conflict",
		},
		{
			name:       "restart_required",
			err:        &domain.ConflictError{Reason: domain.ConflictReasonRestartRequired, Message: "session process requires restart before accepting new input"},
			wantReason: "restart_required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, resp := convert.MapError(tc.err)
			if status != http.StatusConflict || resp.Code != api.ErrorCodeConflict {
				t.Fatalf("got status=%d code=%q, want 409 conflict", status, resp.Code)
			}
			if got := resp.Details["reason"]; got != tc.wantReason {
				t.Fatalf("details.reason = %v, want %q", got, tc.wantReason)
			}
		})
	}
}

func TestStreamEventToAPINormalizesDomainPayloads(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	exitCode := 0

	mustMarshal := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return raw
	}

	// Specifically exercises store-marshaled domain structs (PascalCase nested fields -> camelCase OpenAPI JSON).
	events := []domain.StreamEvent{
		{
			Seq: 1, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindMessage, CreatedAt: now,
			PayloadJSON: mustMarshal(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "user",
				Text: "hello",
				Attachments: []domain.AttachmentRef{{
					ID: "att-1", Name: "a.txt", RelativePath: "uploads/a.txt", MimeType: "text/plain", SizeBytes: 5, CreatedAt: now,
				}},
			}),
		},
		{
			Seq: 2, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindThinking, CreatedAt: now,
			PayloadJSON: mustMarshal(domain.ThinkingEventPayload{
				Kind: domain.StreamEventKindThinking, Text: "reasoning", Finished: true,
			}),
		},
		{
			Seq: 3, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindToolCall, CreatedAt: now,
			PayloadJSON: mustMarshal(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-1", Name: "bash",
				Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted, ExitCode: &exitCode,
			}),
		},
		{
			Seq: 4, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindTurn, CreatedAt: now,
			PayloadJSON: mustMarshal(domain.TurnEventPayload{
				Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
				Usage: &domain.TokenUsage{InputTokens: 10, OutputTokens: 20},
			}),
		},
		{
			Seq: 5, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindStream, CreatedAt: now,
			PayloadJSON: mustMarshal(domain.StreamLifecycleEventPayload{
				Kind: domain.StreamEventKindStream,
				Stream: domain.Stream{
					ID: "sub-1", SessionID: "s-1", Role: domain.StreamRoleSubagent,
					Title: "helper", Harness: "codex", Status: domain.StreamStatusRunning, StartedAt: now,
				},
			}),
		},
		{
			Seq: 6, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindDialog, CreatedAt: now,
			PayloadJSON: mustMarshal(domain.DialogEventPayload{
				Kind: domain.StreamEventKindDialog,
				Dialog: domain.Dialog{
					RequestID: "dlg-1", SessionID: "s-1", StreamID: "s-1:root", Kind: "confirm",
					SchemaJSON: json.RawMessage(`{"type":"object"}`), PayloadJSON: json.RawMessage(`{"q":"ok?"}`),
					State: domain.DialogStatePending, CreatedAt: now,
				},
			}),
		},
		{
			Seq: 7, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindQueue, CreatedAt: now,
			PayloadJSON: mustMarshal(domain.QueueEventPayload{
				Kind: domain.StreamEventKindQueue, Action: domain.QueueActionUpdated, QueuePaused: false,
				Message: &domain.QueuedMessage{
					ID: "q-1", SessionID: "s-1", Position: 1, IntakeCommandID: "cmd-1", Version: 2,
					Text: "edited", State: domain.QueuedMessageStateQueued, CreatedAt: now, UpdatedAt: now,
				},
			}),
		},
		{
			Seq: 8, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindSession, CreatedAt: now,
			PayloadJSON: mustMarshal(domain.SessionEventPayload{
				Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated,
				Session: &domain.Session{
					ID: "s-1", Title: "Demo", Harness: "codex", WorkspaceDir: "/tmp/s-1",
					Status: domain.SessionStatusIdle, CreatedAt: now, UpdatedAt: now,
				},
			}),
		},
	}

	for _, ev := range events {
		apiEv, err := convert.StreamEventToAPI(ev)
		if err != nil {
			t.Fatalf("StreamEventToAPI(%s): %v", ev.Kind, err)
		}
		raw, err := json.Marshal(apiEv)
		if err != nil {
			t.Fatalf("marshal api event %s: %v", ev.Kind, err)
		}
		var roundTrip api.StreamEvent
		if err := json.Unmarshal(raw, &roundTrip); err != nil {
			t.Fatalf("unmarshal api event %s: %v", ev.Kind, err)
		}
		disc, err := roundTrip.Payload.Discriminator()
		if err != nil || disc != string(ev.Kind) {
			t.Fatalf("discriminator: got %q (err=%v), want %q", disc, err, ev.Kind)
		}
		if ev.Kind == domain.StreamEventKindQueue {
			qp, err := roundTrip.Payload.AsQueueEventPayload()
			if err != nil {
				t.Fatalf("AsQueueEventPayload: %v", err)
			}
			if qp.Message == nil || qp.Message.Id != "q-1" || qp.Message.Text != "edited" || qp.Message.Version != 2 {
				t.Fatalf("unexpected queue payload: %+v", qp.Message)
			}
		}
		if ev.Kind == domain.StreamEventKindSession {
			sp, err := roundTrip.Payload.AsSessionEventPayload()
			if err != nil {
				t.Fatalf("AsSessionEventPayload: %v", err)
			}
			if sp.Session == nil || sp.Session.Id != "s-1" || sp.Session.Title != "Demo" {
				t.Fatalf("unexpected session payload: %+v", sp.Session)
			}
		}
	}
}

func TestSessionSummaryToAPIAndLegacyCompatibility(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// 1. Enriched summary with explicit zero projectCount, archive policy, and result preview.
	zeroProjects := 0
	statusChangedAt := now.Add(-15 * time.Minute)
	enriched := domain.SessionSummary{
		ID:                  "s-1",
		NodeID:              "n-1",
		Title:               "Enriched",
		Harness:             "pi",
		Status:              domain.SessionStatusIdle,
		PendingDialogsCount: 0,
		QueuedCount:         1,
		QueuePaused:         true,
		Archive: &domain.ArchivePolicy{
			Revision:             42,
			RequiresConfirmation: true,
			BlockedBy:            domain.ArchiveBlockReasonDialog,
		},
		ProjectCount: &zeroProjects,
		Result: &domain.SessionResultPreview{
			TurnID: "turn-9",
			Status: domain.SessionResultStatusCompleted,
			Text:   "Done",
		},
		CreatedAt:       now,
		UpdatedAt:       now,
		StatusChangedAt: &statusChangedAt,
	}

	apiSummary := convert.SessionSummaryToAPI(enriched)
	raw, err := json.Marshal(apiSummary)
	if err != nil {
		t.Fatalf("marshal enriched api summary: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal enriched api summary map: %v", err)
	}
	if pc, ok := obj["projectCount"].(float64); !ok || pc != 0 {
		t.Fatalf("expected explicit projectCount=0 in JSON, got %#v (%s)", obj["projectCount"], raw)
	}
	if _, hasFirst := obj["firstProjectName"]; hasFirst {
		t.Fatalf("expected firstProjectName omitted when nil, got %s", raw)
	}
	if apiSummary.Archive == nil || apiSummary.Archive.Revision != 42 || !apiSummary.Archive.RequiresConfirmation ||
		apiSummary.Archive.BlockedBy == nil || *apiSummary.Archive.BlockedBy != api.ArchiveBlockReasonDialog {
		t.Fatalf("unexpected api archive policy: %+v", apiSummary.Archive)
	}
	if apiSummary.Result == nil || apiSummary.Result.TurnId != "turn-9" ||
		apiSummary.Result.Status != api.SessionResultStatusCompleted || apiSummary.Result.Text != "Done" {
		t.Fatalf("unexpected api result preview: %+v", apiSummary.Result)
	}
	if apiSummary.StatusChangedAt == nil || !apiSummary.StatusChangedAt.Equal(statusChangedAt) {
		t.Fatalf("unexpected api statusChangedAt: %v, want %v", apiSummary.StatusChangedAt, statusChangedAt)
	}

	// 2. Legacy / fallback summary omits optional enriched fields completely.
	legacyJSON := `{"ID":"s-old","NodeID":"n-old","Title":"Legacy","Harness":"codex","Status":"idle"}`
	var legacyDomain domain.SessionSummary
	if err := json.Unmarshal([]byte(legacyJSON), &legacyDomain); err != nil {
		t.Fatalf("unmarshal legacy peer summary: %v", err)
	}
	if legacyDomain.Archive != nil || legacyDomain.ProjectCount != nil || legacyDomain.FirstProjectName != nil || legacyDomain.Result != nil || legacyDomain.StatusChangedAt != nil {
		t.Fatalf("legacy peer summary should keep optional fields nil: %+v", legacyDomain)
	}
	legacyAPI := convert.SessionSummaryToAPI(legacyDomain)
	legacyRaw, err := json.Marshal(legacyAPI)
	if err != nil {
		t.Fatalf("marshal legacy api summary: %v", err)
	}
	var legacyObj map[string]any
	if err := json.Unmarshal(legacyRaw, &legacyObj); err != nil {
		t.Fatalf("unmarshal legacy api summary map: %v", err)
	}
	for _, key := range []string{"archive", "projectCount", "firstProjectName", "result", "statusChangedAt"} {
		if _, exists := legacyObj[key]; exists {
			t.Fatalf("expected %q omitted for legacy/fallback summary, got %s", key, legacyRaw)
		}
	}

	// 3. Peer round-trip preserves explicit ProjectCount == 0 and enriched fields.
	peerRaw, err := json.Marshal(enriched)
	if err != nil {
		t.Fatalf("marshal peer summary: %v", err)
	}
	var peerRoundTrip domain.SessionSummary
	if err := json.Unmarshal(peerRaw, &peerRoundTrip); err != nil {
		t.Fatalf("unmarshal peer summary: %v", err)
	}
	if peerRoundTrip.ProjectCount == nil || *peerRoundTrip.ProjectCount != 0 ||
		peerRoundTrip.Archive == nil || peerRoundTrip.Archive.Revision != 42 ||
		peerRoundTrip.Archive.BlockedBy != domain.ArchiveBlockReasonDialog ||
		peerRoundTrip.Result == nil || peerRoundTrip.Result.TurnID != "turn-9" ||
		peerRoundTrip.StatusChangedAt == nil || !peerRoundTrip.StatusChangedAt.Equal(statusChangedAt) {
		t.Fatalf("peer round-trip lost enriched fields: %+v", peerRoundTrip)
	}
}

func TestSessionArchiveRevisionAndRestoredFromArchiveConversion(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	rev := int64(9)
	withRev := convert.SessionToAPI(domain.Session{
		ID: "s-1", Title: "A", Harness: "codex", WorkspaceDir: "/tmp/s-1",
		Status: domain.SessionStatusIdle, ArchiveRevision: &rev, CreatedAt: now, UpdatedAt: now,
	})
	if withRev.ArchiveRevision == nil || *withRev.ArchiveRevision != 9 {
		t.Fatalf("ArchiveRevision = %v, want 9", withRev.ArchiveRevision)
	}
	withoutRev := convert.SessionToAPI(domain.Session{
		ID: "s-1", Title: "A", Harness: "codex", WorkspaceDir: "/tmp/s-1",
		Status: domain.SessionStatusIdle, CreatedAt: now, UpdatedAt: now,
	})
	if withoutRev.ArchiveRevision != nil {
		t.Fatalf("expected nil ArchiveRevision, got %v", *withoutRev.ArchiveRevision)
	}

	mustMarshal := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return raw
	}

	msgEv, err := convert.StreamEventToAPI(domain.StreamEvent{
		Seq: 1, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindMessage, CreatedAt: now,
		PayloadJSON: mustMarshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "user", Text: "wake", RestoredFromArchive: true,
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	mp, err := msgEv.Payload.AsMessageEventPayload()
	if err != nil || mp.RestoredFromArchive == nil || !*mp.RestoredFromArchive {
		t.Fatalf("message RestoredFromArchive = %v (err=%v), want true", mp.RestoredFromArchive, err)
	}

	queueEv, err := convert.StreamEventToAPI(domain.StreamEvent{
		Seq: 2, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindQueue, CreatedAt: now,
		PayloadJSON: mustMarshal(domain.QueueEventPayload{
			Kind: domain.StreamEventKindQueue, Action: domain.QueueActionEnqueued, QueuePaused: true, RestoredFromArchive: true,
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	qp, err := queueEv.Payload.AsQueueEventPayload()
	if err != nil || qp.RestoredFromArchive == nil || !*qp.RestoredFromArchive {
		t.Fatalf("queue RestoredFromArchive = %v (err=%v), want true", qp.RestoredFromArchive, err)
	}

	dlgEv, err := convert.StreamEventToAPI(domain.StreamEvent{
		Seq: 3, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindDialog, CreatedAt: now,
		PayloadJSON: mustMarshal(domain.DialogEventPayload{
			Kind: domain.StreamEventKindDialog, RestoredFromArchive: true,
			Dialog: domain.Dialog{
				RequestID: "d-1", SessionID: "s-1", StreamID: "s-1:root", Kind: "confirm",
				SchemaJSON: json.RawMessage(`{}`), PayloadJSON: json.RawMessage(`{}`),
				State: domain.DialogStatePending, CreatedAt: now,
			},
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	dp, err := dlgEv.Payload.AsDialogEventPayload()
	if err != nil || dp.RestoredFromArchive == nil || !*dp.RestoredFromArchive {
		t.Fatalf("dialog RestoredFromArchive = %v (err=%v), want true", dp.RestoredFromArchive, err)
	}
}

func TestNodeInfoAndInputReceiptConversion(t *testing.T) {
	supported := convert.NodeInfoToAPI(domain.NodeInfo{
		NodeID:                    "n-new",
		Name:                      "New",
		Role:                      domain.NodeRoleNode,
		State:                     domain.NodeStateOnline,
		SupportsFirstSendRecovery: true,
		SupportsGuardedDelivery:   true,
		SupportsGuardedResume:     true,
	})
	if supported.SupportsFirstSendRecovery == nil || !*supported.SupportsFirstSendRecovery {
		t.Fatalf("expected supportsFirstSendRecovery=true, got %v", supported.SupportsFirstSendRecovery)
	}
	if supported.SupportsGuardedDelivery == nil || !*supported.SupportsGuardedDelivery {
		t.Fatalf("expected supportsGuardedDelivery=true, got %v", supported.SupportsGuardedDelivery)
	}
	if supported.SupportsGuardedResume == nil || !*supported.SupportsGuardedResume {
		t.Fatalf("expected supportsGuardedResume=true, got %v", supported.SupportsGuardedResume)
	}

	var legacyDomain domain.NodeInfo
	if err := json.Unmarshal([]byte(`{"NodeID":"n-old","Name":"Old","Role":"node","State":"online"}`), &legacyDomain); err != nil {
		t.Fatalf("unmarshal legacy NodeInfo: %v", err)
	}
	if legacyDomain.SupportsFirstSendRecovery || legacyDomain.SupportsGuardedDelivery || legacyDomain.SupportsGuardedResume {
		t.Fatalf("legacy NodeInfo without fields must decode capability flags as false: %+v", legacyDomain)
	}
	legacyAPI := convert.NodeInfoToAPI(legacyDomain)
	raw, err := json.Marshal(legacyAPI)
	if err != nil {
		t.Fatalf("marshal legacy api.NodeInfo: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal legacy api.NodeInfo map: %v", err)
	}
	for _, key := range []string{"supportsFirstSendRecovery", "supportsGuardedDelivery", "supportsGuardedResume"} {
		if _, exists := obj[key]; exists {
			t.Fatalf("expected %s omitted when false, got %s", key, raw)
		}
	}

	receipt := convert.InputReceiptToAPI(domain.InputReceipt{
		SessionID:         "s-1",
		DeliveryAttemptID: "att-1",
		DeliveryState:     domain.DeliveryStateUncertain,
	})
	if receipt.SessionId != "s-1" || receipt.DeliveryAttemptId != "att-1" || receipt.DeliveryState != api.DeliveryStateUncertain {
		t.Fatalf("unexpected api.InputReceipt: %+v", receipt)
	}
}

func TestHarnessAvailability(t *testing.T) {
	for _, status := range []string{"ready", "missing", "auth_required", "unavailable", "unverified"} {
		got := convert.CapabilitiesToAPI(domain.Capabilities{Availability: status})
		if got.Availability == nil || string(*got.Availability) != status {
			t.Fatalf("lost availability %q", status)
		}
	}
	if convert.CapabilitiesToAPI(domain.Capabilities{}).Availability != nil {
		t.Fatal("legacy node reported a probe result")
	}
}

func TestCapabilitiesPermissionModeKindsConversion(t *testing.T) {
	converted := convert.CapabilitiesToAPI(domain.Capabilities{
		Harness:         "agy",
		PermissionModes: []string{"auto", "accept-edits", "full-readonly", "default", "plan", "zavod-auto-approve"},
		PermissionModeKinds: map[string]domain.PermissionModeKind{
			"default":            domain.PermissionModeKindManual,
			"accept-edits":       domain.PermissionModeKindAcceptEdits,
			"auto":               domain.PermissionModeKindAutomatic,
			"zavod-auto-approve": domain.PermissionModeKindZavodAutoApprove,
			"plan":               domain.PermissionModeKindPlan,
			"full-readonly":      domain.PermissionModeKind("invented"),
			"not-listed":         domain.PermissionModeKindUnrestricted,
			"":                   domain.PermissionModeKindManual,
		},
	})
	got := converted.PermissionModeKinds
	if len(got) != 5 ||
		got["zavod-auto-approve"] != api.PermissionModeKindZavodAutoApprove ||
		got["default"] != api.PermissionModeKindManual ||
		got["accept-edits"] != api.PermissionModeKindAcceptEdits ||
		got["auto"] != api.PermissionModeKindAutomatic ||
		got["plan"] != api.PermissionModeKindPlan {
		t.Fatalf("unexpected converted permissionModeKinds: %+v", got)
	}

	legacyAPI := convert.CapabilitiesToAPI(domain.Capabilities{
		Harness:         "codex",
		PermissionModes: []string{"on-request", "never"},
	})
	rawLegacy, err := json.Marshal(legacyAPI)
	if err != nil {
		t.Fatalf("marshal legacy api.Capabilities: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(rawLegacy, &obj); err != nil {
		t.Fatalf("unmarshal legacy api.Capabilities: %v", err)
	}
	if _, exists := obj["permissionModeKinds"]; exists {
		t.Fatalf("expected permissionModeKinds omitted for legacy capabilities, got %s", rawLegacy)
	}
	for _, field := range []string{"defaultModelId", "defaultThinkingLevel", "defaultServiceTier", "defaultPermissionMode"} {
		if _, exists := obj[field]; exists {
			t.Fatalf("expected %s omitted when empty, got %s", field, rawLegacy)
		}
	}

	withDefaults := convert.CapabilitiesToAPI(domain.Capabilities{
		Harness:               "codex",
		DefaultModelID:        "gpt-6.2-sol",
		DefaultThinkingLevel:  "high",
		DefaultServiceTier:    "priority",
		DefaultPermissionMode: "auto",
		Models: []domain.ModelInfo{
			{
				ID:                 "gpt-6.2-sol",
				DisplayName:        "GPT-6.2-Sol",
				Provider:           "openai-codex",
				ThinkingLevels:     []string{"medium", "high"},
				DefaultServiceTier: "default",
				ServiceTiers: []domain.ServiceTierOption{
					{ID: "priority", Name: "Fast", Description: "2x speed"},
					{ID: "ultrafast", Name: "Ultrafast"},
				},
			},
		},
	})
	if withDefaults.DefaultModelId == nil || *withDefaults.DefaultModelId != "gpt-6.2-sol" ||
		withDefaults.DefaultThinkingLevel == nil || *withDefaults.DefaultThinkingLevel != "high" ||
		withDefaults.DefaultServiceTier == nil || *withDefaults.DefaultServiceTier != "priority" ||
		withDefaults.DefaultPermissionMode == nil || *withDefaults.DefaultPermissionMode != "auto" {
		t.Fatalf("unexpected converted capability defaults: %+v", withDefaults)
	}
	if len(withDefaults.Models) != 1 || len(withDefaults.Models[0].ServiceTiers) != 2 ||
		withDefaults.Models[0].Provider == nil || *withDefaults.Models[0].Provider != "openai-codex" ||
		withDefaults.Models[0].DefaultServiceTier == nil || *withDefaults.Models[0].DefaultServiceTier != "default" ||
		withDefaults.Models[0].ServiceTiers[0].Id != "priority" ||
		withDefaults.Models[0].ServiceTiers[0].Name != "Fast" ||
		withDefaults.Models[0].ServiceTiers[0].Description == nil || *withDefaults.Models[0].ServiceTiers[0].Description != "2x speed" ||
		withDefaults.Models[0].ServiceTiers[1].Description != nil {
		t.Fatalf("unexpected converted model serviceTiers: %+v", withDefaults.Models)
	}

	sessAPI := convert.SessionToAPI(domain.Session{
		ID:          "s-tier",
		Harness:     "codex",
		ServiceTier: "ultrafast",
	})
	if sessAPI.ServiceTier == nil || *sessAPI.ServiceTier != "ultrafast" {
		t.Fatalf("SessionToAPI ServiceTier = %v, want ultrafast", sessAPI.ServiceTier)
	}

	rawTurnPayload, err := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusStarted,
		RuntimeSettings: &domain.RuntimeSettings{
			Launch: &domain.ExecutionSettings{Harness: "codex", ServiceTier: "default"},
			Sent:   &domain.ExecutionSettings{ModelID: "gpt-6.2-sol", ServiceTier: "priority"},
		},
	})
	if err != nil {
		t.Fatalf("marshal turn event: %v", err)
	}
	evAPI, err := convert.StreamEventToAPI(domain.StreamEvent{
		Seq:         1,
		SessionID:   "s-tier",
		StreamID:    "s-tier:root",
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: rawTurnPayload,
	})
	if err != nil {
		t.Fatalf("StreamEventToAPI: %v", err)
	}
	rawEvAPI, err := json.Marshal(evAPI)
	if err != nil {
		t.Fatalf("marshal api.StreamEvent: %v", err)
	}
	if !strings.Contains(string(rawEvAPI), `"serviceTier":"default"`) || !strings.Contains(string(rawEvAPI), `"serviceTier":"priority"`) {
		t.Fatalf("expected serviceTier in converted runtimeSettings, got %s", rawEvAPI)
	}
}

func TestDialogToAPIExactNumericSidecar(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	schema := json.RawMessage(`{
		"type":"object",
		"required":["decision"],
		"properties":{"decision":{"anyOf":[
			{"const":"accept","x-zavod-option":{"kind":"allow_once"}},
			{"const":{"limit":1.0,"z":"ok"},"x-zavod-option":{"kind":"unknown"}},
			{"const":{"limit":1,"z":"ok"},"x-zavod-option":{"kind":"unknown"}},
			{"const":{"id":9007199254740993},"x-zavod-option":{"kind":"unknown"}},
			{"const":{"id":9007199254740992},"x-zavod-option":{"kind":"unknown"}}
		]}},
		"x-zavod-permission":{"command":"curl https://example.com"}
	}`)
	payload := json.RawMessage(`{
		"availableDecisions":[
			"accept",
			{"z":"ok","limit":1.0},
			{"z":"ok","limit":1},
			{"id":9007199254740993},
			{"id":9007199254740992}
		]
	}`)
	answer := json.RawMessage(`{"decision":{"z":"ok","limit":1.0}}`)

	got := convert.DialogToAPI(domain.Dialog{
		RequestID:   "req-num-1",
		SessionID:   "sess-1",
		StreamID:    "root",
		Kind:        "confirm",
		SchemaJSON:  schema,
		PayloadJSON: payload,
		State:       domain.DialogStateAnswered,
		AnswerJSON:  answer,
		CreatedAt:   now,
	})

	wantSidecar := map[string]string{
		"1": `{"limit":1.0,"z":"ok"}`,
		"2": `{"limit":1,"z":"ok"}`,
		"3": `{"id":9007199254740993}`,
		"4": `{"id":9007199254740992}`,
	}
	if len(got.PermissionDecisionExactJson) != len(wantSidecar) {
		t.Fatalf("sidecar = %+v, want %+v", got.PermissionDecisionExactJson, wantSidecar)
	}
	for k, want := range wantSidecar {
		if got.PermissionDecisionExactJson[k] != want {
			t.Fatalf("sidecar[%s] = %q, want %q", k, got.PermissionDecisionExactJson[k], want)
		}
	}
	if got.AnswerExactJson == nil || *got.AnswerExactJson != `{"decision":{"limit":1.0,"z":"ok"}}` {
		t.Fatalf("AnswerExactJson = %v, want exact canonical JSON", got.AnswerExactJson)
	}

	// Mismatch (1.0 vs 1) and duplicate numeric entries are excluded from sidecar.
	mismatch := convert.DialogToAPI(domain.Dialog{
		RequestID: "req-num-mismatch",
		SessionID: "sess-1",
		StreamID:  "root",
		Kind:      "confirm",
		SchemaJSON: json.RawMessage(`{
			"type":"object",
			"required":["decision"],
			"properties":{"decision":{"anyOf":[
				{"const":"accept","x-zavod-option":{"kind":"allow_once"}},
				{"const":{"limit":1.0},"x-zavod-option":{"kind":"unknown"}},
				{"const":{"dup":2.0},"x-zavod-option":{"kind":"unknown"}},
				{"const":{"dup":2.0},"x-zavod-option":{"kind":"unknown"}}
			]}},
			"x-zavod-permission":{"command":"curl https://example.com"}
		}`),
		PayloadJSON: json.RawMessage(`{"availableDecisions":["accept",{"limit":1},{"dup":2.0}]}`),
		State:       domain.DialogStatePending,
		CreatedAt:   now,
	})
	if len(mismatch.PermissionDecisionExactJson) != 0 {
		t.Fatalf("expected empty sidecar on mismatch/duplicate, got %+v", mismatch.PermissionDecisionExactJson)
	}

	// Super-representable number (1e400) does not drop schema/payload or coerce to null.
	overflow := convert.DialogToAPI(domain.Dialog{
		RequestID: "req-num-overflow",
		SessionID: "sess-1",
		StreamID:  "root",
		Kind:      "confirm",
		SchemaJSON: json.RawMessage(`{
			"type":"object",
			"required":["decision"],
			"properties":{"decision":{"anyOf":[
				{"const":{"limit":1e400},"x-zavod-option":{"kind":"unknown"}}
			]}},
			"x-zavod-permission":{"command":"curl https://example.com"}
		}`),
		PayloadJSON: json.RawMessage(`{"availableDecisions":[{"limit":1e400}]}`),
		State:       domain.DialogStatePending,
		CreatedAt:   now,
	})
	if overflow.PermissionDecisionExactJson["0"] != `{"limit":1e400}` {
		t.Fatalf("overflow sidecar = %+v, want 1e400", overflow.PermissionDecisionExactJson)
	}
	if rawOverflow, err := json.Marshal(overflow); err != nil || !json.Valid(rawOverflow) {
		t.Fatalf("marshal overflow dialog failed: err=%v raw=%s", err, rawOverflow)
	}
}

func TestManualPipelineRefinesPending(t *testing.T) {
	for _, state := range []domain.ChangeRequestCIState{
		domain.ChangeRequestCIStateManual, domain.ChangeRequestCIStateManualClean, domain.ChangeRequestCIStateManualWarning,
	} {
		got := convert.ChangeRequestToAPI(domain.ChangeRequest{CIState: state})
		if got.CiState != "pending" || got.CiManualState == nil || string(*got.CiManualState) != string(state) {
			t.Fatalf("manual pipeline %s: %+v", state, got)
		}
	}
	got := convert.ChangeRequestToAPI(domain.ChangeRequest{CIState: domain.ChangeRequestCIStatePending})
	if got.CiState != "pending" || got.CiManualState != nil {
		t.Fatalf("queued pipeline: %+v", got)
	}
}

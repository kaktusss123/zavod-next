package convert_test

import (
	"encoding/json"
	"fmt"
	"net/http"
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

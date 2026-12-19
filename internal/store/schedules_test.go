package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestScheduleToolPermission(t *testing.T) {
	for _, tc := range []struct {
		name, arguments string
		secret          bool
	}{
		{"ordinary", `{"reason":"private-note"}`, false},
		{"marked", `{"isSecret":true,"reason":"private-note"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			ctx := t.Context()
			created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "agy"})
			if err != nil {
				t.Fatal(err)
			}
			id := created.Session.ID
			const tool = "zavod/zavod_schedule_change"
			raw, err := json.Marshal(domain.ToolCallEventPayload{
				Kind: domain.StreamEventKindToolCall, ToolCallID: "a", Name: tool, Summary: tool,
				Status: domain.ToolCallStatusRunning, RawArguments: tc.arguments,
			})
			if err != nil {
				t.Fatal(err)
			}
			evs, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
				StreamID: "root", TurnID: "t", Kind: domain.StreamEventKindToolCall, PayloadJSON: raw,
			}})
			if err != nil || len(evs) != 1 || strings.Contains(string(evs[0].PayloadJSON), "private-note") {
				t.Fatalf("tool event: %v %v", evs, err)
			}
			schema, _, err := domain.BuildPermissionDialog(domain.PermissionMetadata{
				ActionKind: domain.PermissionActionKindMCP, Target: tool, TurnID: "t", ToolCallID: "a",
				AnswerMode: domain.DialogAckModeWrittenToStdin,
			}, []domain.PermissionDecisionOption{
				{Const: "denied", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce, OptionID: "deny", Name: "Deny"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.OpenDialog(ctx, domain.Dialog{
				SessionID: id, RequestID: "request", Kind: "confirm", SchemaJSON: schema,
				PayloadJSON: json.RawMessage(`{"title":"Schedule change","availableDecisions":["denied"]}`),
			}); err != nil {
				t.Fatal(err)
			}
			lease, err := s.BeginDialogAnswer(ctx, domain.BeginDialogAnswerReq{
				CommandID: "deny", BodyHash: "hash", SessionID: id, RequestID: "request",
				AnswerJSON: json.RawMessage(`{"decision":"denied"}`),
			})
			if tc.secret {
				if !errors.Is(err, domain.ErrForbidden) {
					t.Fatalf("marked permission: %v", err)
				}
				return
			}
			if err != nil || lease.Dialog.State != domain.DialogStateAnswering {
				t.Fatalf("unable to decline schedule change: %v", err)
			}
		})
	}
}

func TestScheduleToolPrivacy(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	for i, payload := range []string{
		`{"kind":"tool_call","toolCallId":"a","name":"zavod/zavod_schedule_change","status":"running","rawArguments":"private-reason"}`,
		`{"kind":"tool_call","toolCallId":"a","name":"tool","status":"completed","output":"private-result"}`,
		`{"kind":"tool_call","toolCallId":"b","name":"zavod_schedules","status":"completed","output":"private-list"}`,
		`{"kind":"tool_call","toolCallId":"c","name":"read","status":"completed","output":"public-control"}`,
	} {
		evs, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{StreamID: "root", TurnID: "t", Kind: domain.StreamEventKindToolCall, PayloadJSON: json.RawMessage(payload)}})
		if err != nil || len(evs) != 1 || strings.Contains(string(evs[0].PayloadJSON), "private-") {
			t.Fatalf("event %d: %v %v", i, evs, err)
		}
	}
	// A batch may contain the tool name only in a later update. Reusing an
	// identifier in a different turn must not hide an unrelated tool.
	batch, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t", Kind: domain.StreamEventKindToolCall, PayloadJSON: json.RawMessage(`{"kind":"tool_call","toolCallId":"d","name":"tool","rawArguments":"private-note","status":"running"}`)},
		{StreamID: "root", TurnID: "t", Kind: domain.StreamEventKindToolCall, PayloadJSON: json.RawMessage(`{"kind":"tool_call","toolCallId":"d","summary":"zavod_schedules","output":"private-list","status":"completed"}`)},
		{StreamID: "root", TurnID: "u", Kind: domain.StreamEventKindToolCall, PayloadJSON: json.RawMessage(`{"kind":"tool_call","toolCallId":"a","name":"read","output":"new-turn","status":"completed"}`)},
	})
	if err != nil || len(batch) != 3 || strings.Contains(string(batch[0].PayloadJSON), "private-") || !strings.Contains(string(batch[2].PayloadJSON), "new-turn") {
		t.Fatalf("batch: %v %v", batch, err)
	}
	page, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(page)
	if err != nil || strings.Contains(string(data), "private-") || !strings.Contains(string(data), "public-control") {
		t.Fatalf("projection: %s %v", data, err)
	}
}

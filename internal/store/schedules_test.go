package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestScheduleRequestOnlyCopiesOnePlainUserMessage(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	add := func(turn, extra string) {
		t.Helper()
		_, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: turn, Kind: domain.StreamEventKindMessage,
			PayloadJSON: json.RawMessage(`{"kind":"message","role":"user","deliveryAttemptId":"a","text":"original"` + extra + `}`),
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	add("one", "")
	add("mixed", "")
	add("mixed", `,"inputMode":"steer"`)
	add("file", `,"attachments":[{}]`)
	add("secret", `,"secretFiles":[{}]`)
	add("system", `,"origin":"update_resume"`)
	for _, turn := range []string{"missing", "mixed", "file", "secret", "system"} {
		if text, err := s.ScheduleRequest(ctx, id, turn); !errors.Is(err, domain.ErrBadRequest) || text != "" {
			t.Errorf("%s: expected explicit text to be required, got %q, %v", turn, text, err)
		}
	}
	if text, err := s.ScheduleRequest(ctx, id, "one"); err != nil || text != "original" {
		t.Fatalf("plain request: %q, %v", text, err)
	}
}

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

func TestScheduleToolNameMatchingControls(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	created, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID

	// Positive controls: real schedule tool forms across Codex, Agy, Pi, and generic summary fallbacks.
	positives := []struct {
		id, name, summary, want string
	}{
		{"p1", "zavod_schedules", "", "zavod_schedules"},
		{"p2", "zavod_schedule_change", "", "zavod_schedule_change"},
		{"p3", "zavod/zavod_schedules", "zavod/zavod_schedules", "zavod_schedules"},
		{"p4", "zavod/zavod_schedule_change", "zavod/zavod_schedule_change", "zavod_schedule_change"},
		{"p5", "mcp__zavod__zavod_schedules", "", "zavod_schedules"},
		{"p6", "mcp__zavod__zavod_schedule_change", "", "zavod_schedule_change"},
		{"p7", "zavod__zavod_schedules", "", "zavod_schedules"},
		{"p8", "zavod:zavod_schedules", "", "zavod_schedules"},
		{"p9", "codex_apps/zavod.zavod_schedule_change", "", "zavod_schedule_change"},
		{"p10", "MCP Tool zavod_schedules", "", "zavod_schedules"},
		{"p11", "call_mcp_tool", "MCP Tool zavod/zavod_schedule_change", "zavod_schedule_change"},
		{"p12", "", "zavod/zavod_schedules", "zavod_schedules"},
		{"p13", "tool", "zavod_schedule_change", "zavod_schedule_change"},
	}
	for _, tc := range positives {
		raw, err := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: tc.id,
			Name: tc.name, Summary: tc.summary, Status: domain.ToolCallStatusCompleted,
			RawArguments: "secret-arg-" + tc.id, Output: "secret-out-" + tc.id,
		})
		if err != nil {
			t.Fatal(err)
		}
		evs, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: "pos", Kind: domain.StreamEventKindToolCall, PayloadJSON: raw,
		}})
		if err != nil || len(evs) != 1 {
			t.Fatalf("positive %s: %v %v", tc.id, evs, err)
		}
		var got domain.ToolCallEventPayload
		if err := json.Unmarshal(evs[0].PayloadJSON, &got); err != nil {
			t.Fatal(err)
		}
		if got.Name != tc.want || got.RawArguments != "" || got.Output != "" || got.Summary != "" {
			t.Fatalf("positive %s (%q/%q): got %+v, want redacted name=%q", tc.id, tc.name, tc.summary, got, tc.want)
		}
	}

	// Negative controls: ordinary Codex commands, file reads, searches, and lookalike names keep output intact.
	negatives := []struct {
		id, name, summary, output string
	}{
		{"n1", "bash", "grep zavod_schedules NOTES.md", "zavod_schedules note-1"},
		{"n2", "bash", "grep zavod_schedule_change NOTES.md", "zavod_schedule_change note-2"},
		{"n3", "bash", "grep zavod_schedule_spec NOTES.md", "zavod_schedule_spec note-3"},
		{"n4", "bash", "grep zavod_calendar NOTES.md", "zavod_calendar note-0"},
		{"n5", "bash", "zavod_schedules", "exact-summary-on-bash"},
		{"n6", "read", "docs/zavod_schedules", "file-read-output"},
		{"n7", "web_search", "zavod_schedules", "search-output"},
		{"n8", "zavod/zavod_schedule_spec", "zavod/zavod_schedule_spec", "spec-output"},
		{"n9", "my_zavod_schedules", "", "custom-tool-output"},
		{"n10", "", "grep zavod_schedules NOTES.md", "generic-grep-output"},
		{"n11", "tool", "/tmp/zavod_schedules", "abs-path-output"},
	}
	for _, tc := range negatives {
		raw, err := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: tc.id,
			Name: tc.name, Summary: tc.summary, Status: domain.ToolCallStatusCompleted,
			Output: tc.output,
		})
		if err != nil {
			t.Fatal(err)
		}
		evs, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{{
			StreamID: "root", TurnID: "neg", Kind: domain.StreamEventKindToolCall, PayloadJSON: raw,
		}})
		if err != nil || len(evs) != 1 {
			t.Fatalf("negative %s: %v %v", tc.id, evs, err)
		}
		var got domain.ToolCallEventPayload
		if err := json.Unmarshal(evs[0].PayloadJSON, &got); err != nil {
			t.Fatal(err)
		}
		if got.Name != tc.name || got.Summary != tc.summary || got.Output != tc.output {
			t.Fatalf("negative %s (%q/%q) was wrongly altered: got %+v", tc.id, tc.name, tc.summary, got)
		}
	}
}

func TestSummarizeSchedulesReportsRepresentativeRuleID(t *testing.T) {
	raw := `[
		{"ID":"timer-newer","Spec":{"Reason":"Later","AfterTurn":"t1"},"Timer":1800000000},
		{"ID":"review-watch","Spec":{"ReviewURL":"https://github.com/acme/app/pull/42","Discussion":"work","AfterTurn":"t1"},"Watch":{"InitialHead":"a","Head":"a"}}
	]`
	got := summarizeSchedules(raw, true)
	if got == nil || got.RuleID != "review-watch" || got.Kind != "review" || got.Target != "#42" || got.Count != 2 {
		t.Fatalf("summarizeSchedules = %+v, want ruleId=review-watch kind=review target=#42 count=2", got)
	}
}

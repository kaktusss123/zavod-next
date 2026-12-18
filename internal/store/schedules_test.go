package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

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
	page, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(page)
	if err != nil || strings.Contains(string(data), "private-") || !strings.Contains(string(data), "public-control") {
		t.Fatalf("projection: %s %v", data, err)
	}
}

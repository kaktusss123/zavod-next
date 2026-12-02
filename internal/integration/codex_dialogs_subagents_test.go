package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func writeNativeFormsAndChildren(writeFrame func(any), threadID string, requestID json.RawMessage) {
	const turnID = "native-form-turn"
	writeFrame(map[string]any{
		"id":     requestID,
		"result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}},
	})
	item := func(method, id, tool, status string, children []string, states map[string]map[string]string) {
		writeFrame(map[string]any{
			"method": method,
			"params": map[string]any{
				"threadId": threadID, "turnId": turnID,
				"item": map[string]any{
					"id": id, "type": "collabAgentToolCall", "tool": tool, "status": status, "senderThreadId": threadID,
					"receiverThreadIds": children, "agentsStates": states,
				},
			},
		})
	}
	item("item/started", "spawn-a", "spawnAgent", "inProgress", []string{"child-a"}, map[string]map[string]string{"child-a": {"status": "pendingInit"}})
	item("item/completed", "spawn-a", "spawnAgent", "completed", []string{"child-a"}, map[string]map[string]string{"child-a": {"status": "running"}})
	item("item/completed", "spawn-b", "spawnAgent", "completed", []string{"child-b"}, map[string]map[string]string{"child-b": {"status": "pendingInit"}})
	item("item/completed", "wait", "wait", "completed", []string{"child-a", "child-b"}, map[string]map[string]string{
		"child-a": {"status": "running"},
		"child-b": {"status": "errored"},
	})
	item("item/completed", "wait-error", "wait", "failed", []string{"child-a", "child-b"}, map[string]map[string]string{})
	writeFrame(map[string]any{
		"method": "thread/started",
		"params": map[string]any{"thread": map[string]any{"id": "child-c", "parentThreadId": threadID}},
	})
	writeFrame(map[string]any{
		"method": "turn/completed",
		"params": map[string]any{
			"threadId": "child-c",
			"turn":     map[string]any{"id": "child-c-turn", "status": "completed"},
		},
	})
	item("item/completed", "spawn-c", "spawnAgent", "completed", []string{"child-c"}, map[string]map[string]string{
		"child-c": {"status": "pendingInit"},
	})
	item("item/completed", "resume-c", "resumeAgent", "completed", []string{"child-c"}, map[string]map[string]string{
		"child-c": {"status": "running"},
	})
	writeFrame(map[string]any{
		"id": "patch", "method": "item/fileChange/requestApproval",
		"params": map[string]any{"threadId": threadID, "turnId": turnID, "itemId": "patch-1", "startedAtMs": 1, "reason": "Update report"},
	})
	writeFrame(map[string]any{
		"id": "form", "method": "mcpServer/elicitation/request",
		"params": map[string]any{
			"threadId": threadID, "turnId": turnID, "mode": "form", "serverName": "tracker", "message": "Select project",
			"requestedSchema": json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","minLength":1},"count":{"type":"integer","minimum":1},"colors":{"type":"array","items":{"anyOf":[{"const":"red","title":"Red"},{"const":"blue","title":"Blue"}]},"minItems":1},"notify":{"type":"boolean"}},"required":["name","count"]}`),
		},
	})
}

func TestCodexNativeFormAndLiveSubagentStream(t *testing.T) {
	ctx := context.Background()
	st, eng, baseURL, cleanup := startCodexHTTPNode(t, "native_forms_and_children", nil)
	defer cleanup()
	sessionID := createInputSession(t, ctx, eng)
	sub, err := eng.SubscribeSession(ctx, sessionID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if initial := sub.Initial().Snapshot; initial == nil || len(initial.Streams) != 1 {
		t.Fatalf("expected just the root stream before input, got %+v", initial)
	}

	result, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		SessionID: sessionID, CommandID: "start", Mode: domain.InputModeSend, Text: "Prepare report",
	})
	if err != nil || result.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("start: %+v, %v", result, err)
	}

	changes := map[string][]domain.Stream{}
	calls := map[string]domain.ToolCallEventPayload{}
	dialogs := map[string]domain.Dialog{}
	for len(dialogs) < 2 {
		event := nextCodexSessionEvent(t, sub)
		switch event.Kind {
		case domain.StreamEventKindStream:
			var payload domain.StreamLifecycleEventPayload
			if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			child := payload.Stream
			changes[child.ID] = append(changes[child.ID], child)
		case domain.StreamEventKindToolCall:
			var payload domain.ToolCallEventPayload
			if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			calls[payload.ToolCallID] = payload
		case domain.StreamEventKindDialog:
			var payload domain.DialogEventPayload
			if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
				t.Fatal(err)
			}
			dialogs[payload.Dialog.Kind] = payload.Dialog
		}
	}

	a := changes["child-a"]
	b := changes["child-b"]
	if len(a) != 1 || a[0].Status != domain.StreamStatusRunning || a[0].FinishedAt != nil ||
		a[0].ParentToolCallID != "spawn-a" || a[0].ParentStreamID != sessionID+":root" {
		t.Fatalf("live child-a must stay active and linked to spawn-a, got %+v", a)
	}
	if len(b) != 2 || b[0].Status != domain.StreamStatusRunning || b[1].Status != domain.StreamStatusFailed ||
		b[1].FinishedAt == nil || b[1].ParentToolCallID != "spawn-b" || b[0].StartedAt != b[1].StartedAt {
		t.Fatalf("live child-b must record its own failure, got %+v", b)
	}
	c := changes["child-c"]
	if len(c) != 4 || c[0].Status != domain.StreamStatusRunning || c[1].Status != domain.StreamStatusCompleted ||
		c[1].FinishedAt == nil || c[2].Status != domain.StreamStatusCompleted || c[2].FinishedAt == nil ||
		!c[2].FinishedAt.Equal(*c[1].FinishedAt) || c[2].ParentToolCallID != "spawn-c" ||
		c[3].Status != domain.StreamStatusRunning || c[3].FinishedAt != nil || c[3].ParentToolCallID != "spawn-c" {
		t.Fatalf("late spawn receipt must only link the completed child until an explicit resume, got %+v", c)
	}
	if calls["spawn-a"].Status != domain.ToolCallStatusCompleted || calls["spawn-a"].ChildStreamID != "child-a" ||
		calls["wait"].Status != domain.ToolCallStatusCompleted || calls["wait-error"].Status != domain.ToolCallStatusFailed {
		t.Fatalf("bad tool call status or child link: %+v", calls)
	}

	form, patch := dialogs[domain.DialogKindMCPElicitation], dialogs["confirm"]
	if form.RequestID == "" || patch.RequestID == "" {
		t.Fatalf("missing form or patch approval: %+v", dialogs)
	}
	respond := func(dialog domain.Dialog, commandID, body string, want int) {
		t.Helper()
		status, raw := httpJSON(t, http.MethodPost,
			fmt.Sprintf("%s/api/nodes/local/sessions/%s/dialogs/%s", baseURL, sessionID, dialog.RequestID),
			commandID, json.RawMessage(`{"answer":`+body+`}`))
		if status != want {
			t.Fatalf("dialog response %s: got HTTP %d (%s), want %d", body, status, raw, want)
		}
	}
	for i, invalid := range []string{
		`{"decision":"accept"}`,
		`{"action":"accept","content":{"name":"Docs","count":1.5}}`,
		`{"action":"accept","content":{"name":"Docs","count":0}}`,
		`{"action":"accept","content":{"name":"Docs","count":1,"colors":["purple"]}}`,
		`{"action":"accept","content":{"name":"Docs","count":1,"notify":"false"}}`,
	} {
		respond(form, fmt.Sprintf("form-invalid-%d", i), invalid, http.StatusBadRequest)
	}
	snapshot, err := st.ReadSessionSnapshot(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, dialog := range snapshot.Dialogs {
		if dialog.State != domain.DialogStatePending || len(dialog.AnswerJSON) != 0 {
			t.Fatalf("invalid input reached durable dialog transition: %+v", dialog)
		}
	}
	respond(patch, "patch-session", `{"decision":"acceptForSession"}`, http.StatusOK)
	respond(form, "form-accepted", `{"action":"accept","content":{"name":"Docs","count":2,"colors":["red"],"notify":false}}`, http.StatusOK)

	for {
		event := nextCodexSessionEvent(t, sub)
		if event.Kind != domain.StreamEventKindStream {
			continue
		}
		var payload domain.StreamLifecycleEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if stream := payload.Stream; stream.ID != "child-a" || stream.Status != domain.StreamStatusCompleted ||
			stream.FinishedAt == nil || stream.ParentToolCallID != "spawn-a" || stream.StartedAt != a[0].StartedAt {
			t.Fatalf("genuine child completion should update the existing stream: %+v", stream)
		}
		snapshot, err := st.ReadSessionSnapshot(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		for _, stream := range snapshot.Streams {
			if stream.ID == "child-a" && stream.Status == payload.Stream.Status && stream.FinishedAt.Equal(*payload.Stream.FinishedAt) {
				return
			}
		}
		t.Fatalf("published stream event does not match committed snapshot: %+v", snapshot.Streams)
	}
}

func nextCodexSessionEvent(t *testing.T, sub domain.SessionSubscription) domain.StreamEvent {
	t.Helper()
	select {
	case event, ok := <-sub.Events():
		if !ok {
			t.Fatal("subscription closed")
		}
		return event
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for live Codex event")
		return domain.StreamEvent{}
	}
}

package domain

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestNewLaunchRuntimeSettings(t *testing.T) {
	t.Parallel()

	spec := LaunchSpec{
		SessionID:       "sess-1",
		LaunchAttemptID: 42,
		Harness:         " codex ",
		ModelID:         " gpt-5.4 ",
		ThinkingLevel:   "",
		PermissionMode:  "manual",
	}
	want := &RuntimeSettings{
		Launch: &ExecutionSettings{
			Harness:        " codex ",
			ModelID:        " gpt-5.4 ",
			PermissionMode: "manual",
		},
	}

	got := NewLaunchRuntimeSettings(spec)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NewLaunchRuntimeSettings() = %+v, want %+v", got, want)
	}

	raw, err := json.Marshal(TurnEventPayload{
		Kind:            StreamEventKindTurn,
		Status:          TurnStatusStarted,
		RuntimeSettings: got,
	})
	if err != nil {
		t.Fatalf("marshal TurnEventPayload: %v", err)
	}
	var decoded struct {
		RuntimeSettings map[string]any `json:"runtimeSettings"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal TurnEventPayload: %v", err)
	}
	for _, forbidden := range []string{"sent", "observed", "scope", "launchAttemptId"} {
		if _, exists := decoded.RuntimeSettings[forbidden]; exists {
			t.Fatalf("unexpected key %q in runtimeSettings JSON: %s", forbidden, raw)
		}
	}
	launchJSON, _ := decoded.RuntimeSettings["launch"].(map[string]any)
	for _, omitted := range []string{"thinkingLevel", "provider"} {
		if _, exists := launchJSON[omitted]; exists {
			t.Fatalf("unexpected empty key %q in launch JSON: %s", omitted, raw)
		}
	}

	got.Launch.ModelID = "mutated"
	got.Sent = &ExecutionSettings{ModelID: "sent-model"}
	if again := NewLaunchRuntimeSettings(spec); !reflect.DeepEqual(again, want) {
		t.Fatalf("second NewLaunchRuntimeSettings() = %+v, want %+v", again, want)
	}
}

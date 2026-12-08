package api_test

import (
	"encoding/json"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestSubmitInputRequestRejectsGuardedSteerFields(t *testing.T) {
	t.Parallel()

	rejected := []struct {
		name string
		raw  string
	}{
		{"expectedTurnId", `{"mode":"steer","expectedTurnId":"turn-1","text":"misaddressed"}`},
		{"expectedTurnId uppercase", `{"mode":"steer","EXPECTEDTURNID":"turn-1","text":"misaddressed"}`},
		{"expectedTurnId null", `{"mode":"steer","expectedTurnId":null,"text":"misaddressed"}`},
		{"expectedTurnId empty", `{"mode":"steer","expectedTurnId":"","text":"misaddressed"}`},
		{"queuedMessage", `{"mode":"steer","queuedMessage":{"id":"m-1","version":1},"text":""}`},
		{"queuedMessage mixed case", `{"mode":"steer","QueuedMessage":{"id":"m-1","version":1},"text":""}`},
		{"queuedMessage null", `{"mode":"steer","queuedMessage":null,"text":"misaddressed"}`},
	}
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			var req api.SubmitInputRequest
			if err := json.Unmarshal([]byte(tc.raw), &req); err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.raw, req)
			}
		})
	}

	accepted := []struct {
		name     string
		raw      string
		wantMode api.InputMode
		wantText string
	}{
		{"legacy steer", `{"mode":"steer","text":"ok"}`, api.InputModeSteer, "ok"},
		{"legacy queue with unknown field", `{"mode":"queue","text":"queued","extraField":{"a":1}}`, api.InputModeQueue, "queued"},
	}
	for _, tc := range accepted {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			var req api.SubmitInputRequest
			if err := json.Unmarshal([]byte(tc.raw), &req); err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.raw, err)
			}
			if req.Mode != tc.wantMode || req.Text != tc.wantText {
				t.Fatalf("decoded = %+v, want mode=%q text=%q", req, tc.wantMode, tc.wantText)
			}
		})
	}
}

func TestSteerSessionRequestRejectsContradictoryMode(t *testing.T) {
	t.Parallel()

	rejected := []struct {
		name string
		raw  string
	}{
		{"mode queue", `{"mode":"queue","expectedTurnId":"turn-1","text":"hi"}`},
		{"mode send", `{"mode":"send","expectedTurnId":"turn-1","text":"hi"}`},
		{"mode uppercase queue", `{"MODE":"queue","expectedTurnId":"turn-1","text":"hi"}`},
		{"mode empty", `{"mode":"","expectedTurnId":"turn-1","text":"hi"}`},
		{"mode null", `{"mode":null,"expectedTurnId":"turn-1","text":"hi"}`},
		{"mode non-string", `{"mode":1,"expectedTurnId":"turn-1","text":"hi"}`},
	}
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			var req api.SteerSessionRequest
			if err := json.Unmarshal([]byte(tc.raw), &req); err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.raw, req)
			}
		})
	}

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"mode omitted", `{"expectedTurnId":"turn-1","text":"hi"}`},
		{"mode steer", `{"mode":"steer","expectedTurnId":"turn-1","text":"hi"}`},
		{"unknown extra field", `{"expectedTurnId":"turn-1","text":"hi","extra":true}`},
	} {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			var req api.SteerSessionRequest
			if err := json.Unmarshal([]byte(tc.raw), &req); err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.raw, err)
			}
			if req.ExpectedTurnId != "turn-1" || req.Text == nil || *req.Text != "hi" {
				t.Fatalf("unexpected decoded steer request: %+v", req)
			}
		})
	}
}

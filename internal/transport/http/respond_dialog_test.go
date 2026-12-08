package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

type stubRespondDialogEngine struct {
	domain.EngineService
	lastCmd domain.RespondDialogCmd
}

func (s *stubRespondDialogEngine) RespondDialog(_ context.Context, cmd domain.RespondDialogCmd) (domain.RespondDialogResult, error) {
	s.lastCmd = cmd
	return domain.RespondDialogResult{
		CommandID: cmd.CommandID,
		RequestID: cmd.RequestID,
		State:     domain.DialogStateAnswered,
	}, nil
}

func TestRespondDialogAnswerAndExactAnswerJSON(t *testing.T) {
	eng := &stubRespondDialogEngine{}
	srv, err := NewServer(ServerConfig{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	exact := `{"decision":{"z":"ok","limit":1.0,"id":9007199254740993}}`
	_, err = srv.RespondDialog(context.Background(), api.RespondDialogRequestObject{
		NodeId:    "local",
		Id:        "sess-1",
		RequestId: "req-1",
		Params:    api.RespondDialogParams{IdempotencyKey: "cmd-exact"},
		Body:      &api.RespondDialogRequest{AnswerJson: &exact},
	})
	if err != nil {
		t.Fatalf("RespondDialog(answerJson): %v", err)
	}
	wantExact := `{"decision":{"id":9007199254740993,"limit":1.0,"z":"ok"}}`
	if string(eng.lastCmd.AnswerJSON) != wantExact {
		t.Fatalf("AnswerJSON = %s, want %s", eng.lastCmd.AnswerJSON, wantExact)
	}
	if !eng.lastCmd.ExactNumbers {
		t.Fatal("answerJson did not advertise exact selection")
	}

	// Legacy answer object path remains unchanged.
	legacy := json.RawMessage(`{"decision":{"limit":9007199254740993}}`)
	_, err = srv.RespondDialog(context.Background(), api.RespondDialogRequestObject{
		NodeId:    "local",
		Id:        "sess-1",
		RequestId: "req-2",
		Params:    api.RespondDialogParams{IdempotencyKey: "cmd-legacy"},
		Body:      &api.RespondDialogRequest{Answer: &legacy},
	})
	if err != nil {
		t.Fatalf("RespondDialog(answer): %v", err)
	}
	if string(eng.lastCmd.AnswerJSON) != string(legacy) || eng.lastCmd.ExactNumbers {
		t.Fatalf("legacy answer decoded as %s, exact mode %v", eng.lastCmd.AnswerJSON, eng.lastCmd.ExactNumbers)
	}

	// Invalid / mutually exclusive payloads fail with ErrBadRequest.
	badCases := []struct {
		name string
		body *api.RespondDialogRequest
	}{
		{"nil_body", nil},
		{"neither", &api.RespondDialogRequest{}},
		{"both", &api.RespondDialogRequest{Answer: &legacy, AnswerJson: &exact}},
		{"empty_string", &api.RespondDialogRequest{AnswerJson: ptrString("  ")}},
		{"non_object", &api.RespondDialogRequest{AnswerJson: ptrString(`[1,2]`)}},
		{"trailing_json", &api.RespondDialogRequest{AnswerJson: ptrString(`{"decision":1}{"extra":2}`)}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := srv.RespondDialog(context.Background(), api.RespondDialogRequestObject{
				NodeId:    "local",
				Id:        "sess-1",
				RequestId: "req-bad",
				Params:    api.RespondDialogParams{IdempotencyKey: "cmd-bad"},
				Body:      tc.body,
			})
			if !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("expected ErrBadRequest, got %v", err)
			}
		})
	}
}

func ptrString(s string) *string {
	return &s
}

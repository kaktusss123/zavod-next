package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestDeliveryEvidenceValid(t *testing.T) {
	t.Parallel()
	valid := []domain.DeliveryEvidence{
		domain.DeliveryEvidenceWritten,
		domain.DeliveryEvidenceAcknowledged,
		domain.DeliveryEvidenceRegistered,
		domain.DeliveryEvidenceRejected,
		domain.DeliveryEvidenceCompleted,
		domain.DeliveryEvidenceFailed,
		domain.DeliveryEvidenceUncertain,
		domain.DeliveryEvidenceLeftPending,
	}
	for _, ev := range valid {
		if !ev.Valid() {
			t.Fatalf("DeliveryEvidence(%q).Valid() = false, want true", ev)
		}
	}
	for _, bad := range []domain.DeliveryEvidence{"", "delivered", "not_sent", "unknown"} {
		if bad.Valid() {
			t.Fatalf("DeliveryEvidence(%q).Valid() = true, want false", bad)
		}
	}
}

func TestNewDeliveryEvidenceEvent(t *testing.T) {
	t.Parallel()

	ev, err := domain.NewDeliveryEvidenceEvent("turn-1", "att-1", domain.DeliveryEvidenceRegistered, "queue_ambiguous")
	if err != nil {
		t.Fatalf("NewDeliveryEvidenceEvent: %v", err)
	}
	if ev.StreamID != "" {
		t.Fatalf("StreamID = %q, want empty default root stream", ev.StreamID)
	}
	if ev.TurnID != "turn-1" || ev.Kind != domain.StreamEventKindTurn {
		t.Fatalf("unexpected envelope: %+v", ev)
	}

	var obj map[string]any
	if err := json.Unmarshal(ev.PayloadJSON, &obj); err != nil {
		t.Fatalf("unmarshal payload map: %v", err)
	}
	if obj["kind"] != "turn" || obj["status"] != "started" ||
		obj["deliveryAttemptId"] != "att-1" || obj["deliveryEvidence"] != "registered" ||
		obj["errorCode"] != "queue_ambiguous" {
		t.Fatalf("unexpected payload JSON: %s", ev.PayloadJSON)
	}
	if _, hasState := obj["deliveryState"]; hasState {
		t.Fatalf("deliveryState must be omitted from delivery evidence payload: %s", ev.PayloadJSON)
	}

	// Empty errorCode is allowed and omitted.
	noCode, err := domain.NewDeliveryEvidenceEvent("turn-2", "att-2", domain.DeliveryEvidenceWritten, "")
	if err != nil {
		t.Fatalf("NewDeliveryEvidenceEvent without errorCode: %v", err)
	}
	var noCodeObj map[string]any
	if err := json.Unmarshal(noCode.PayloadJSON, &noCodeObj); err != nil {
		t.Fatalf("unmarshal noCode payload: %v", err)
	}
	if _, hasErrCode := noCodeObj["errorCode"]; hasErrCode {
		t.Fatalf("empty errorCode must be omitted: %s", noCode.PayloadJSON)
	}

	badCases := []struct {
		name      string
		turnID    string
		attemptID string
		evidence  domain.DeliveryEvidence
		errorCode string
	}{
		{"empty_turn", "", "att-1", domain.DeliveryEvidenceWritten, ""},
		{"blank_turn", "   ", "att-1", domain.DeliveryEvidenceWritten, ""},
		{"padded_turn", " turn-1 ", "att-1", domain.DeliveryEvidenceWritten, ""},
		{"empty_attempt", "turn-1", "", domain.DeliveryEvidenceWritten, ""},
		{"padded_attempt", "turn-1", " att-1 ", domain.DeliveryEvidenceWritten, ""},
		{"invalid_evidence", "turn-1", "att-1", domain.DeliveryEvidence("delivered"), ""},
		{"error_code_with_space", "turn-1", "att-1", domain.DeliveryEvidenceFailed, "secret token leak"},
		{"error_code_with_newline", "turn-1", "att-1", domain.DeliveryEvidenceFailed, "bad\ncode"},
		{"error_code_too_long", "turn-1", "att-1", domain.DeliveryEvidenceFailed, strings.Repeat("a", 65)},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := domain.NewDeliveryEvidenceEvent(tc.turnID, tc.attemptID, tc.evidence, tc.errorCode); !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("got err=%v, want ErrBadRequest", err)
			}
		})
	}
}

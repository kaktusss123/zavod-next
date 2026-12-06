package convert_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func TestStreamEventToAPIDeliveryHistoryFieldsAndLegacyCompatibility(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)

	mustMarshal := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return raw
	}

	// 1. Enriched MessageEventPayload (queued dispatch with inputMode, commandId, queueMessageId).
	msgDomain := domain.StreamEvent{
		Seq: 10, SessionID: "s-1", StreamID: "s-1:root", TurnID: "t-1",
		Kind: domain.StreamEventKindMessage, CreatedAt: now,
		PayloadJSON: mustMarshal(domain.MessageEventPayload{
			Kind:              domain.StreamEventKindMessage,
			Role:              "user",
			Text:              "queued prompt",
			DeliveryAttemptID: "att-1",
			DeliveryState:     domain.DeliveryStateDispatching,
			InputMode:         domain.InputModeQueue,
			CommandID:         "cmd-intake-1",
			QueueMessageID:    "qmsg-1",
		}),
	}
	msgAPI, err := convert.StreamEventToAPI(msgDomain)
	if err != nil {
		t.Fatalf("StreamEventToAPI(message): %v", err)
	}
	mp, err := msgAPI.Payload.AsMessageEventPayload()
	if err != nil {
		t.Fatalf("AsMessageEventPayload: %v", err)
	}
	if mp.InputMode == nil || *mp.InputMode != api.InputModeQueue ||
		mp.CommandId == nil || *mp.CommandId != "cmd-intake-1" ||
		mp.QueueMessageId == nil || *mp.QueueMessageId != "qmsg-1" ||
		mp.DeliveryAttemptId == nil || *mp.DeliveryAttemptId != "att-1" ||
		mp.DeliveryState == nil || *mp.DeliveryState != api.DeliveryStateDispatching {
		t.Fatalf("unexpected api.MessageEventPayload: %+v", mp)
	}

	// 2. Delivery evidence TurnEventPayload (status=started, deliveryEvidence, safe errorCode, no deliveryState).
	turnDomain := domain.StreamEvent{
		Seq: 11, SessionID: "s-1", StreamID: "s-1:root", TurnID: "t-1",
		Kind: domain.StreamEventKindTurn, CreatedAt: now,
		PayloadJSON: mustMarshal(domain.TurnEventPayload{
			Kind:              domain.StreamEventKindTurn,
			Status:            domain.TurnStatusStarted,
			DeliveryAttemptID: "att-1",
			DeliveryEvidence:  domain.DeliveryEvidenceLeftPending,
			ErrorCode:         "ambiguous_group",
		}),
	}
	turnAPI, err := convert.StreamEventToAPI(turnDomain)
	if err != nil {
		t.Fatalf("StreamEventToAPI(turn evidence): %v", err)
	}
	tp, err := turnAPI.Payload.AsTurnEventPayload()
	if err != nil {
		t.Fatalf("AsTurnEventPayload: %v", err)
	}
	if tp.Status != api.TurnStatusStarted ||
		tp.DeliveryAttemptId == nil || *tp.DeliveryAttemptId != "att-1" ||
		tp.DeliveryEvidence == nil || *tp.DeliveryEvidence != api.DeliveryEvidenceLeftPending ||
		tp.DeliveryState != nil ||
		tp.ErrorCode == nil || *tp.ErrorCode != "ambiguous_group" {
		t.Fatalf("unexpected api.TurnEventPayload: %+v", tp)
	}
	rawTurn, err := json.Marshal(turnAPI.Payload)
	if err != nil {
		t.Fatalf("marshal turn payload: %v", err)
	}
	var turnObj map[string]any
	if err := json.Unmarshal(rawTurn, &turnObj); err != nil {
		t.Fatalf("unmarshal turn map: %v", err)
	}
	if _, hasState := turnObj["deliveryState"]; hasState {
		t.Fatalf("deliveryState must be omitted for delivery evidence: %s", rawTurn)
	}

	// 3. Enriched DialogEventPayload (commandId, deliveryAttemptId on answer start).
	dlgDomain := domain.StreamEvent{
		Seq: 12, SessionID: "s-1", StreamID: "s-1:root",
		Kind: domain.StreamEventKindDialog, CreatedAt: now,
		PayloadJSON: mustMarshal(domain.DialogEventPayload{
			Kind:              domain.StreamEventKindDialog,
			CommandID:         "cmd-dlg-1",
			DeliveryAttemptID: "att-dlg-1",
			Dialog: domain.Dialog{
				RequestID: "req-1", SessionID: "s-1", StreamID: "s-1:root", Kind: "confirm",
				SchemaJSON: json.RawMessage(`{}`), PayloadJSON: json.RawMessage(`{}`),
				State: domain.DialogStateAnswering, CreatedAt: now,
			},
		}),
	}
	dlgAPI, err := convert.StreamEventToAPI(dlgDomain)
	if err != nil {
		t.Fatalf("StreamEventToAPI(dialog): %v", err)
	}
	dp, err := dlgAPI.Payload.AsDialogEventPayload()
	if err != nil {
		t.Fatalf("AsDialogEventPayload: %v", err)
	}
	if dp.CommandId == nil || *dp.CommandId != "cmd-dlg-1" ||
		dp.DeliveryAttemptId == nil || *dp.DeliveryAttemptId != "att-dlg-1" {
		t.Fatalf("unexpected api.DialogEventPayload: %+v", dp)
	}

	// 4. Legacy history payloads without new fields omit them cleanly on wire.
	legacyMsgAPI, err := convert.StreamEventToAPI(domain.StreamEvent{
		Seq: 1, SessionID: "s-1", StreamID: "s-1:root", Kind: domain.StreamEventKindMessage, CreatedAt: now,
		PayloadJSON: json.RawMessage(`{"kind":"message","role":"user","text":"old","deliveryAttemptId":"att-old","deliveryState":"dispatching"}`),
	})
	if err != nil {
		t.Fatalf("StreamEventToAPI(legacy message): %v", err)
	}
	rawLegacyMsg, _ := json.Marshal(legacyMsgAPI.Payload)
	var legacyMsgObj map[string]any
	if err := json.Unmarshal(rawLegacyMsg, &legacyMsgObj); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"inputMode", "commandId", "queueMessageId"} {
		if _, exists := legacyMsgObj[key]; exists {
			t.Fatalf("legacy message unexpectedly included %q: %s", key, rawLegacyMsg)
		}
	}

	legacyTurnAPI, err := convert.StreamEventToAPI(domain.StreamEvent{
		Seq: 2, SessionID: "s-1", StreamID: "s-1:root", TurnID: "t-old", Kind: domain.StreamEventKindTurn, CreatedAt: now,
		PayloadJSON: json.RawMessage(`{"kind":"turn","status":"started","deliveryAttemptId":"att-old","deliveryState":"delivered"}`),
	})
	if err != nil {
		t.Fatalf("StreamEventToAPI(legacy turn): %v", err)
	}
	rawLegacyTurn, _ := json.Marshal(legacyTurnAPI.Payload)
	var legacyTurnObj map[string]any
	if err := json.Unmarshal(rawLegacyTurn, &legacyTurnObj); err != nil {
		t.Fatal(err)
	}
	if _, exists := legacyTurnObj["deliveryEvidence"]; exists {
		t.Fatalf("legacy turn unexpectedly included deliveryEvidence: %s", rawLegacyTurn)
	}

	// 5. Peer JSON round-trip of domain.StreamEvent preserves PayloadJSON with new fields intact.
	peerRaw, err := json.Marshal([]domain.StreamEvent{msgDomain, turnDomain, dlgDomain})
	if err != nil {
		t.Fatalf("marshal peer events: %v", err)
	}
	var peerDecoded []domain.StreamEvent
	if err := json.Unmarshal(peerRaw, &peerDecoded); err != nil {
		t.Fatalf("unmarshal peer events: %v", err)
	}
	for i, ev := range peerDecoded {
		if _, err := convert.StreamEventToAPI(ev); err != nil {
			t.Fatalf("peer round-trip event[%d] conversion failed: %v", i, err)
		}
	}
}

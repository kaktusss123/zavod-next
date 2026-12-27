package ws

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func TestEncodeSessionHistoryEventsPageMatchesAPIMarshal(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 22, 10, 30, 0, 123456000, time.UTC)
	tcRaw, err := json.Marshal(domain.ToolCallEventPayload{
		Kind:            domain.StreamEventKindToolCall,
		ToolCallID:      "tc-1",
		Name:            "bash",
		Category:        domain.ToolCallCategoryBash,
		Status:          domain.ToolCallStatusCompleted,
		Summary:         `echo "a" && b < c`,
		DetailsDeferred: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	turnRaw, err := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}

	entry := &activeSessionSub{
		subID:        "sub-1",
		clientNodeID: "node-1",
		sessionID:    "sess-1",
	}
	page := domain.SessionHistoryPage{
		NodeEpoch:  "epoch-1",
		BaseSeq:    0,
		Seq:        42,
		Index:      2,
		ServerTime: &now,
		Events: []domain.StreamEvent{
			{
				Seq:               10,
				SessionID:         "sess-1",
				StreamID:          "sess-1:root",
				TurnID:            "turn-1",
				Kind:              domain.StreamEventKindToolCall,
				PayloadJSON:       tcRaw,
				CreatedAt:         now,
				NormalizedPayload: true,
			},
			{
				Seq:         11,
				SessionID:   "sess-1",
				StreamID:    `sess-1:sub<"quoted">`,
				Kind:        domain.StreamEventKindTurn,
				PayloadJSON: turnRaw,
				CreatedAt:   now,
			},
		},
	}

	fastRaw, err := encodeSessionHistory(entry, page)
	if err != nil {
		t.Fatalf("encodeSessionHistoryEventsPage: %v", err)
	}

	state, err := convert.SessionSnapshotStateToAPI(domain.SessionSnapshot{Events: page.Events})
	if err != nil {
		t.Fatalf("SessionSnapshotStateToAPI: %v", err)
	}
	stdFrame := api.SessionHistoryFrame{
		Type:       api.SessionHistoryFrameTypeSessionHistory,
		SubId:      entry.subID,
		NodeId:     entry.clientNodeID,
		SessionId:  entry.sessionID,
		NodeEpoch:  page.NodeEpoch,
		BaseSeq:    page.BaseSeq,
		Seq:        page.Seq,
		Index:      page.Index,
		Done:       page.Done,
		ServerTime: &now,
		Events:     state.Events,
	}
	stdRaw, err := json.Marshal(stdFrame)
	if err != nil {
		t.Fatalf("json.Marshal(stdFrame): %v", err)
	}

	var fastObj, stdObj any
	if err := json.Unmarshal(fastRaw, &fastObj); err != nil {
		t.Fatalf("unmarshal fastRaw: %v\nraw=%s", err, string(fastRaw))
	}
	if err := json.Unmarshal(stdRaw, &stdObj); err != nil {
		t.Fatalf("unmarshal stdRaw: %v", err)
	}
	if !reflect.DeepEqual(fastObj, stdObj) {
		t.Fatalf("fast events frame mismatch:\n fast=%s\n std =%s", string(fastRaw), string(stdRaw))
	}
}

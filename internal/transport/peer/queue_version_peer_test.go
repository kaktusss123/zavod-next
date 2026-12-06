package peer

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestQueuedMessageVersionPeerCompatibilityAndNoUnsafeFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub, conn := dialRawTestPeer(t, ctx, "old-node")

	// 1. Invalid versions are rejected locally with ErrBadRequest before sending any RPC.
	for _, badVersion := range []int64{0, -1} {
		if _, err := hub.UpdateQueuedMessageVersion(ctx, "old-node", "s-1", "m-1", badVersion, "text"); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("UpdateQueuedMessageVersion(%d) err = %v, want ErrBadRequest", badVersion, err)
		}
		if err := hub.DeleteQueuedMessageVersion(ctx, "old-node", "s-1", "m-1", badVersion); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("DeleteQueuedMessageVersion(%d) err = %v, want ErrBadRequest", badVersion, err)
		}
	}

	// 2. Versioned update ALWAYS uses MethodUpdateQueuedMessageVersion; old peer rejection never falls back.
	done := make(chan error, 1)
	go func() {
		_, err := hub.UpdateQueuedMessageVersion(ctx, "old-node", "s-1", "m-1", 3, "edited")
		done <- err
	}()
	req := readTextEnvelope(t, ctx, conn)
	if req.Type != FrameRPCRequest || req.Method != MethodUpdateQueuedMessageVersion {
		t.Fatalf("expected RPC %q, got type=%v method=%q", MethodUpdateQueuedMessageVersion, req.Type, req.Method)
	}
	var updatePayload updateQueuedVersionReq
	if err := json.Unmarshal(req.Payload, &updatePayload); err != nil {
		t.Fatalf("unmarshal update version payload: %v", err)
	}
	if updatePayload.SessionID != "s-1" || updatePayload.MsgID != "m-1" || updatePayload.ExpectedVersion != 3 || updatePayload.Text != "edited" {
		t.Fatalf("unexpected update version payload: %+v", updatePayload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{
		Type:  FrameRPCResponse,
		ID:    req.ID,
		Error: encodeRPCError(errors.Join(domain.ErrBadRequest, errors.New("unknown peer method"))),
	}, nil)
	if err := <-done; !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("old peer versioned update err = %v, want ErrBadRequest", err)
	}

	// 3. Versioned delete ALWAYS uses MethodDeleteQueuedMessageVersion; old peer rejection never falls back.
	done = make(chan error, 1)
	go func() {
		done <- hub.DeleteQueuedMessageVersion(ctx, "old-node", "s-1", "m-1", 3)
	}()
	req = readTextEnvelope(t, ctx, conn)
	if req.Type != FrameRPCRequest || req.Method != MethodDeleteQueuedMessageVersion {
		t.Fatalf("expected RPC %q, got type=%v method=%q", MethodDeleteQueuedMessageVersion, req.Type, req.Method)
	}
	var deletePayload deleteQueuedVersionReq
	if err := json.Unmarshal(req.Payload, &deletePayload); err != nil {
		t.Fatalf("unmarshal delete version payload: %v", err)
	}
	if deletePayload.SessionID != "s-1" || deletePayload.MsgID != "m-1" || deletePayload.ExpectedVersion != 3 {
		t.Fatalf("unexpected delete version payload: %+v", deletePayload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{
		Type:  FrameRPCResponse,
		ID:    req.ID,
		Error: encodeRPCError(errors.Join(domain.ErrBadRequest, errors.New("unknown peer method"))),
	}, nil)
	if err := <-done; !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("old peer versioned delete err = %v, want ErrBadRequest", err)
	}

	// 4. Hub rejects an unconfirmed versioned update response (missing version advance or mismatched IDs).
	done = make(chan error, 1)
	go func() {
		_, err := hub.UpdateQueuedMessageVersion(ctx, "old-node", "s-1", "m-1", 3, "edited")
		done <- err
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.QueuedMessage{
		ID: "m-1", SessionID: "s-1", Version: 3, Text: "edited",
	})
	if err := <-done; !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unconfirmed versioned update err = %v, want ErrConflict", err)
	}

	// 5. Legacy unversioned update and delete keep their original methods and wire schemas without expectedVersion.
	done = make(chan error, 1)
	go func() {
		msg, err := hub.UpdateQueuedMessage(ctx, "old-node", "s-1", "m-1", "legacy text")
		if err == nil && msg.Text != "legacy text" {
			err = errors.New("unexpected legacy text")
		}
		done <- err
	}()
	req = readTextEnvelope(t, ctx, conn)
	if req.Method != MethodUpdateQueuedMessage {
		t.Fatalf("legacy update method = %q, want %q", req.Method, MethodUpdateQueuedMessage)
	}
	var rawLegacyUpdate map[string]any
	if err := json.Unmarshal(req.Payload, &rawLegacyUpdate); err != nil {
		t.Fatalf("unmarshal legacy update: %v", err)
	}
	if _, hasVersion := rawLegacyUpdate["expectedVersion"]; hasVersion {
		t.Fatalf("legacy update payload must not contain expectedVersion: %s", req.Payload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.QueuedMessage{
		ID: "m-1", SessionID: "s-1", Version: 2, Text: "legacy text",
	})
	if err := <-done; err != nil {
		t.Fatalf("legacy update over peer: %v", err)
	}

	done = make(chan error, 1)
	go func() {
		done <- hub.DeleteQueuedMessage(ctx, "old-node", "s-1", "m-1")
	}()
	req = readTextEnvelope(t, ctx, conn)
	if req.Method != MethodDeleteQueuedMessage {
		t.Fatalf("legacy delete method = %q, want %q", req.Method, MethodDeleteQueuedMessage)
	}
	var rawLegacyDelete map[string]any
	if err := json.Unmarshal(req.Payload, &rawLegacyDelete); err != nil {
		t.Fatalf("unmarshal legacy delete: %v", err)
	}
	if _, hasVersion := rawLegacyDelete["expectedVersion"]; hasVersion {
		t.Fatalf("legacy delete payload must not contain expectedVersion: %s", req.Payload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, nil)
	if err := <-done; err != nil {
		t.Fatalf("legacy delete over peer: %v", err)
	}

	// 6. Dropped tunnel after forwarding versioned mutation returns ErrPeerUncertain (502).
	done = make(chan error, 1)
	go func() {
		done <- hub.DeleteQueuedMessageVersion(ctx, "old-node", "s-1", "m-1", 4)
	}()
	_ = readTextEnvelope(t, ctx, conn)
	_ = conn.CloseNow()
	if err := <-done; !errors.Is(err, domain.ErrPeerUncertain) {
		t.Fatalf("dropped tunnel versioned delete err = %v, want ErrPeerUncertain", err)
	}
}

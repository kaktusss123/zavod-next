package codex

import (
	"context"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (s *Session) onUserMessageItem(ctx context.Context, threadID, turnID, clientID string) {
	if s.sink == nil || threadID == "" || turnID == "" || clientID == "" {
		return
	}
	if strings.TrimSpace(clientID) != clientID {
		return
	}
	streamID, ok := s.streamIDForThread(threadID)
	if !ok || threadID != s.NativeSessionID() || streamID != "root" {
		return
	}

	canonicalTurnID, ok := s.knownCanonicalTurnID(turnID)
	if !ok {
		return
	}

	s.emitDeliveryEvidence(ctx, canonicalTurnID, clientID, domain.DeliveryEvidenceRegistered, "")
}

func (s *Session) emitDeliveryEvidence(ctx context.Context, turnID, attemptID string, evidence domain.DeliveryEvidence, errorCode string) {
	if s.sink == nil || attemptID == "" {
		return
	}
	ev, err := domain.NewDeliveryEvidenceEvent(turnID, attemptID, evidence, errorCode)
	if err != nil {
		return
	}
	ev.CreatedAt = time.Now().UTC()
	if ctx == nil {
		ctx = context.Background()
	} else {
		ctx = context.WithoutCancel(ctx)
	}
	_ = s.sink.OnEvent(ctx, ev)
}

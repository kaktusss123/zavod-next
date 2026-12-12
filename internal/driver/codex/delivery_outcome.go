package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

type startCallTarget struct {
	binding   *turnBinding
	attemptID string
}

type steerCallTarget struct {
	expectedTurnID  string
	canonicalTurnID string
	attemptID       string
}

func (s *Session) lateResponseTimeout() time.Duration {
	if s.cfg.LateResponseTimeout > 0 {
		return s.cfg.LateResponseTimeout
	}
	return defaultLateResponseTimeout
}

type deliveryTracker struct {
	session *Session
}

func (t *deliveryTracker) finish() {
	if t.session != nil {
		t.session.outcomeWG.Done()
		t.session = nil
	}
}

func (t *deliveryTracker) waitAndResolve(
	ctx context.Context,
	turnDone <-chan struct{},
	pending *transport.PendingCall,
	resolve func(res transport.CallResult, late bool) domain.DeliveryOutcome,
) domain.DeliveryOutcome {
	if t.session == nil {
		return resolve(pending.Wait(ctx), false)
	}
	sess := t.session
	// The process and its pending RPC table can outlive a shared thread.
	var stop func() bool
	if sess.calls != nil {
		stop = context.AfterFunc(sess.calls, pending.Cancel)
	}
	res, observing := pending.WaitOrObserve(ctx, turnDone, sess.lateResponseTimeout(), func(late transport.CallResult) {
		defer sess.outcomeWG.Done()
		if stop != nil {
			stop()
		}
		_ = resolve(late, true)
	})
	if observing {
		t.session = nil
	} else if stop != nil {
		stop()
	}
	return resolve(res, false)
}

func (s *Session) beginDeliveryOutcome() (deliveryTracker, bool) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	select {
	case <-s.closeCh:
		return deliveryTracker{}, false
	default:
	}
	return s.trackDeliveryOutcomeLocked(), true
}

func (s *Session) trackDeliveryOutcomeLocked() deliveryTracker {
	s.outcomeWG.Add(1)
	return deliveryTracker{session: s}
}

func (s *Session) resolveStartCall(target startCallTarget, res transport.CallResult, late bool) domain.DeliveryOutcome {
	if res.Err != nil {
		outcome := classifyCallFailure(res)
		if !res.Written || res.RPCError == nil {
			return outcome
		}
		released, ok := s.releaseStartRejection(target.binding)
		if !ok {
			// A started turn contradicts an RPC rejection.
			return domain.DeliveryOutcome{
				State:     domain.DeliveryStateUncertain,
				ErrorCode: "invalid_response",
				Err:       res.Err,
			}
		}
		s.emitDeliveryEvidence(context.Background(), target.binding.localTurnID, target.attemptID, domain.DeliveryEvidenceRejected, outcome.ErrorCode)
		if late && released && target.binding.localTurnID != "" {
			s.emitRootTurnFailed(target.binding.localTurnID, outcome.ErrorCode, target.binding.sent)
		}
		return outcome
	}

	var resp turnStartResponse
	if err := json.Unmarshal(res.Result, &resp); err != nil || resp.Turn.ID == "" {
		// The request was written, so a missing turn ID cannot prove it was rejected.
		// Only close the session when this call still owns an unstarted active turn;
		// a late bad frame from an older turn must not tear down a newer turn.
		err := errors.New("invalid turn/start response: expected a nonempty string turn.id")
		if s.isUnstartedActiveTurn(target.binding) {
			s.triggerBackgroundClose(err)
		}
		return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "invalid_response", Err: err}
	}

	canonicalID, ok := s.bindStartResponse(target.binding, resp.Turn.ID)
	if !ok {
		err := fmt.Errorf("invalid turn/start response: turn.id %q conflicts with turn state", resp.Turn.ID)
		return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "invalid_response", Err: err}
	}
	s.emitDeliveryEvidence(context.Background(), canonicalID, target.attemptID, domain.DeliveryEvidenceAcknowledged, "")
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *Session) releaseStartRejection(binding *turnBinding) (released, ok bool) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if binding.nativeID != "" {
		return false, false
	}
	if s.activeTurn == binding {
		s.clearTurnLocked()
		return true, true
	}
	return false, true
}

func (s *Session) isUnstartedActiveTurn(binding *turnBinding) bool {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	return s.activeTurn == binding && binding.nativeID == ""
}

func (s *Session) bindStartResponse(binding *turnBinding, nativeTurnID string) (string, bool) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()

	canonicalID := binding.localTurnID
	if canonicalID == "" {
		canonicalID = nativeTurnID
	}

	// If this call already observed its native turn ID, verify exact agreement even
	// after completion and transition to a subsequent turn.
	if binding.nativeID != "" {
		if binding.nativeID != nativeTurnID {
			return "", false
		}
		return canonicalID, true
	}

	// Otherwise only the still-active turn for this call may bind a fresh native ID.
	if !s.observeTurnIDLocked(nativeTurnID, binding) {
		return "", false
	}
	return canonicalID, true
}

func (s *Session) resolveSteerCall(target steerCallTarget, res transport.CallResult) domain.DeliveryOutcome {
	if res.Err != nil {
		outcome := classifyCallFailure(res)
		if res.Written && res.RPCError != nil {
			s.emitDeliveryEvidence(context.Background(), target.canonicalTurnID, target.attemptID, domain.DeliveryEvidenceRejected, outcome.ErrorCode)
		}
		return outcome
	}

	var resp struct {
		TurnID string `json:"turnId"`
	}
	if err := json.Unmarshal(res.Result, &resp); err != nil || resp.TurnID != target.expectedTurnID {
		err := errors.New("invalid turn/steer response: expected matching turnId")
		return domain.DeliveryOutcome{State: domain.DeliveryStateUncertain, ErrorCode: "invalid_response", Err: err}
	}
	s.emitDeliveryEvidence(context.Background(), target.canonicalTurnID, target.attemptID, domain.DeliveryEvidenceAcknowledged, "")
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (s *Session) emitRootTurnFailed(turnID, errorCode string, sent *domain.ExecutionSettings) {
	if s.sink == nil || turnID == "" {
		return
	}
	raw, err := json.Marshal(domain.TurnEventPayload{
		Kind:            domain.StreamEventKindTurn,
		Status:          domain.TurnStatusFailed,
		ErrorCode:       errorCode,
		ErrorMessage:    "Codex rejected turn/start",
		RuntimeSettings: s.rootRuntimeSettings(sent),
	})
	if err != nil {
		return
	}
	_ = s.sink.OnEvent(context.Background(), domain.NewStreamEvent{
		StreamID:    "root",
		TurnID:      turnID,
		Kind:        domain.StreamEventKindTurn,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	})
}

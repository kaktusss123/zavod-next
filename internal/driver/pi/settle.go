package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	errCodeSteerLeftPending = "steer_left_pending_restart_required"
	errCodeSteerUncertain   = "steer_state_uncertain_restart_required"
)

type steerOutcome uint8

const (
	steerPending steerOutcome = iota
	steerNotSent
	steerRejected
	steerAcked
	steerUncertain
	steerPartialWrite
)

type steerAttempt struct {
	turnID       string
	attemptID    string
	text         string
	imageCount   int
	cancel       context.CancelFunc
	writeStarted bool
	registered   bool
	done         chan struct{}
	closed       bool
	outcome      steerOutcome
}

type steerRef struct {
	turnID    string
	attemptID string
}

func newSteerAttempt(turnID, attemptID, text string, imageCount int, cancel context.CancelFunc) *steerAttempt {
	return &steerAttempt{
		turnID:     turnID,
		attemptID:  attemptID,
		text:       text,
		imageCount: imageCount,
		cancel:     cancel,
		done:       make(chan struct{}),
	}
}

func (a *steerAttempt) recordOutcomeLocked(next steerOutcome) {
	switch {
	case next == steerPartialWrite:
		a.outcome = steerPartialWrite
	case a.outcome == steerPending:
		a.outcome = next
	case a.outcome == steerUncertain && (next == steerAcked || next == steerRejected):
		a.outcome = next
	}
	if !a.closed {
		a.closed = true
		close(a.done)
	}
}

func (t *activeTurn) hasPossibleSteerLocked() bool {
	for _, st := range t.steers {
		if st.outcome != steerNotSent && st.outcome != steerRejected {
			return true
		}
	}
	return false
}

func (s *Session) onUserMessageStart(turn *activeTurn, raw json.RawMessage) {
	if !turn.primaryUserSeen {
		turn.primaryUserSeen = true
		return
	}
	text, imageCount, ok := extractUserMessageContent(raw)
	if !ok {
		return
	}
	s.mu.Lock()
	var matched *steerAttempt
	var skillCandidate *steerAttempt
	skillMatches := 0
	for _, st := range turn.steers {
		if st.registered || !st.writeStarted || st.outcome == steerNotSent || st.outcome == steerRejected {
			continue
		}
		if st.text == text && st.imageCount == imageCount {
			matched = st
			break
		}
		if st.imageCount == imageCount && matchesSkillExpansion(st.text, text) {
			skillCandidate = st
			skillMatches++
		}
	}
	if matched == nil && skillMatches == 1 {
		matched = skillCandidate
	}
	if matched != nil {
		matched.registered = true
	}
	s.mu.Unlock()
	if matched != nil {
		s.emitDeliveryEvidence(matched.turnID, matched.attemptID, domain.DeliveryEvidenceRegistered, "")
	}
}

// matchesSkillExpansion recognizes Pi's deterministic /skill:<name> expansion
// (<skill name="<name>">...) without guessing for arbitrary slash commands.
func matchesSkillExpansion(steerText, observedText string) bool {
	rest, ok := strings.CutPrefix(steerText, "/skill:")
	if !ok {
		return false
	}
	name := rest
	if idx := strings.IndexAny(rest, " \t\r\n"); idx >= 0 {
		name = rest[:idx]
	}
	if name == "" {
		return false
	}
	prefix := `<skill name="` + name + `"`
	if !strings.HasPrefix(observedText, prefix) {
		return false
	}
	tail := observedText[len(prefix):]
	return strings.HasPrefix(tail, ">") || strings.HasPrefix(tail, " ")
}

func extractUserMessageContent(raw json.RawMessage) (string, int, bool) {
	var frame struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		return "", 0, false
	}
	trimmed := bytes.TrimSpace(frame.Message.Content)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", 0, false
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return "", 0, false
		}
		return text, 0, true
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return "", 0, false
	}
	var text strings.Builder
	images := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "image":
			images++
		}
	}
	return text.String(), images, true
}

func (s *Session) handleSteerReply(attempt *steerAttempt, reply rpcReply) {
	if reply.Command == "steer" && reply.Success != nil && *reply.Success {
		// Emit acknowledgement before releasing settlement waiters so evidence
		// stays ordered ahead of any left_pending/uncertain observation and turn end.
		s.emitDeliveryEvidence(attempt.turnID, attempt.attemptID, domain.DeliveryEvidenceAcknowledged, "")
		s.mu.Lock()
		attempt.recordOutcomeLocked(steerAcked)
		s.mu.Unlock()
		return
	}
	outcome := steerUncertain
	if reply.Command == "steer" && reply.Success != nil && !*reply.Success {
		outcome = steerRejected
		// Emit proven RPC rejection for both synchronous and detached callers.
		s.emitDeliveryEvidence(attempt.turnID, attempt.attemptID, domain.DeliveryEvidenceRejected, "pi_command_rejected")
	}
	s.mu.Lock()
	attempt.recordOutcomeLocked(outcome)
	s.mu.Unlock()
}

func (s *Session) recordSteerCallLocked(attempt *steerAttempt, res rpcCallResult) {
	if res.err == nil {
		// receive() already dispatched this reply to handleSteerReply, which
		// emits acknowledged before closing attempt.done.
		attempt.writeStarted = true
		return
	}
	if !res.written {
		attempt.recordOutcomeLocked(steerNotSent)
		return
	}
	attempt.writeStarted = true
	if res.partialWrite {
		attempt.recordOutcomeLocked(steerPartialWrite)
		return
	}
	var rejected *commandError
	if errors.As(res.err, &rejected) {
		// receive() already dispatched this rejection to handleSteerReply.
		return
	}
	attempt.recordOutcomeLocked(steerUncertain)
}

func (s *Session) beginTurnFinish(turn *activeTurn, result turnResult) {
	s.mu.Lock()
	if s.turn != turn || turn.settling {
		s.mu.Unlock()
		return
	}
	// Close new steer acceptance for every finish path before releasing s.mu.
	turn.settling = true
	if !turn.hasPossibleSteerLocked() {
		dialogs, sent, sessionObs := s.detachTurnLocked(turn)
		s.mu.Unlock()
		s.emitTurnFinish(turn, result, dialogs, sent, sessionObs)
		return
	}
	// Cancel any steer that has not started writing bytes yet without
	// interrupting an already-started frame.
	turn.settleDone = make(chan struct{})
	for _, st := range turn.steers {
		if !st.writeStarted {
			st.cancel()
		}
	}
	s.mu.Unlock()

	go s.settleTurn(turn, result)
}

func (s *Session) settleTurn(turn *activeTurn, result turnResult) {
	defer close(turn.settleDone)

	s.mu.Lock()
	steers := append([]*steerAttempt(nil), turn.steers...)
	s.mu.Unlock()

	waitCtx, cancelWait := context.WithTimeout(s.settleCtx, s.cfg.InterruptTimeout)
	for _, st := range steers {
		select {
		case <-st.done:
		case <-waitCtx.Done():
		}
	}
	cancelWait()

	affected, allAcked := s.snapshotAffectedSteers(steers)
	if len(affected) == 0 {
		s.finishTurn(turn, result)
		return
	}
	if !allAcked {
		// At least one possibly-sent steer has no unambiguous reply before
		// get_state; a zero count cannot prove no remnant will be queued later.
		s.isolateAffectedSteers(affected, false)
		s.finishTurn(turn, result)
		return
	}

	checkCtx, cancelCheck := context.WithTimeout(s.settleCtx, s.cfg.InterruptTimeout)
	res := s.rpc.call(checkCtx, checkCtx, "get_state", nil, domain.DeliveryGuard{}, nil)
	cancelCheck()

	pendingCount, err := 0, res.err
	if err == nil {
		pendingCount, err = parsePendingMessageCount(res.data)
	}
	if err != nil || pendingCount != 0 {
		exactLeftPending := err == nil && pendingCount == 1 && len(affected) == 1
		s.isolateAffectedSteers(affected, exactLeftPending)
	}

	s.finishTurn(turn, result)
}

func (s *Session) isolateAffectedSteers(affected []steerRef, exactLeftPending bool) {
	// Isolate the process before publishing evidence or releasing the turn.
	s.needsRestart.Store(true)
	if exactLeftPending && len(affected) == 1 {
		s.emitDeliveryEvidence(affected[0].turnID, affected[0].attemptID, domain.DeliveryEvidenceLeftPending, errCodeSteerLeftPending)
		return
	}
	for _, st := range affected {
		s.emitDeliveryEvidence(st.turnID, st.attemptID, domain.DeliveryEvidenceUncertain, errCodeSteerUncertain)
	}
}

func (s *Session) snapshotAffectedSteers(steers []*steerAttempt) (affected []steerRef, allAcked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	allAcked = true
	for _, st := range steers {
		if st.outcome == steerNotSent || st.outcome == steerRejected {
			continue
		}
		if st.outcome != steerAcked {
			allAcked = false
		}
		affected = append(affected, steerRef{
			turnID:    st.turnID,
			attemptID: st.attemptID,
		})
	}
	return affected, allAcked
}

func (s *Session) emitDeliveryEvidence(turnID, attemptID string, evidence domain.DeliveryEvidence, errorCode string) {
	if s.sink == nil || turnID == "" || attemptID == "" {
		return
	}
	ev, err := domain.NewDeliveryEvidenceEvent(turnID, attemptID, evidence, errorCode)
	if err != nil {
		slog.Warn("Cannot build Pi delivery evidence event", "evidence", evidence, "error", err)
		return
	}
	ev.CreatedAt = time.Now().UTC()
	ctx, cancel := context.WithTimeout(s.closeCtx, eventTimeout)
	defer cancel()
	if err := s.sink.OnEvent(ctx, ev); err != nil {
		slog.Warn("Cannot publish Pi delivery evidence event", "evidence", evidence, "error", err)
	}
}

func parsePendingMessageCount(raw json.RawMessage) (int, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return 0, fmt.Errorf("decode pi get_state: %w", err)
	}
	val, ok := fields["pendingMessageCount"]
	if !ok {
		return 0, errors.New("pi get_state missing pendingMessageCount")
	}
	trimmed := bytes.TrimSpace(val)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, errors.New("pi get_state null pendingMessageCount")
	}
	for _, b := range trimmed {
		if b < '0' || b > '9' {
			return 0, fmt.Errorf("pi get_state invalid pendingMessageCount: %s", trimmed)
		}
	}
	n, err := strconv.Atoi(string(trimmed))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("pi get_state invalid pendingMessageCount: %s", trimmed)
	}
	return n, nil
}

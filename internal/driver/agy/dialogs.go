package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const (
	permissionMethod  = "session/request_permission"
	elicitationMethod = "elicitation/create"
	cancelDecision    = "cancel"
)

var errAmbiguousServerRequestID = errors.New("ambiguous active JSON-RPC server request id")

type pendingDialog struct {
	requestID  string
	toolCallID string
	request    transport.IncomingRequest
	turn       *activeTurn
	decisions  map[string]string
	payload    map[string]any

	// These two fields are protected by Session.mu.
	opened    bool
	cancelled bool

	// Serialize native responses for this request, including a stop racing
	// an already-writing answer. Never wait here from StopTurn.
	writeMu  sync.Mutex
	answered bool
}

type permissionOutcome struct {
	Outcome struct {
		Outcome  string `json:"outcome"`
		OptionID string `json:"optionId,omitempty"`
	} `json:"outcome"`
}

func permissionResponse(outcome, option string) permissionOutcome {
	var response permissionOutcome
	response.Outcome.Outcome = outcome
	response.Outcome.OptionID = option
	return response
}

func (d *pendingDialog) refusal() any {
	if d.request.Method == permissionMethod {
		return permissionResponse("cancelled", "")
	}
	return map[string]string{"action": "cancel"}
}

func (s *Session) handleServerRequest(req transport.IncomingRequest) {
	<-s.ready
	tr := s.tr.Load()
	if tr == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	s.mu.Lock()
	closed := s.closed
	if !closed {
		if _, duplicate := s.dialogByRPC[req.IDKey]; duplicate {
			dialogs := s.abortDuplicateRequestLocked()
			s.mu.Unlock()
			s.closeTransportAsync(tr)
			for _, dlg := range dialogs {
				s.cancelOpenedDialog(ctx, dlg)
			}
			return
		}
	}
	s.mu.Unlock()

	if req.Method != permissionMethod && req.Method != elicitationMethod {
		if closed {
			return
		}
		_, err := tr.RespondError(ctx, req.RawID, -32601, "Method not supported by this client", nil)
		s.closeOnRefusalError(tr, err)
		return
	}

	parsed := parseServerRequest(req.Method, req.Params)
	pending := &pendingDialog{request: req}
	var (
		dialog                domain.Dialog
		registered            bool
		secretRefusal         bool
		secretTurnID          string
		secretRequestID       string
		secretToolCallID      string
		existingMarkTurnID    string
		existingMarkToolID    string
		uncertainSecretTarget []domain.SecretToolCallAddress
		secretDialogs         []*pendingDialog
	)
	s.eventMu.Lock()
	s.mu.Lock()
	closed = s.closed
	turn := s.turn
	sessionID := s.nativeID
	if s.sink != nil && parsed.matchesSession(sessionID) {
		if req.Method == permissionMethod && parsed.toolCallID != "" {
			var (
				hasPermRawInput  bool
				permRawInputHash [32]byte
			)
			if !parsed.toolCallInvalid && parsed.toolCall != nil {
				if rawObj, ok := parsed.toolCall["rawInput"].(map[string]any); ok {
					permRawInputHash, hasPermRawInput = fingerprintNonEmptyObjectMap(rawObj)
				}
			}
			decision := s.classifyToolSignalLocked(acpToolSignalPermission, parsed.toolCallID, parsed.hasSecretMarker, turn, hasPermRawInput, permRawInputHash)
			switch decision.action {
			case acpActionExactExisting:
				existingMarkTurnID = decision.existingTurnID
				existingMarkToolID = parsed.toolCallID
			case acpActionUncertain:
				uncertainSecretTarget = decision.targets
				secretDialogs = decision.cancelDialogs
			case acpActionExactActive:
				secretDialogs = decision.cancelDialogs
				secretToolCallID = parsed.toolCallID
				s.dialogSeq++
				secretRequestID = fmt.Sprintf("agy-%s-%d-%d", s.spec.SessionID, s.spec.LaunchAttemptID, s.dialogSeq)
				secretTurnID = turn.id
				secretRefusal = true
			case acpActionAllow:
				if turn != nil && !closed && !turn.stopping {
					effectiveParsed := parsed
					if decision.reusedStartProof {
						effectiveParsed = parsed.withProvenStartToolCall(turn.tools[parsed.toolCallID])
					}
					var ok bool
					dialog, ok = buildPermissionDialog(pending, turn.id, effectiveParsed)
					if ok {
						s.dialogSeq++
						pending.requestID = fmt.Sprintf("agy-%s-%d-%d", s.spec.SessionID, s.spec.LaunchAttemptID, s.dialogSeq)
						pending.turn = turn
						if turn.dialogTools == nil {
							turn.dialogTools = make(map[string]struct{})
						}
						turn.dialogTools[parsed.toolCallID] = struct{}{}
						s.dialogs[pending.requestID] = pending
						s.dialogByRPC[req.IDKey] = pending.requestID
						registered = true
					}
				}
			}
		} else if turn != nil {
			if parsed.isSecretForTools(turn.tools) {
				s.dialogSeq++
				secretRequestID = fmt.Sprintf("agy-%s-%d-%d", s.spec.SessionID, s.spec.LaunchAttemptID, s.dialogSeq)
				secretTurnID = turn.id
				secretRefusal = true
			} else if !closed && !turn.stopping {
				var ok bool
				if req.Method == permissionMethod {
					dialog, ok = buildPermissionDialog(pending, turn.id, parsed)
				} else {
					dialog, ok = buildElicitationDialog(pending, parsed)
				}
				if ok {
					s.dialogSeq++
					pending.requestID = fmt.Sprintf("agy-%s-%d-%d", s.spec.SessionID, s.spec.LaunchAttemptID, s.dialogSeq)
					pending.turn = turn
					s.dialogs[pending.requestID] = pending
					s.dialogByRPC[req.IDKey] = pending.requestID
					registered = true
				}
			}
		}
	}
	s.mu.Unlock()
	switch {
	case secretRefusal:
		s.emitSecretRefusedDialog(ctx, secretTurnID, secretRequestID, secretToolCallID)
	case existingMarkTurnID != "" && existingMarkToolID != "":
		s.emitExistingSecretMark(ctx, "root", existingMarkTurnID, existingMarkToolID)
	case len(uncertainSecretTarget) > 0:
		s.emitUncertainSecretMark(ctx, uncertainSecretTarget)
	}
	s.eventMu.Unlock()
	for _, dlg := range secretDialogs {
		go s.cancelNativeDialog(dlg)
	}
	if !registered {
		if closed {
			return
		}
		if secretRefusal {
			s.refuseDialog(pending)
			return
		}
		_, err := tr.Respond(ctx, req.RawID, pending.refusal(), nil)
		s.closeOnRefusalError(tr, err)
		return
	}

	dialog.RequestID = pending.requestID
	dialog.SessionID = s.spec.SessionID
	dialog.StreamID = "root"
	dialog.State = domain.DialogStatePending
	dialog.CreatedAt = time.Now().UTC()
	if err := s.sink.OnDialogOpen(ctx, dialog); err != nil {
		s.mu.Lock()
		pending.cancelled = true
		s.mu.Unlock()
		s.refuseDialog(pending)
		return
	}
	// Wait for any in-flight secret mark emission under eventMu before
	// cancelling the opened dialog in Store.
	s.eventMu.Lock()
	s.mu.Lock()
	pending.opened = true
	cancelled := pending.cancelled
	s.mu.Unlock()
	s.eventMu.Unlock()
	if cancelled {
		s.cancelOpenedDialog(ctx, pending)
	}
}

func (s *Session) emitSecretRefusedDialog(ctx context.Context, turnID, requestID, toolCallID string) {
	if s.sink == nil {
		return
	}
	now := time.Now().UTC()
	raw, err := json.Marshal(domain.DialogEventPayload{
		Kind: domain.StreamEventKindDialog,
		Dialog: domain.Dialog{
			RequestID:   requestID,
			SessionID:   s.spec.SessionID,
			StreamID:    s.spec.SessionID + ":root",
			Kind:        "confirm",
			SchemaJSON:  json.RawMessage(`{}`),
			PayloadJSON: json.RawMessage(`{"isSecret":true}`),
			State:       domain.DialogStateCancelled,
			CreatedAt:   now,
			ResolvedAt:  &now,
		},
	})
	if err != nil {
		return
	}
	_ = s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:         "root",
		TurnID:           turnID,
		Kind:             domain.StreamEventKindDialog,
		PayloadJSON:      raw,
		CreatedAt:        now,
		SecretToolCallID: toolCallID,
	})
}

func (s *Session) RespondDialog(ctx context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	tr := s.tr.Load()
	if tr == nil {
		return writeOutcome(false, transport.ErrTransportClosed)
	}
	s.mu.Lock()
	dlg := s.dialogs[requestID]
	if dlg != nil && dlg.cancelled {
		dlg = nil
	}
	s.mu.Unlock()
	if dlg == nil {
		return dialogNotFound()
	}

	var fields map[string]any
	if err := json.Unmarshal(answer, &fields); err != nil || fields == nil {
		return invalidDialogAnswer(domain.ErrBadRequest)
	}
	var result any = fields
	if dlg.request.Method == permissionMethod {
		decision, ok := fields["decision"].(string)
		if !ok || len(fields) != 1 {
			return invalidDialogAnswer(domain.ErrBadRequest)
		}
		if decision == cancelDecision {
			result = dlg.refusal()
		} else if option := dlg.decisions[decision]; option != "" {
			result = permissionResponse("selected", option)
		} else {
			return invalidDialogAnswer(domain.ErrBadRequest)
		}
	} else if err := domain.ValidateMCPElicitationAnswer(dlg.payload, fields); err != nil {
		return invalidDialogAnswer(err)
	}

	dlg.writeMu.Lock()
	defer dlg.writeMu.Unlock()
	if dlg.answered {
		return dialogNotFound()
	}
	withAttempt := guard.WithWriteAttempt
	guard.WithWriteAttempt = func(write func()) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.dialogs[requestID] != dlg || dlg.cancelled || dlg.turn.stopping {
			return domain.ErrLaunchSuperseded
		}
		if withAttempt != nil {
			return withAttempt(write)
		}
		write()
		return nil
	}
	onComplete := guard.OnWriteComplete
	guard.OnWriteComplete = func() {
		dlg.answered = true
		s.removeDialogLocked(dlg)
		if onComplete != nil {
			onComplete()
		}
	}
	written, err := tr.RespondGuarded(ctx, dlg.request.RawID, result, guard)
	if written && err != nil {
		dlg.answered = true
		s.mu.Lock()
		s.removeDialogLocked(dlg)
		s.mu.Unlock()
	}
	return writeOutcome(written, err)
}

func (s *Session) removeDialogLocked(dlg *pendingDialog) {
	if s.dialogs[dlg.requestID] == dlg {
		delete(s.dialogs, dlg.requestID)
		if s.dialogByRPC[dlg.request.IDKey] == dlg.requestID {
			delete(s.dialogByRPC, dlg.request.IDKey)
		}
	}
}

func (s *Session) abortDuplicateRequestLocked() []*pendingDialog {
	if s.closeErr == nil {
		s.closeErr = errAmbiguousServerRequestID
	}
	s.beginCloseLocked()
	dialogs := make([]*pendingDialog, 0, len(s.dialogs))
	for _, dlg := range s.dialogs {
		dlg.cancelled = true
		dialogs = append(dialogs, dlg)
	}
	clear(s.dialogs)
	clear(s.dialogByRPC)
	return dialogs
}

func (s *Session) removeTurnDialogsLocked(turn *activeTurn) []*pendingDialog {
	var dialogs []*pendingDialog
	for _, dlg := range s.dialogs {
		if dlg.turn == turn && !dlg.cancelled {
			dlg.cancelled = true
			dialogs = append(dialogs, dlg)
		}
	}
	return dialogs
}

func (s *Session) cancelToolDialogsLocked(turn *activeTurn, toolCallID string) []*pendingDialog {
	if turn == nil || s.turn != turn || toolCallID == "" || s.closed {
		return nil
	}
	var dialogs []*pendingDialog
	for _, dlg := range s.dialogs {
		if dlg.turn == turn && dlg.request.Method == permissionMethod && dlg.toolCallID == toolCallID && !dlg.cancelled {
			dlg.cancelled = true
			dialogs = append(dialogs, dlg)
		}
	}
	return dialogs
}

func (s *Session) markToolCallSecretLocked(turn *activeTurn, toolCallID string) []*pendingDialog {
	if turn == nil || s.turn != turn || toolCallID == "" || turn.tools[toolCallID].secret {
		return nil
	}
	prev := turn.tools[toolCallID]
	turn.tools[toolCallID] = toolSnapshot{
		secret:            true,
		hasStartRawInput:  prev.hasStartRawInput,
		startRawInputHash: prev.startRawInputHash,
	}
	return s.cancelToolDialogsLocked(turn, toolCallID)
}

func (s *Session) cancelNativeDialog(dlg *pendingDialog) {
	s.refuseDialog(dlg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.cancelOpenedDialog(ctx, dlg)
}

func (s *Session) cancelOpenedDialog(ctx context.Context, dlg *pendingDialog) {
	s.mu.Lock()
	opened := dlg.opened
	dlg.opened = false
	s.mu.Unlock()
	if opened {
		s.cancelDialogEvent(ctx, dlg.requestID)
	}
}

func (s *Session) cancelDialogEvent(ctx context.Context, requestID string) {
	if s.sink != nil {
		_ = s.sink.OnDialogCancel(ctx, requestID)
	}
}

func (s *Session) refuseDialog(dlg *pendingDialog) {
	dlg.writeMu.Lock()
	defer dlg.writeMu.Unlock()
	tr := s.tr.Load()
	if dlg.answered || tr == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.InterruptTimeout)
	defer cancel()
	guard := domain.DeliveryGuard{
		WithWriteAttempt: func(write func()) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.closed {
				return transport.ErrTransportClosed
			}
			write()
			return nil
		},
		OnWriteComplete: func() {
			dlg.answered = true
			s.removeDialogLocked(dlg)
		},
	}
	written, err := tr.RespondGuarded(ctx, dlg.request.RawID, dlg.refusal(), guard)
	if written {
		dlg.answered = true
	}
	s.closeOnRefusalError(tr, err)
}

func (s *Session) closeOnRefusalError(tr *transport.JsonRpcStdioTransport, err error) {
	if err == nil {
		return
	}
	s.closeTransportAsync(tr)
}

func (s *Session) closeTransportAsync(tr *transport.JsonRpcStdioTransport) {
	// The ACP agent may wait forever for a response it cannot receive.
	// Close outside the read loop so it can finish draining stdout.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), s.cfg.CloseGrace+3*time.Second)
		defer cancel()
		_ = tr.Close(ctx)
	}()
}

func dialogNotFound() domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "dialog_not_found", Err: domain.ErrNotFound}
}

func invalidDialogAnswer(err error) domain.DeliveryOutcome {
	return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "invalid_dialog_answer", Err: err}
}

package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
	requestID string
	request   transport.IncomingRequest
	turn      *activeTurn
	decisions map[string]string
	payload   map[string]any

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

type permissionOptionWire struct {
	ID   string `json:"optionId"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type permissionParamsWire struct {
	SessionID string                 `json:"sessionId"`
	ToolCall  json.RawMessage        `json:"toolCall"`
	Options   []permissionOptionWire `json:"options"`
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
	if s.closed {
		s.mu.Unlock()
		return
	}
	if _, duplicate := s.dialogByRPC[req.IDKey]; duplicate {
		dialogs := s.abortDuplicateRequestLocked()
		s.mu.Unlock()
		s.closeTransportAsync(tr)
		for _, dlg := range dialogs {
			s.cancelOpenedDialog(ctx, dlg)
		}
		return
	}
	s.mu.Unlock()

	if req.Method != permissionMethod && req.Method != elicitationMethod {
		_, err := tr.RespondError(ctx, req.RawID, -32601, "Method not supported by this client", nil)
		s.closeOnRefusalError(tr, err)
		return
	}

	pending := &pendingDialog{request: req}
	var (
		dialog     domain.Dialog
		registered bool
	)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.sink != nil && s.turn != nil && !s.turn.stopping {
		turn := s.turn
		sessionID := s.nativeID
		var (
			nativeID string
			ok       bool
		)
		if req.Method == permissionMethod {
			dialog, nativeID, ok = buildPermissionDialog(pending, turn.id)
			ok = ok && nativeID != "" && nativeID == sessionID
		} else {
			dialog, nativeID, ok = buildElicitationDialog(pending)
			ok = ok && (nativeID == "" || nativeID == sessionID)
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
	s.mu.Unlock()
	if !registered {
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
		s.removeDialogLocked(pending)
		s.mu.Unlock()
		s.refuseDialog(pending)
		return
	}
	s.mu.Lock()
	pending.opened = true
	cancelled := pending.cancelled
	s.mu.Unlock()
	if cancelled {
		s.cancelOpenedDialog(ctx, pending)
	}
}

func buildPermissionDialog(pending *pendingDialog, turnID string) (domain.Dialog, string, bool) {
	var (
		dialog domain.Dialog
		params permissionParamsWire
	)
	if json.Unmarshal(pending.request.Params, &params) != nil || params.SessionID == "" || len(params.Options) == 0 {
		return dialog, "", false
	}
	pending.decisions = make(map[string]string, len(params.Options))
	options := make([]domain.PermissionDecisionOption, 0, len(params.Options)+1)
	ids := make(map[string]bool, len(params.Options))
	for _, option := range params.Options {
		if strings.TrimSpace(option.ID) == "" || strings.TrimSpace(option.Name) == "" || ids[option.ID] {
			return dialog, "", false
		}
		ids[option.ID] = true
		var (
			decision string
			optKind  = domain.PermissionOptionKindUnknown
		)
		switch option.Kind {
		case "allow_once":
			decision = "approved"
			optKind = domain.PermissionOptionKindAllowOnce
		case "allow_always":
			decision = "Always allow"
		case "reject_once":
			decision = "denied"
			optKind = domain.PermissionOptionKindDenyOnce
		case "reject_always":
			decision = "Always deny"
		default:
			return dialog, "", false
		}
		if pending.decisions[decision] != "" {
			decision = option.ID
			switch decision {
			case "", cancelDecision, "approved", "approved_for_session", "denied", "Always allow", "Always deny", "accept", "acceptForSession", "decline", "abort":
				return dialog, "", false
			}
			if pending.decisions[decision] != "" {
				return dialog, "", false
			}
		}
		pending.decisions[decision] = option.ID
		options = append(options, domain.PermissionDecisionOption{
			Const: decision,
			Option: domain.PermissionOptionMetadata{
				Kind:       optKind,
				OptionID:   option.ID,
				Name:       option.Name,
				NativeKind: option.Kind,
			},
		})
	}
	options = append(options, domain.PermissionDecisionOption{
		Const:  cancelDecision,
		Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel},
	})

	var toolCall map[string]any
	if len(params.ToolCall) > 0 {
		if err := json.Unmarshal(params.ToolCall, &toolCall); err != nil {
			return dialog, "", false
		}
	}
	toolCallID, _ := toolCall["toolCallId"].(string)
	meta := extractAgyPermissionMeta(toolCall, turnID, toolCallID)
	schemaJSON, availableDecisions, err := domain.BuildPermissionDialog(meta, options)
	if err != nil {
		return dialog, "", false
	}
	title, _ := toolCall["title"].(string)
	if strings.TrimSpace(title) == "" {
		title = "Antigravity permission"
	}
	dialog.Kind = "confirm"
	dialog.PayloadJSON, _ = json.Marshal(map[string]any{
		"title":              title,
		"toolCall":           params.ToolCall,
		"availableDecisions": availableDecisions,
	})
	dialog.SchemaJSON = schemaJSON
	return dialog, params.SessionID, true
}

func extractAgyPermissionMeta(toolCall map[string]any, turnID, toolCallID string) domain.PermissionMetadata {
	meta := domain.PermissionMetadata{
		TurnID:     turnID,
		ToolCallID: toolCallID,
		AnswerMode: domain.DialogAckModeWrittenToStdin,
	}
	if toolCall == nil {
		return meta
	}
	rawInput, rawInputPresent := toolCall["rawInput"]
	args, argsPresent := toolCall["args"]
	rawMap, rawOK := rawInput.(map[string]any)
	if rawInputPresent && rawInput != nil && !rawOK {
		return meta
	}
	argsMap, argsOK := args.(map[string]any)
	if argsPresent && args != nil && !argsOK {
		return meta
	}
	sources := []map[string]any{toolCall, rawMap, argsMap}
	command, ok := consistentStringField(sources, "CommandLine")
	if !ok {
		return meta
	}
	cwd, ok := consistentStringField(sources, "Cwd", "cwd")
	if !ok {
		return meta
	}
	summary, ok := consistentStringField(sources, "toolSummary")
	if !ok {
		return meta
	}
	meta.Command = command
	meta.Cwd = cwd
	meta.Summary = summary
	return meta
}

func consistentStringField(sources []map[string]any, keys ...string) (string, bool) {
	var found string
	for _, src := range sources {
		if src == nil {
			continue
		}
		for _, key := range keys {
			val, exists := src[key]
			if !exists || val == nil {
				continue
			}
			s, ok := val.(string)
			if !ok {
				return "", false
			}
			if s == "" {
				continue
			}
			if found != "" && found != s {
				return "", false
			}
			found = s
		}
	}
	return found, true
}

func buildElicitationDialog(pending *pendingDialog) (domain.Dialog, string, bool) {
	var dialog domain.Dialog
	if json.Unmarshal(pending.request.Params, &pending.payload) != nil || pending.payload == nil {
		return dialog, "", false
	}
	payload := pending.payload
	nativeID, validID := payload["sessionId"].(string)
	if payload["sessionId"] != nil && !validID {
		return dialog, "", false
	}
	if mode := payload["mode"]; mode != nil && mode != "form" {
		return dialog, "", false
	}
	payload["mode"] = "form"
	// ACP form requests can omit the MCP server name.
	if payload["serverName"] == nil {
		payload["serverName"] = "Antigravity"
	}
	if schema, ok := payload["requestedSchema"].(map[string]any); ok && schema["type"] == nil {
		schema["type"] = "object"
	}
	if domain.ValidateMCPElicitationRequest(payload) != nil {
		return dialog, "", false
	}
	dialog.Kind = domain.DialogKindMCPElicitation
	dialog.PayloadJSON, _ = json.Marshal(payload)
	dialog.SchemaJSON = json.RawMessage(`{"type":"object","required":["action"]}`)
	return dialog, nativeID, true
}

func (s *Session) RespondDialog(ctx context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	tr := s.tr.Load()
	if tr == nil {
		return writeOutcome(false, transport.ErrTransportClosed)
	}
	s.mu.Lock()
	dlg := s.dialogs[requestID]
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
		if s.closed || s.dialogs[requestID] != dlg || dlg.turn.stopping {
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
		if dlg.turn == turn {
			dlg.cancelled = true
			s.removeDialogLocked(dlg)
			dialogs = append(dialogs, dlg)
		}
	}
	return dialogs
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
	written, err := tr.Respond(ctx, dlg.request.RawID, dlg.refusal(), nil)
	dlg.answered = written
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

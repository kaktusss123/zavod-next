package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const questionID = "value"

type dialogWire struct {
	Title       string   `json:"title"`
	Message     string   `json:"message"`
	Placeholder string   `json:"placeholder"`
	Prefill     string   `json:"prefill"`
	Options     []string `json:"options"`
}

type pendingDialog struct {
	wireID  string
	dialog  domain.Dialog
	method  string
	options []string
	// Delivery and publication state below is protected by Session.mu.
	answerCancel context.CancelFunc
	answerDone   chan struct{}
	answered     bool
	published    bool
	retired      bool
}

func (s *Session) dialogID(wireID string) string {
	return fmt.Sprintf("%s:pi:%d:%s", s.spec.SessionID, s.spec.LaunchAttemptID, wireID)
}

func (s *Session) handleDialogEvent(kind string, raw json.RawMessage) error {
	var header struct {
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return err
	}
	if header.ID == "" {
		return nil
	}
	id := s.dialogID(header.ID)
	if kind == "extension_ui_dismiss" {
		s.mu.Lock()
		dialog := s.dialogs[id]
		if dialog != nil {
			s.retireDialogLocked(dialog)
		}
		s.mu.Unlock()
		if dialog != nil {
			ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
			defer cancel()
			s.cancelPublishedDialog(ctx, dialog)
		}
		return nil
	}
	switch header.Method {
	case "confirm", "select", "input", "editor":
	default:
		// One-way notifications use their own payload shapes.
		return nil
	}
	var frame dialogWire
	if err := json.Unmarshal(raw, &frame); err != nil {
		return err
	}

	var dialogKind string
	payload := map[string]any{"title": frame.Title}
	schema := map[string]any{"type": "object"}
	switch header.Method {
	case "confirm":
		dialogKind = "confirm"
		payload["message"] = frame.Message
		payload["availableDecisions"] = []string{"accept", "decline"}
	case "select", "input":
		dialogKind = "user_input"
		question := map[string]any{"id": questionID, "header": frame.Title, "question": frame.Title}
		if header.Method == "select" {
			question["options"] = frame.Options
		} else if frame.Placeholder != "" {
			question["question"] = frame.Placeholder
		}
		payload["questions"] = []any{question}
	case "editor":
		// The existing raw dialog editor can submit a multiline JSON string.
		dialogKind = "editor"
		payload["prefill"] = frame.Prefill
		schema["properties"] = map[string]any{"value": map[string]string{"type": "string"}}
		schema["required"] = []string{"value"}
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	schemaJSON, err := json.Marshal(schema)
	if err != nil {
		return err
	}

	dialog := &pendingDialog{
		wireID: header.ID, method: header.Method, options: frame.Options,
		dialog: domain.Dialog{
			RequestID: id, SessionID: s.spec.SessionID, StreamID: "root", Kind: dialogKind,
			SchemaJSON: schemaJSON, PayloadJSON: payloadJSON, State: domain.DialogStatePending,
			CreatedAt: time.Now().UTC(),
		},
	}
	s.mu.Lock()
	stopping := s.closed || (s.turn != nil && (s.turn.stopping || s.turn.settling))
	if s.dialogs[id] != nil {
		s.mu.Unlock()
		return nil
	}
	if !stopping && s.sink != nil {
		s.dialogs[id] = dialog
	}
	s.mu.Unlock()

	if stopping || s.sink == nil {
		s.cancelNativeAsync(dialog)
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	err = s.sink.OnDialogOpen(ctx, dialog.dialog)
	s.mu.Lock()
	current := s.dialogs[id] == dialog
	if err == nil {
		dialog.published = true
	} else if current {
		s.retireDialogLocked(dialog)
	}
	retired := dialog.retired
	s.mu.Unlock()
	switch {
	case err != nil && current:
		s.cancelNativeAsync(dialog)
	case err == nil && retired:
		// Stop or close may have removed it while the sink was persisting it.
		s.cancelPublishedDialog(ctx, dialog)
	}
	return nil
}

func (s *Session) RespondDialog(ctx context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	s.mu.Lock()
	dialog := s.dialogs[requestID]
	s.mu.Unlock()
	if dialog == nil {
		return conflict("dialog_not_pending")
	}
	params, err := dialog.parseAnswer(answer)
	if err != nil {
		return deliveryOutcome(false, err)
	}
	frame, err := encodeFrame(dialog.wireID, "extension_ui_response", params)
	if err != nil {
		return deliveryOutcome(false, err)
	}
	writeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	if s.closed || s.dialogs[requestID] != dialog || dialog.answerDone != nil {
		s.mu.Unlock()
		return conflict("dialog_not_pending")
	}
	dialog.answerCancel = cancel
	dialog.answerDone = make(chan struct{})
	s.mu.Unlock()

	withAttempt := guard.WithWriteAttempt
	guard.WithWriteAttempt = func(write func()) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.dialogs[requestID] != dialog {
			return domain.ErrLaunchSuperseded
		}
		return withWriteAttempt(withAttempt, write)
	}
	written, err := s.rpc.stdio.WriteFrameGuarded(writeCtx, frame, guard)
	s.mu.Lock()
	if written {
		dialog.answered = err == nil
		if s.dialogs[requestID] == dialog {
			delete(s.dialogs, requestID)
		}
	}
	close(dialog.answerDone)
	dialog.answerDone = nil
	dialog.answerCancel = nil
	s.mu.Unlock()
	return deliveryOutcome(written, err)
}

func (d *pendingDialog) parseAnswer(raw []byte) (map[string]any, error) {
	var answer map[string]any
	if json.Unmarshal(raw, &answer) != nil || len(answer) != 1 {
		return nil, invalidInput("expected one Pi dialog answer field")
	}
	if cancelled, exists := answer["cancelled"]; exists {
		if cancelled != true {
			return nil, invalidInput("cancelled must be true")
		}
		return map[string]any{"cancelled": true}, nil
	}
	if d.method == "confirm" {
		switch answer["decision"] {
		case "accept":
			return map[string]any{"confirmed": true}, nil
		case "decline":
			return map[string]any{"confirmed": false}, nil
		}
		if confirmed, ok := answer["confirmed"].(bool); ok {
			return map[string]any{"confirmed": confirmed}, nil
		}
		return nil, invalidInput("invalid Pi confirmation decision")
	}
	value, ok := answer["value"].(string)
	if answers, mapOK := answer["answers"].(map[string]any); mapOK && d.method != "editor" {
		question, _ := answers[questionID].(map[string]any)
		values, _ := question["answers"].([]any)
		if len(answers) == 1 && len(question) == 1 && len(values) == 1 {
			value, ok = values[0].(string)
		}
	}
	if !ok || (d.method == "select" && !slices.Contains(d.options, value)) {
		return nil, invalidInput("invalid Pi dialog value")
	}
	return map[string]any{"value": value}, nil
}

func (s *Session) takeDialogsLocked() []*pendingDialog {
	dialogs := make([]*pendingDialog, 0, len(s.dialogs))
	for _, dialog := range s.dialogs {
		s.retireDialogLocked(dialog)
		dialogs = append(dialogs, dialog)
	}
	return dialogs
}

func (s *Session) retireDialogLocked(dialog *pendingDialog) {
	delete(s.dialogs, dialog.dialog.RequestID)
	dialog.retired = true
	if dialog.answerCancel != nil {
		dialog.answerCancel()
	}
}

func (s *Session) cancelNativeAsync(dialog *pendingDialog) {
	go func() {
		<-s.ready
		if s.rpc == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), s.cfg.InterruptTimeout)
		defer cancel()
		s.cancelNativeDialog(ctx, dialog)
	}()
}

func (s *Session) cancelNativeDialog(ctx context.Context, dialog *pendingDialog) {
	s.mu.Lock()
	answerDone := dialog.answerDone
	s.mu.Unlock()
	if answerDone != nil {
		select {
		case <-answerDone:
		case <-ctx.Done():
			return
		}
	}
	frame, err := encodeFrame(dialog.wireID, "extension_ui_response", map[string]any{"cancelled": true})
	if err != nil {
		return
	}
	guard := domain.DeliveryGuard{BeforeWrite: func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if dialog.answered {
			return domain.ErrLaunchSuperseded
		}
		return nil
	}}
	_, _ = s.rpc.stdio.WriteFrameGuarded(ctx, frame, guard)
}

func (s *Session) cancelDialogs(ctx context.Context, dialogs []*pendingDialog) {
	for _, dialog := range dialogs {
		s.cancelNativeDialog(ctx, dialog)
	}
	for _, dialog := range dialogs {
		s.cancelPublishedDialog(ctx, dialog)
	}
}

func (s *Session) cancelPublishedDialog(ctx context.Context, dialog *pendingDialog) {
	s.mu.Lock()
	published := dialog.published && !dialog.answered
	dialog.published = false
	s.mu.Unlock()
	if published {
		id := dialog.dialog.RequestID
		if err := s.sink.OnDialogCancel(ctx, id); err != nil {
			slog.Warn("Cannot cancel Pi dialog", "request_id", id, "error", err)
		}
	}
}

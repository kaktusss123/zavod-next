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
	askV2   *askV2Select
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

	var parsedAskV2 *askV2Select
	if header.Method == "select" {
		if parsed, ok := parseAskV2Select(frame.Title, frame.Options); ok {
			parsedAskV2 = parsed
		}
	}

	if header.Method == "select" || header.Method == "input" {
		s.mu.Lock()
		stopping := s.closed || (s.turn != nil && (s.turn.stopping || s.turn.settling))
		if stopping || s.sink == nil {
			s.askV2Cont = nil
			s.mu.Unlock()
			s.respondNativeAsync(header.ID, map[string]any{"cancelled": true})
			return nil
		}
		if s.askV2Cont != nil {
			if s.askV2Cont.matches(header.Method, frame.Title, parsedAskV2) &&
				(header.Method != "select" || slices.Contains(frame.Options, s.askV2Cont.steps[0].value)) {
				autoValue := s.askV2Cont.steps[0].value
				if len(s.askV2Cont.steps) == 1 {
					s.askV2Cont = nil
				} else {
					s.askV2Cont.steps = s.askV2Cont.steps[1:]
				}
				s.mu.Unlock()
				s.respondNativeAsync(header.ID, map[string]any{"value": autoValue})
				return nil
			}
			s.askV2Cont = nil
		}
		if parsedAskV2 != nil && parsedAskV2.isReview && parsedAskV2.submitWire != "" {
			seen := (parsedAskV2.invocationID != "" && s.askV2SeenInvocation == parsedAskV2.invocationID) ||
				(parsedAskV2.invocationID == "" && s.askV2AnsweredAny)
			if seen {
				s.mu.Unlock()
				s.respondNativeAsync(header.ID, map[string]any{"value": parsedAskV2.submitWire})
				return nil
			}
		}
		s.mu.Unlock()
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
		var question map[string]any
		if parsedAskV2 != nil {
			question = parsedAskV2.questionPayload()
		} else {
			question = map[string]any{"id": questionID, "header": frame.Title, "question": frame.Title}
			if header.Method == "select" {
				question["options"] = frame.Options
			} else if frame.Placeholder != "" {
				question["question"] = frame.Placeholder
			}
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
		wireID: header.ID, method: header.Method, options: frame.Options, askV2: parsedAskV2,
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
	params, nextCont, err := dialog.parseAnswer(answer)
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

	var (
		installedAskV2 bool
		prevCont       *askV2Continuation
		prevInv        string
		prevAny        bool
	)
	withAttempt := guard.WithWriteAttempt
	guard.WithWriteAttempt = func(write func()) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.dialogs[requestID] != dialog {
			return domain.ErrLaunchSuperseded
		}
		if dialog.askV2 != nil && params["cancelled"] == nil {
			prevCont, prevInv, prevAny = s.askV2Cont, s.askV2SeenInvocation, s.askV2AnsweredAny
			s.askV2Cont = nextCont
			if !dialog.askV2.isReview {
				s.askV2AnsweredAny = true
				if dialog.askV2.invocationID != "" {
					s.askV2SeenInvocation = dialog.askV2.invocationID
				}
			}
			installedAskV2 = true
		}
		return withWriteAttempt(withAttempt, write)
	}
	written, err := s.rpc.stdio.WriteFrameGuarded(writeCtx, frame, guard)
	s.mu.Lock()
	if installedAskV2 && (!written || err != nil) {
		if s.askV2Cont == nextCont {
			s.askV2Cont = prevCont
		}
		s.askV2SeenInvocation = prevInv
		s.askV2AnsweredAny = prevAny
	}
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

func (d *pendingDialog) parseAnswer(raw []byte) (map[string]any, *askV2Continuation, error) {
	var answer map[string]any
	if json.Unmarshal(raw, &answer) != nil || len(answer) != 1 {
		return nil, nil, invalidInput("expected one Pi dialog answer field")
	}
	if cancelled, exists := answer["cancelled"]; exists {
		if cancelled != true {
			return nil, nil, invalidInput("cancelled must be true")
		}
		return map[string]any{"cancelled": true}, nil, nil
	}
	if d.method == "confirm" {
		switch answer["decision"] {
		case "accept":
			return map[string]any{"confirmed": true}, nil, nil
		case "decline":
			return map[string]any{"confirmed": false}, nil, nil
		}
		if confirmed, ok := answer["confirmed"].(bool); ok {
			return map[string]any{"confirmed": confirmed}, nil, nil
		}
		return nil, nil, invalidInput("invalid Pi confirmation decision")
	}
	var values []string
	var ok bool
	if value, strOK := answer["value"].(string); strOK {
		values = []string{value}
		ok = true
	}
	if answers, mapOK := answer["answers"].(map[string]any); mapOK && d.method != "editor" {
		question, _ := answers[questionID].(map[string]any)
		rawValues, _ := question["answers"].([]any)
		if len(answers) == 1 && len(question) == 1 && len(rawValues) >= 1 {
			parsedValues := make([]string, 0, len(rawValues))
			allStrings := true
			for _, item := range rawValues {
				s, isStr := item.(string)
				if !isStr {
					allStrings = false
					break
				}
				parsedValues = append(parsedValues, s)
			}
			if allStrings {
				values = parsedValues
				ok = true
			}
		}
	}
	if !ok {
		return nil, nil, invalidInput("invalid Pi dialog value")
	}
	if d.askV2 != nil {
		immediate, cont, err := d.askV2.resolveAnswers(values)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"value": immediate}, cont, nil
	}
	if len(values) != 1 || (d.method == "select" && !slices.Contains(d.options, values[0])) {
		return nil, nil, invalidInput("invalid Pi dialog value")
	}
	return map[string]any{"value": values[0]}, nil, nil
}

func (s *Session) takeDialogsLocked() []*pendingDialog {
	s.askV2Cont = nil
	s.askV2SeenInvocation = ""
	s.askV2AnsweredAny = false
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

func (s *Session) respondNativeAsync(wireID string, params map[string]any) {
	go func() {
		<-s.ready
		if s.rpc == nil {
			return
		}
		frame, err := encodeFrame(wireID, "extension_ui_response", params)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(s.closeCtx, s.cfg.InterruptTimeout)
		defer cancel()
		_, _ = s.rpc.stdio.WriteFrameGuarded(ctx, frame, domain.DeliveryGuard{})
	}()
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

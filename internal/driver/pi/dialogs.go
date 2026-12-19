package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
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
	wireID            string
	dialog            domain.Dialog
	method            string
	options           []string
	askV2             *askV2Select
	askV2Review       bool
	askV2InvocationID string
	// Delivery and publication state below is protected by Session.mu.
	answerCancel context.CancelFunc
	answerDone   chan struct{}
	answered     bool
	published    bool
	retired      bool
}

type askV2FollowUp struct {
	wireID     string
	unexpected bool
	aborted    bool
}

type askV2Waiter struct {
	requestID string
	cont      *askV2Continuation
	ch        chan askV2FollowUp
}

func (s *Session) dialogID(wireID string) string {
	return fmt.Sprintf("%s:pi:%d:%s", s.spec.SessionID, s.spec.LaunchAttemptID, wireID)
}

func (s *Session) handleDialogEvent(kind string, raw json.RawMessage) error {
	var header struct {
		ID         string `json:"id"`
		Method     string `json:"method"`
		StatusKey  string `json:"statusKey"`
		StatusText string `json:"statusText"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return err
	}
	if s.spec.Analysis != nil && kind == "extension_ui_request" && header.Method == "setStatus" && header.StatusKey == "analysis-v1" {
		s.analysisReady.Store(header.StatusText == "ready")
		return nil
	}
	if header.ID == "" {
		return nil
	}
	id := s.dialogID(header.ID)
	if kind == "extension_ui_dismiss" {
		s.mu.Lock()
		dialog := s.findDialogByWireIDLocked(id, header.ID)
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

	s.mu.Lock()
	stopping := s.closed || (s.turn != nil && (s.turn.stopping || s.turn.settling))
	if stopping || s.sink == nil {
		s.abortAskV2WaitLocked()
		s.mu.Unlock()
		s.cancelNativeAsync(&pendingDialog{wireID: header.ID})
		return nil
	}
	if waiter := s.askV2Wait; waiter != nil {
		if (header.Method == "select" || header.Method == "input") &&
			waiter.cont.matches(header.Method, frame.Title, parsedAskV2) &&
			(header.Method != "select" || slices.Contains(frame.Options, waiter.cont.steps[0].value)) {
			s.askV2Wait = nil
			waiter.ch <- askV2FollowUp{wireID: header.ID}
			s.mu.Unlock()
			return nil
		}
		// Unexpected dialog arrived instead of the awaited continuation step:
		// fail the waiting RespondDialog as uncertain and open this dialog normally.
		s.askV2Wait = nil
		waiter.ch <- askV2FollowUp{unexpected: true}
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
	stopping = s.closed || (s.turn != nil && (s.turn.stopping || s.turn.settling))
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
	if dialog == nil {
		s.mu.Unlock()
		return conflict("dialog_not_pending")
	}
	wireID := dialog.wireID
	askV2 := dialog.askV2
	markReview := dialog.askV2Review
	reviewInvocation := dialog.askV2InvocationID
	params, nextCont, err := dialog.parseAnswer(answer)
	s.mu.Unlock()
	if err != nil {
		return deliveryOutcome(false, err)
	}
	frame, err := encodeFrame(wireID, "extension_ui_response", params)
	if err != nil {
		return deliveryOutcome(false, err)
	}
	writeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	if s.closed || s.dialogs[requestID] != dialog || dialog.answerDone != nil || dialog.wireID != wireID {
		s.mu.Unlock()
		return conflict("dialog_not_pending")
	}
	answerDone := make(chan struct{})
	dialog.answerCancel = cancel
	dialog.answerDone = answerDone
	s.mu.Unlock()

	finishDialogLocked := func(deleteDialog, answered bool) {
		if s.askV2Wait != nil && s.askV2Wait.requestID == requestID {
			s.askV2Wait = nil
		}
		if answered {
			dialog.answered = true
		}
		if deleteDialog && s.dialogs[requestID] == dialog {
			delete(s.dialogs, requestID)
		}
		close(answerDone)
		dialog.answerDone = nil
		dialog.answerCancel = nil
	}
	finishDialog := func(deleteDialog, answered bool) {
		s.mu.Lock()
		finishDialogLocked(deleteDialog, answered)
		s.mu.Unlock()
	}

	if askV2 != nil && params["cancelled"] == nil && !askV2.isReview {
		markReview = true
		reviewInvocation = askV2.invocationID
	}
	if params["cancelled"] != nil {
		markReview = false
	}

	stepGuard := func(nextWait *askV2Waiter, markAskV2Answered bool) domain.DeliveryGuard {
		g := guard
		onWriteComplete := g.OnWriteComplete
		if nextWait != nil || markAskV2Answered {
			// OnWriteComplete runs synchronously inside WithWriteAttempt (holding s.mu)
			// right after the full frame including the trailing newline is written.
			g.OnWriteComplete = func() {
				if nextWait != nil {
					s.askV2Wait = nextWait
				}
				if markAskV2Answered {
					s.askV2AnsweredAny = true
					if reviewInvocation != "" {
						s.askV2SeenInvocation = reviewInvocation
					}
				}
				if onWriteComplete != nil {
					onWriteComplete()
				}
			}
		}
		withAttempt := g.WithWriteAttempt
		g.WithWriteAttempt = func(write func()) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.closed || s.dialogs[requestID] != dialog {
				return domain.ErrLaunchSuperseded
			}
			return withWriteAttempt(withAttempt, write)
		}
		return g
	}

	var nextWait *askV2Waiter
	if nextCont != nil {
		nextWait = &askV2Waiter{
			requestID: requestID,
			cont:      nextCont,
			ch:        make(chan askV2FollowUp, 1),
		}
	}

	written, err := s.rpc.stdio.WriteFrameGuarded(writeCtx, frame, stepGuard(nextWait, markReview && nextCont == nil))
	if err != nil || nextCont == nil {
		finishDialog(written, written && err == nil)
		return deliveryOutcome(written, err)
	}

	// Step 0 already wrote to Pi; settle synchronously only after the final step
	// writes cleanly so partial composite answers never report delivered.
	isSingleOther := askV2 != nil && !askV2.multi && len(nextCont.steps) == 1 && nextCont.steps[0].method == "input"
	remaining := nextCont.steps
	waiter := nextWait

	for i, step := range remaining {
		waitTimer := time.NewTimer(eventTimeout)
		var followUp askV2FollowUp
		var waitErr error
		select {
		case followUp = <-waiter.ch:
			waitTimer.Stop()
		case <-writeCtx.Done():
			waitTimer.Stop()
			waitErr = writeCtx.Err()
		case <-s.closeCtx.Done():
			waitTimer.Stop()
			waitErr = transport.ErrTransportClosed
		case <-waitTimer.C:
			waitErr = context.DeadlineExceeded
		}
		if waitErr != nil || followUp.unexpected || followUp.aborted {
			finishDialog(true, false)
			switch {
			case waitErr != nil:
				return deliveryOutcome(true, waitErr)
			case followUp.unexpected:
				return domain.DeliveryOutcome{
					State:     domain.DeliveryStateUncertain,
					ErrorCode: "unexpected_followup_dialog",
					Err:       errors.New("unexpected Pi follow-up dialog"),
				}
			default:
				return deliveryOutcome(true, domain.ErrLaunchSuperseded)
			}
		}

		s.mu.Lock()
		if s.closed || dialog.retired || s.dialogs[requestID] != dialog {
			finishDialogLocked(true, false)
			s.mu.Unlock()
			return deliveryOutcome(true, domain.ErrLaunchSuperseded)
		}
		dialog.wireID = followUp.wireID
		s.mu.Unlock()

		stepFrame, encErr := encodeFrame(followUp.wireID, "extension_ui_response", map[string]any{"value": step.value})
		if encErr != nil {
			finishDialog(true, false)
			return domain.DeliveryOutcome{
				State:     domain.DeliveryStateUncertain,
				ErrorCode: "encode_failed",
				Err:       encErr,
			}
		}

		isLast := i == len(remaining)-1
		var stepNextWait *askV2Waiter
		if !isLast {
			stepNextWait = &askV2Waiter{
				requestID: requestID,
				cont: &askV2Continuation{
					invocationID: nextCont.invocationID,
					qid:          nextCont.qid,
					title:        nextCont.title,
					steps:        remaining[i+1:],
				},
				ch: make(chan askV2FollowUp, 1),
			}
		}

		stepWritten, stepErr := s.rpc.stdio.WriteFrameGuarded(writeCtx, stepFrame, stepGuard(stepNextWait, markReview && isLast))
		if stepErr != nil {
			if isSingleOther && !stepWritten {
				s.mu.Lock()
				live := !s.closed && !dialog.retired && s.dialogs[requestID] == dialog
				if live {
					// Pi is now awaiting only the follow-up input prompt and zero bytes
					// of the text were written; convert in-place so a retry sends only
					// the text to followUp.wireID.
					dialog.wireID = followUp.wireID
					dialog.method = "input"
					dialog.askV2 = nil
					dialog.askV2Review = markReview
					dialog.askV2InvocationID = reviewInvocation
					finishDialogLocked(false, false)
					s.mu.Unlock()
					return deliveryOutcome(false, stepErr)
				}
				finishDialogLocked(true, false)
				s.mu.Unlock()
				return deliveryOutcome(true, stepErr)
			}
			finishDialog(true, false)
			return deliveryOutcome(true, stepErr)
		}
		waiter = stepNextWait
	}

	finishDialog(true, true)
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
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

func (s *Session) findDialogByWireIDLocked(requestID, wireID string) *pendingDialog {
	if dialog := s.dialogs[requestID]; dialog != nil {
		return dialog
	}
	for _, dialog := range s.dialogs {
		if dialog.wireID == wireID {
			return dialog
		}
	}
	return nil
}

func (s *Session) abortAskV2WaitLocked() {
	if s.askV2Wait == nil {
		return
	}
	w := s.askV2Wait
	s.askV2Wait = nil
	select {
	case w.ch <- askV2FollowUp{aborted: true}:
	default:
	}
}

func (s *Session) takeDialogsLocked() []*pendingDialog {
	s.abortAskV2WaitLocked()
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
	if s.askV2Wait != nil && s.askV2Wait.requestID == dialog.dialog.RequestID {
		s.abortAskV2WaitLocked()
	}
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
	s.mu.Lock()
	wireID := dialog.wireID
	s.mu.Unlock()
	frame, err := encodeFrame(wireID, "extension_ui_response", map[string]any{"cancelled": true})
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

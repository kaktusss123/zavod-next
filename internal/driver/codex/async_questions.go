package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// request_user_input_async emits a completed agentMessage without a JSON-RPC
// request ID. Its answer is a user message for the originating turn only.
func (s *Session) openAsyncQuestions(ctx context.Context, n itemNotification, item threadItemWire) bool {
	if n.ThreadID != s.NativeSessionID() || n.TurnID == "" || item.ID == "" {
		return false
	}
	var questions []struct {
		Title   string
		Options []string
	}
	if json.Unmarshal(item.Questions, &questions) != nil || len(questions) == 0 {
		return false
	}
	form := make([]map[string]any, len(questions))
	for i, q := range questions {
		if strings.TrimSpace(q.Title) == "" {
			return false
		}
		form[i] = map[string]any{
			"id": asyncQuestionID(i), "question": q.Title, "options": q.Options, "isOther": true,
		}
	}
	params, err := json.Marshal(map[string]any{
		"threadId": n.ThreadID, "turnId": n.TurnID, "itemId": item.ID, "questions": form,
	})
	if err != nil {
		return false
	}
	s.turnMu.Lock()
	turn := s.activeTurn
	if turn == nil || turn.nativeID != n.TurnID {
		s.turnMu.Unlock()
		return false
	}
	if turn.questionItems == nil {
		turn.questionItems = make(map[string]bool)
	}
	seen := turn.questionItems[item.ID]
	turn.questionItems[item.ID] = true
	s.turnMu.Unlock()
	if seen {
		return true
	}

	const method = "item/tool/requestUserInput"
	kind, schema, payload := s.buildDialogSpec(method, params, "root")
	return s.openDialog(ctx, "root", kind, schema, pendingDialog{
		method: method, params: payload, asyncTurnID: n.TurnID,
	}) == nil
}

func asyncQuestionID(i int) string {
	return fmt.Sprintf("question_%d", i+1)
}

// Forms can be answered out of order. Codex uses the tool call ID as the
// message item ID. Reference it without echoing the prompts as user input.
func asyncAnswerText(itemID string, answers map[string]map[string][]string) string {
	lines := make([]string, len(answers))
	for i := range lines {
		text := strings.Join(answers[asyncQuestionID(i)]["answers"], "\n")
		if len(lines) > 1 {
			text = fmt.Sprintf("%d. %s", i+1, text)
		}
		lines[i] = text
	}
	return fmt.Sprintf("Reply to request_user_input_async (call_id=%q)\n%s", itemID, strings.Join(lines, "\n"))
}

func (s *Session) sendAsyncAnswer(ctx context.Context, requestID string, params turnSteerParams, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	ctx, cancel := context.WithTimeout(ctx, s.dialogResponseTimeout())
	defer cancel()
	res := s.tr.Load().CallGuarded(ctx, "turn/steer", params, s.liveGuard(guard))
	if !res.Written && errors.Is(res.Err, domain.ErrNotFound) {
		return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "dialog_not_found", Err: res.Err}
	}
	// This is a dialog delivery, not a second tracked input command.
	out := s.resolveSteerCall(steerCallTarget{expectedTurnID: params.ExpectedTurnID}, res)
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	if out.State != domain.DeliveryStateNotSent {
		delete(s.pendingDialogs, requestID)
	} else if dlg, ok := s.pendingDialogs[requestID]; ok && res.RPCError != nil {
		dlg.awaitingAck = false
		s.pendingDialogs[requestID] = dlg
	}
	return out
}

func (s *Session) cancelAsyncQuestions(ctx context.Context, turnID string) {
	var ids []string
	s.eventMu.Lock()
	for id, dlg := range s.pendingDialogs {
		if dlg.asyncTurnID == turnID {
			delete(s.pendingDialogs, id)
			ids = append(ids, id)
		}
	}
	s.eventMu.Unlock()
	if s.sink != nil {
		for _, id := range ids {
			_ = s.sink.OnDialogCancel(ctx, id)
		}
	}
}

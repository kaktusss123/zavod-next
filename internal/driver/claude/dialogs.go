package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type request struct {
	Subtype, Description string
	Name                 string `json:"tool_name"`
	ToolID               string `json:"tool_use_id"`
	Input                json.RawMessage
}
type question struct {
	ID       string `json:"id"`
	Header   string `json:"header"`
	Question string `json:"question"`
	Options  []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"options"`
	Multi bool `json:"multiSelect"`
	Other bool `json:"isOther"`
}
type dialog struct {
	wire      string
	req       request
	questions []question
	cancel    context.CancelFunc
}

func (s *session) dialogID(wire string) string {
	return fmt.Sprintf("%s:claude:%d:%s", s.spec.SessionID, s.spec.LaunchAttemptID, wire)
}

func (d *dialog) build(id, turnID, dir string) (domain.Dialog, error) {
	out := domain.Dialog{RequestID: id, StreamID: "root"}
	var input struct {
		Questions []question
		Command   string
		File      string `json:"file_path"`
	}
	if json.Unmarshal(d.req.Input, &input) != nil {
		return out, domain.ErrBadRequest
	}
	if d.req.Name == "AskUserQuestion" {
		if len(input.Questions) == 0 {
			return out, domain.ErrBadRequest
		}
		d.questions = input.Questions
		seen := map[string]bool{}
		for i := range d.questions {
			q := &d.questions[i]
			if q.Question == "" || seen[q.Question] {
				return out, domain.ErrBadRequest
			}
			seen[q.Question] = true
			q.ID = "q" + strconv.Itoa(i)
			q.Other = true
		}
		out.Kind = "user_input"
		out.SchemaJSON = json.RawMessage(`{"type":"object","required":["answers"],"properties":{"answers":{"type":"object","additionalProperties":{"type":"object","required":["answers"],"properties":{"answers":{"type":"array","items":{"type":"string"}}}}}}}`)
		out.PayloadJSON, _ = json.Marshal(map[string]any{"questions": d.questions})
		return out, nil
	}
	meta := domain.PermissionMetadata{TurnID: turnID, ToolCallID: d.req.ToolID, ActionKind: domain.PermissionActionKindOther, Cwd: dir, Reason: d.req.Description, Summary: d.req.Name, AnswerMode: domain.DialogAckModeWrittenToStdin}
	switch d.req.Name {
	case "Bash":
		meta.ActionKind = domain.PermissionActionKindExecute
		meta.Command = input.Command
	case "Read":
		meta.ActionKind = domain.PermissionActionKindRead
		meta.Target = input.File
	case "Write":
		meta.ActionKind = domain.PermissionActionKindWrite
		meta.Target = input.File
	case "Edit":
		meta.ActionKind = domain.PermissionActionKindEdit
		meta.Target = input.File
	default:
		if strings.HasPrefix(d.req.Name, "mcp__") {
			meta.ActionKind = domain.PermissionActionKindMCP
		}
	}
	schema, options, err := domain.BuildPermissionDialog(meta, []domain.PermissionDecisionOption{
		{Const: "allow", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
		{Const: "deny", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce}},
	})
	out.Kind = "confirm"
	out.SchemaJSON = schema
	out.PayloadJSON, _ = json.Marshal(map[string]any{"availableDecisions": options, "toolName": d.req.Name, "input": d.req.Input, "command": meta.Command, "reason": meta.Reason})
	return out, err
}

func (s *session) openDialog(ctx context.Context, t *turn, wire string, req request, secret bool) error {
	if wire == "" || req.Subtype != "can_use_tool" || req.Name == "" || secret {
		return errors.New("unsupported Claude Code control request")
	}
	id := s.dialogID(wire)
	d := &dialog{wire: wire, req: req}
	out, err := d.build(id, t.id, s.spec.WorkspaceDir)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if t.stopping || s.closed {
		s.mu.Unlock()
		return nil
	}
	if s.dialogs[id] != nil {
		s.mu.Unlock()
		return errors.New("duplicate Claude Code request")
	}
	s.dialogs[id] = d
	s.mu.Unlock()
	return s.sink.OnDialogOpen(ctx, out)
}

func (s *session) cancelDialog(ctx context.Context, id string) error {
	s.mu.Lock()
	d := s.dialogs[id]
	delete(s.dialogs, id)
	if d != nil && d.cancel != nil {
		d.cancel()
	}
	s.mu.Unlock()
	if d == nil {
		return nil
	}
	return s.sink.OnDialogCancel(ctx, id)
}

func (d *dialog) answer(raw []byte) ([]byte, error) {
	var a struct {
		Decision  string
		Cancelled bool
		Answers   map[string]struct{ Answers []string }
	}
	if json.Unmarshal(raw, &a) != nil {
		return nil, domain.ErrBadRequest
	}
	var data any
	switch {
	case a.Cancelled || (len(d.questions) == 0 && a.Decision == "deny"):
		data = map[string]string{"behavior": "deny", "message": "Declined by user"}
	case len(d.questions) > 0:
		if len(a.Answers) != len(d.questions) {
			return nil, domain.ErrBadRequest
		}
		answers := make(map[string]string)
		for _, q := range d.questions {
			list := a.Answers[q.ID].Answers
			if len(list) == 0 || (!q.Multi && len(list) != 1) {
				return nil, domain.ErrBadRequest
			}
			answers[q.Question] = strings.Join(list, ", ")
		}
		var input map[string]json.RawMessage
		if json.Unmarshal(d.req.Input, &input) != nil || input == nil {
			return nil, domain.ErrBadRequest
		}
		input["answers"], _ = json.Marshal(answers)
		data = map[string]any{"behavior": "allow", "updatedInput": input}
	case a.Decision == "allow":
		data = map[string]any{"behavior": "allow", "updatedInput": d.req.Input}
	default:
		return nil, domain.ErrBadRequest
	}
	return json.Marshal(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": d.wire, "response": data}})
}

func (s *session) RespondDialog(ctx context.Context, id string, answer []byte, g domain.DeliveryGuard) domain.DeliveryOutcome {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s.mu.Lock()
	d := s.dialogs[id]
	t := s.turn
	if d == nil || d.cancel != nil || t == nil || t.stopping {
		s.mu.Unlock()
		return notSent(domain.ErrConflict, "dialog_not_pending")
	}
	d.cancel = cancel
	s.mu.Unlock()
	defer func() { s.mu.Lock(); d.cancel = nil; s.mu.Unlock() }()
	b, err := d.answer(answer)
	if err != nil {
		return notSent(err, "claude_invalid_answer")
	}
	complete := g.OnWriteComplete
	g.OnWriteComplete = func() {
		delete(s.dialogs, id)
		if complete != nil {
			complete()
		}
	}
	written, err := s.WriteFrameGuarded(ctx, b, s.guard(g, func() bool { return s.dialogs[id] == d && s.turn == t && !t.stopping }))
	if err == nil {
		return delivered()
	}
	if written {
		return uncertain(err)
	}
	s.mu.Lock()
	gone := s.dialogs[id] != d || t.stopping || s.closed
	s.mu.Unlock()
	if gone {
		return notSent(err, "dialog_not_pending")
	}
	return notSent(err, "claude_answer_failed")
}

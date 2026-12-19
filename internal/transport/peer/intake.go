package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	methodAcceptCommand       = "accept_command"
	methodGetCommandReceipt   = "get_command_receipt"
	methodAcceptCommandUpload = "accept_command_upload"
)

func (h *Hub) AcceptCommand(ctx context.Context, submission domain.IntakeSubmission) (domain.IntakeReceipt, error) {
	needsSnooze := intakePatchContainsSnooze(submission.Request)
	needsTask := intakeContainsSessionTask(submission.Request)
	needsPlaybooks := intakeUsesPlaybook(submission.Request)
	if needsSnooze || needsTask || needsPlaybooks {
		conn, ok := h.getPeer(submission.Address.NodeID)
		if !ok {
			return domain.IntakeReceipt{}, domain.ErrNodeOffline
		}
		if needsPlaybooks && conn.scheduleVersion < playbookVersion {
			return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
		}
		info := conn.nodeInfoSnapshot()
		if needsSnooze && !info.SupportsServerSnooze {
			return domain.IntakeReceipt{}, fmt.Errorf("%w: peer does not support server snooze", domain.ErrUnsupportedCapability)
		}
		if needsTask && !info.SupportsSessionTask {
			return domain.IntakeReceipt{}, fmt.Errorf("%w: peer does not support session task", domain.ErrUnsupportedCapability)
		}
	}
	return h.commandRPC(ctx, submission.Address, methodAcceptCommand, submission, nil)
}

// Older owners may silently discard new fields and create a reminder.
func intakeUsesPlaybook(raw json.RawMessage) bool {
	var env struct {
		Operation domain.IntakeOperation
		Body      domain.ScheduleChange
	}
	if json.Unmarshal(raw, &env) != nil || env.Operation != domain.IntakeSchedule {
		return false
	}
	c := env.Body
	return c.Action == "save_playbook" || c.Action == "run_playbook" || c.Action == "rerun_playbook" || c.Playbook != nil || c.PlaybookID != "" || c.Spec != nil && c.Spec.PlaybookID != ""
}

func intakePreparesProjects(raw json.RawMessage) bool {
	var env struct {
		Operation domain.IntakeOperation   `json:"operation"`
		Body      domain.SessionGitOptions `json:"body"`
	}
	return json.Unmarshal(raw, &env) == nil && env.Operation == domain.IntakeCreate && env.Body.RequiresGitPreparation()
}

func intakeContainsSessionTask(raw json.RawMessage) bool {
	var env struct {
		Operation string `json:"operation"`
		Body      struct {
			Task      json.RawMessage `json:"task"`
			TaskPatch json.RawMessage `json:"taskPatch"`
		} `json:"body"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	nonNull := func(field json.RawMessage) bool {
		trimmed := bytes.TrimSpace(field)
		return len(trimmed) > 0 && string(trimmed) != "null"
	}
	switch domain.IntakeOperation(env.Operation) {
	case domain.IntakeCreate:
		return nonNull(env.Body.Task)
	case domain.IntakePatch:
		return nonNull(env.Body.TaskPatch)
	default:
		return false
	}
}

func intakePatchContainsSnooze(raw json.RawMessage) bool {
	var env struct {
		Operation string `json:"operation"`
		Body      struct {
			Snooze json.RawMessage `json:"snooze"`
		} `json:"body"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	return domain.IntakeOperation(env.Operation) == domain.IntakePatch &&
		len(bytes.TrimSpace(env.Body.Snooze)) > 0 &&
		string(bytes.TrimSpace(env.Body.Snooze)) != "null"
}

func (h *Hub) GetCommandReceipt(ctx context.Context, address domain.IntakeAddress) (domain.IntakeReceipt, error) {
	return h.commandRPC(ctx, address, methodGetCommandReceipt, address, nil)
}

func (h *Hub) AcceptCommandUpload(ctx context.Context, upload domain.IntakeUploadRequest, content io.Reader) (domain.IntakeReceipt, error) {
	if content == nil {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: upload content is required", domain.ErrBadRequest)
	}
	conn, ok := h.getPeer(upload.Address.NodeID)
	if !ok {
		return domain.IntakeReceipt{}, domain.ErrNodeOffline
	}
	info := conn.nodeInfoSnapshot()
	if !info.SupportsCommandIntake || !conn.binaryFrames {
		return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
	}
	if upload.Address.NodeEpoch == "" {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: nodeEpoch is required", domain.ErrBadRequest)
	}
	if upload.Address.NodeEpoch != info.NodeEpoch {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: command belongs to a different node generation", domain.ErrConflict)
	}
	if conn.fileStreams {
		var receipt domain.IntakeReceipt
		if _, err := h.streamUploadToPeer(ctx, conn, methodAcceptCommandUpload, upload, content, &receipt); err != nil {
			return domain.IntakeReceipt{}, err
		}
		if receipt.Address != upload.Address || receipt.Operation == "" || receipt.State == "" {
			return domain.IntakeReceipt{}, domain.ErrPeerUncertain
		}
		return receipt, nil
	}
	data, err := h.readBoundedUpload(content)
	if err != nil {
		return domain.IntakeReceipt{}, err
	}
	if data == nil {
		data = []byte{}
	}
	return h.commandRPC(ctx, upload.Address, methodAcceptCommandUpload, upload, data)
}

func (h *Hub) commandRPC(ctx context.Context, address domain.IntakeAddress, method string, request any, data []byte) (domain.IntakeReceipt, error) {
	var receipt domain.IntakeReceipt
	conn, ok := h.getPeer(address.NodeID)
	if !ok {
		return receipt, domain.ErrNodeOffline
	}
	info := conn.nodeInfoSnapshot()
	if !info.SupportsCommandIntake || (data != nil && !conn.binaryFrames) {
		return receipt, domain.ErrUnsupportedCapability
	}
	if address.NodeEpoch == "" {
		return receipt, fmt.Errorf("%w: nodeEpoch is required", domain.ErrBadRequest)
	}
	if method != methodGetCommandReceipt && address.NodeEpoch != info.NodeEpoch {
		return receipt, fmt.Errorf("%w: command belongs to a different node generation", domain.ErrConflict)
	}
	if err := h.callStrictRPCOnPeer(ctx, conn, method, request, data, &receipt); err != nil {
		return domain.IntakeReceipt{}, err
	}
	if receipt.Address != address || receipt.Operation == "" || receipt.State == "" {
		return domain.IntakeReceipt{}, domain.ErrPeerUncertain
	}
	return receipt, nil
}

func (s *localResponder) dispatchCommandRPC(ctx context.Context, method string, raw json.RawMessage, data []byte) (domain.IntakeReceipt, error) {
	eng, ok := s.engine.(domain.IntakeService)
	if !ok {
		return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
	}
	switch method {
	case methodAcceptCommand:
		var req domain.IntakeSubmission
		if err := json.Unmarshal(raw, &req); err != nil {
			return domain.IntakeReceipt{}, domain.ErrBadRequest
		}
		return eng.AcceptCommand(ctx, req)
	case methodGetCommandReceipt:
		var address domain.IntakeAddress
		if err := json.Unmarshal(raw, &address); err != nil {
			return domain.IntakeReceipt{}, domain.ErrBadRequest
		}
		return eng.GetCommandReceipt(ctx, address)
	case methodAcceptCommandUpload:
		var req domain.IntakeUploadRequest
		if err := json.Unmarshal(raw, &req); err != nil || data == nil {
			return domain.IntakeReceipt{}, domain.ErrBadRequest
		}
		return eng.AcceptCommandUpload(ctx, req, bytes.NewReader(data))
	default:
		return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
	}
}

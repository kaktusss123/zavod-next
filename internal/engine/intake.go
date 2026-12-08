package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.IntakeService = (*Engine)(nil)

type intakeEnvelope struct {
	Operation domain.IntakeOperation `json:"operation"`
	SessionID string                 `json:"sessionId,omitempty"`
	Body      json.RawMessage        `json:"body,omitempty"`
}

func (e *Engine) intakeStore(ctx context.Context, address domain.IntakeAddress) (domain.IntakeStore, error) {
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return nil, err
	}
	if meta.NodeID != address.NodeID || meta.NodeEpoch != address.NodeEpoch {
		return nil, fmt.Errorf("%w: command belongs to a different node generation", domain.ErrConflict)
	}
	id, err := uuid.Parse(address.CommandID)
	if err != nil || id == uuid.Nil || id.String() != address.CommandID {
		return nil, fmt.Errorf("%w: commandId must be a nonzero canonical UUID", domain.ErrBadRequest)
	}
	store, ok := e.store.(domain.IntakeStore)
	if !ok {
		return nil, domain.ErrUnsupportedCapability
	}
	return store, nil
}

func (e *Engine) GetCommandReceipt(ctx context.Context, address domain.IntakeAddress) (domain.IntakeReceipt, error) {
	store, err := e.intakeStore(ctx, address)
	if err != nil {
		return domain.IntakeReceipt{}, err
	}
	receipt, _, err := store.GetIntakeReceipt(ctx, address)
	receipt.Replayed = true
	return receipt, err
}

func (e *Engine) AcceptCommand(ctx context.Context, submission domain.IntakeSubmission) (domain.IntakeReceipt, error) {
	body, present, err := domain.DecodeJSONObjectWithNumbers(submission.Request)
	if err != nil || !present {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: invalid command object", domain.ErrBadRequest)
	}
	normalized, err := json.Marshal(body)
	if err != nil {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: invalid command object", domain.ErrBadRequest)
	}
	var request intakeEnvelope
	if err := decodeIntakeObject(normalized, &request); err != nil {
		return domain.IntakeReceipt{}, err
	}
	if request.Operation == "" || (request.Operation == domain.IntakeCreate) == (request.SessionID != "") {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: operation and its session address are required", domain.ErrBadRequest)
	}
	identity := domain.IntakeIdentity{
		Address: submission.Address, Operation: request.Operation,
		Fingerprint: fmt.Sprintf("%x", sha256.Sum256(normalized)),
	}
	return e.acceptIntake(ctx, identity, func() error {
		return e.executeIntake(ctx, &identity, request)
	})
}

func (e *Engine) AcceptLocalIntake(ctx context.Context, identity domain.IntakeIdentity, execute func() error) (domain.IntakeReceipt, error) {
	return e.acceptIntake(ctx, identity, execute)
}

func (e *Engine) acceptIntake(ctx context.Context, identity domain.IntakeIdentity, execute func() error) (domain.IntakeReceipt, error) {
	store, err := e.intakeStore(ctx, identity.Address)
	if err != nil {
		return domain.IntakeReceipt{}, err
	}
	// The empty session and the sentinel distinguish this owner-wide reservation
	// from the older create and input command reservations.
	release, err := e.claimInputIntake(ctx, inputIntakeKey{commandID: "\x00" + identity.Address.CommandID})
	if err != nil {
		return domain.IntakeReceipt{}, err
	}
	defer release()

	r, hash, err := store.GetIntakeReceipt(ctx, identity.Address)
	if err == nil {
		if r.Operation != identity.Operation || hash != identity.Fingerprint {
			return domain.IntakeReceipt{}, domain.IntakeConflict()
		}
		r.Replayed = true
		return r, nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return domain.IntakeReceipt{}, err
	}

	executionErr := execute()
	// Read the committed receipt even if an effect after commit failed or the
	// caller canceled. The database owns the decision about acceptance.
	readCtx, cancel := newFinalizationContext()
	defer cancel()
	r, _, err = store.GetIntakeReceipt(readCtx, identity.Address)
	if err == nil {
		return r, nil
	}
	if executionErr != nil {
		return domain.IntakeReceipt{}, executionErr
	}
	if errors.Is(err, domain.ErrNotFound) {
		return domain.IntakeReceipt{}, domain.IntakeConflict()
	}
	return domain.IntakeReceipt{}, err
}

func (e *Engine) executeIntake(ctx context.Context, identity *domain.IntakeIdentity, r intakeEnvelope) error {
	switch r.Operation {
	case domain.IntakeCreate:
		var payload struct {
			Title, Harness, ModelID, ThinkingLevel, PermissionMode string
			ProjectPaths                                           []string
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		_, err := e.CreateSession(ctx, domain.CreateSessionCmd{
			Intake: identity, CommandID: identity.Address.CommandID, Title: payload.Title,
			Harness: payload.Harness, ModelID: payload.ModelID, ThinkingLevel: payload.ThinkingLevel,
			PermissionMode: payload.PermissionMode, ProjectPaths: payload.ProjectPaths,
		})
		return err
	case domain.IntakePatch:
		var payload struct {
			Title, ModelID, ThinkingLevel, PermissionMode *string
			GuardedArchive                                *domain.GuardedArchiveCmd
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		if payload.Title == nil && payload.ModelID == nil && payload.ThinkingLevel == nil && payload.PermissionMode == nil && payload.GuardedArchive == nil {
			return fmt.Errorf("%w: no session changes were requested", domain.ErrBadRequest)
		}
		_, err := e.PatchSession(ctx, domain.PatchSessionCmd{
			Intake: identity, SessionID: r.SessionID, Title: payload.Title, ModelID: payload.ModelID,
			ThinkingLevel: payload.ThinkingLevel, PermissionMode: payload.PermissionMode, GuardedArchive: payload.GuardedArchive,
		})
		return err
	case domain.IntakeDelete:
		if len(r.Body) != 0 {
			return fmt.Errorf("%w: session deletion does not accept a body", domain.ErrBadRequest)
		}
		return e.deleteSession(ctx, r.SessionID, identity)
	case domain.IntakeInput:
		var payload struct {
			Mode        domain.InputMode
			Text        string
			Attachments []domain.AttachmentRef
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		if payload.Mode != domain.InputModeQueue && payload.Mode != domain.InputModeSend {
			return domain.ErrUnsupportedCapability
		}
		_, err := e.SubmitInput(ctx, domain.SubmitInputCmd{
			Intake: identity, SessionID: r.SessionID, CommandID: identity.Address.CommandID,
			Mode: payload.Mode, Text: payload.Text, Attachments: payload.Attachments,
		})
		return err
	case domain.IntakeSteer:
		var payload struct {
			ExpectedTurnID string
			Text           *string
			Attachments    []domain.AttachmentRef
			QueuedMessage  *domain.SteerQueuedMessageRef
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		_, err := e.SteerSession(ctx, domain.SteerSessionCmd{
			Intake: identity, SessionID: r.SessionID, CommandID: identity.Address.CommandID,
			ExpectedTurnID: payload.ExpectedTurnID, Text: payload.Text,
			Attachments: payload.Attachments, QueuedMessage: payload.QueuedMessage,
		})
		return err
	case domain.IntakeRespond:
		var payload struct {
			RequestID  string
			AnswerJSON string
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		answer, present, err := domain.DecodeJSONObjectWithNumbers([]byte(payload.AnswerJSON))
		if err != nil || !present {
			return fmt.Errorf("%w: answerJson must be a single object", domain.ErrBadRequest)
		}
		raw, err := json.Marshal(answer)
		if err != nil {
			return fmt.Errorf("%w: invalid answerJson", domain.ErrBadRequest)
		}
		_, err = e.RespondDialog(ctx, domain.RespondDialogCmd{
			Intake: identity, CommandID: identity.Address.CommandID, SessionID: r.SessionID,
			RequestID: payload.RequestID, AnswerJSON: raw, ExactNumbers: true,
		})
		return err
	case domain.IntakeEditQueue, domain.IntakeDeleteQueue:
		var payload struct {
			ID      string
			Version int64
			Text    *string
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		if payload.Version < 1 || (r.Operation == domain.IntakeEditQueue) != (payload.Text != nil) {
			return fmt.Errorf("%w: invalid queued message change", domain.ErrBadRequest)
		}
		if payload.Text == nil {
			return e.deleteQueuedMessage(ctx, r.SessionID, payload.ID, &payload.Version, identity)
		}
		_, err := e.updateQueuedMessage(ctx, r.SessionID, payload.ID, &payload.Version, *payload.Text, identity)
		return err
	case domain.IntakeResumeQueue:
		var payload struct {
			NodeEpoch string
			Seq       int64
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		return e.ResumeQueueGuarded(ctx, domain.ResumeQueueGuardedCmd{
			Intake: identity, SessionID: r.SessionID, NodeEpoch: payload.NodeEpoch, Seq: payload.Seq,
		})
	case domain.IntakeStop:
		if len(r.Body) != 0 {
			return fmt.Errorf("%w: stop does not accept a body", domain.ErrBadRequest)
		}
		_, _, err := e.retireSessionProcess(ctx, r.SessionID, false, identity)
		return err
	case domain.IntakeRestart:
		if len(r.Body) != 0 {
			return fmt.Errorf("%w: restart does not accept a body", domain.ErrBadRequest)
		}
		return e.restartSession(ctx, r.SessionID, identity)
	case domain.IntakeAttachProject:
		var payload struct{ Path string }
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		_, err := e.attachProject(ctx, r.SessionID, payload.Path, identity)
		return err
	case domain.IntakeDetachProject:
		var payload struct{ BindingID string }
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		return e.detachProject(ctx, r.SessionID, payload.BindingID, identity)
	default:
		return domain.ErrUnsupportedCapability
	}
}

func decodeIntakeObject(raw []byte, dest any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return fmt.Errorf("%w: expected one JSON object", domain.ErrBadRequest)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return fmt.Errorf("%w: invalid command fields", domain.ErrBadRequest)
	}
	return nil
}

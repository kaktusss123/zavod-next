package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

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
	var request intakeEnvelope
	if err := decodeIntakeObject(submission.Request, &request); err != nil {
		return domain.IntakeReceipt{}, err
	}
	if request.Operation == "" || (request.Operation == domain.IntakeCreate) == (request.SessionID != "") {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: operation and its session address are required", domain.ErrBadRequest)
	}
	body, _, err := domain.DecodeJSONObjectWithNumbers(submission.Request)
	if err != nil {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: invalid command object", domain.ErrBadRequest)
	}
	identity := domain.IntakeIdentity{
		Address: submission.Address, Operation: request.Operation, Fingerprint: computeBodyHash(body),
	}
	return e.acceptIntake(ctx, identity, func() error {
		return e.executeIntake(ctx, &identity, request)
	})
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

func (e *Engine) AcceptCommandUpload(context.Context, domain.IntakeUploadRequest, io.Reader) (domain.IntakeReceipt, error) {
	return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
}

package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.IntakeService = (*Engine)(nil)

// Narrow consumer-side intake ports bound once in New.
type intakeReceiptReader interface {
	GetIntakeReceipt(context.Context, domain.IntakeAddress) (domain.IntakeReceipt, string, error)
}

type intakeCommandStore interface {
	AttachProjectCommand(context.Context, string, domain.ProjectRef, bool, *domain.IntakeIdentity) (domain.ProjectRef, domain.StreamEvent, error)
	DetachProjectCommand(context.Context, string, string, bool, *domain.IntakeIdentity) (domain.StreamEvent, error)
	DeleteSessionCommand(context.Context, string, *domain.IntakeIdentity) (domain.DeleteResult, error)
	UpdateQueuedMessageCommand(context.Context, string, string, int64, string, *domain.IntakeIdentity) (domain.QueuedMessage, domain.StreamEvent, error)
	DeleteQueuedMessageCommand(context.Context, string, string, int64, *domain.IntakeIdentity) (domain.StreamEvent, error)
	RevokeLaunchCommand(context.Context, string, []string, bool, *domain.IntakeIdentity) ([]domain.StreamEvent, error)
}

type intakeUploadStore interface {
	BeginIntakeUpload(context.Context, domain.IntakeIdentity, string, string) error
	CompleteStandaloneIntake(context.Context, domain.IntakeAddress, domain.IntakeState, string) error
}

type intakeRecoveryStore interface {
	MarkIntakeWritePossible(context.Context, domain.IntakeAddress) (bool, error)
	PendingIntakeWork(context.Context) ([]domain.PendingIntake, error)
	GetAcceptedInput(context.Context, string, string) (domain.AcceptedInput, error)
	GetUnwrittenQueuedLease(context.Context, string) (*domain.QueuedDispatchLease, error)
	ListRunnableIntakeQueues(context.Context) ([]string, error)
	PauseRestoredIntakeQueues(context.Context) error
	CompleteStandaloneIntake(context.Context, domain.IntakeAddress, domain.IntakeState, string) error
}

type intakeEnvelope struct {
	Operation domain.IntakeOperation `json:"operation"`
	SessionID string                 `json:"sessionId,omitempty"`
	Body      json.RawMessage        `json:"body,omitempty"`
}

func (e *Engine) supportsIntake() bool {
	return e.intakeReceipts != nil && e.intakeCommands != nil && e.intakeUploads != nil && e.intakeRecovery != nil
}

func (e *Engine) validateIntakeAddress(ctx context.Context, address domain.IntakeAddress, requireCurrentEpoch bool) error {
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return err
	}
	if address.NodeEpoch == "" {
		return fmt.Errorf("%w: nodeEpoch is required", domain.ErrBadRequest)
	}
	if meta.NodeID != address.NodeID || (requireCurrentEpoch && meta.NodeEpoch != address.NodeEpoch) {
		return fmt.Errorf("%w: command belongs to a different node generation", domain.ErrConflict)
	}
	id, err := uuid.Parse(address.CommandID)
	if err != nil || id == uuid.Nil || id.String() != address.CommandID {
		return fmt.Errorf("%w: commandId must be a nonzero canonical UUID", domain.ErrBadRequest)
	}
	if !e.supportsIntake() {
		return domain.ErrUnsupportedCapability
	}
	return nil
}

func (e *Engine) GetCommandReceipt(ctx context.Context, address domain.IntakeAddress) (domain.IntakeReceipt, error) {
	if err := e.validateIntakeAddress(ctx, address, false); err != nil {
		return domain.IntakeReceipt{}, err
	}
	receipt, _, err := e.intakeReceipts.GetIntakeReceipt(ctx, address)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			if staleErr := e.validateIntakeAddress(ctx, address, true); staleErr != nil {
				return domain.IntakeReceipt{}, staleErr
			}
		}
		return domain.IntakeReceipt{}, err
	}
	receipt.Replayed = true
	return receipt, nil
}

// Keep pre-Git create receipts replayable when a client spells out the
// defaults. Never remove a field that could override a case-insensitive alias
// during decoding. Both the fingerprint and the handler use this same object.
func omitDefaultSessionGitOptions(command map[string]any) {
	if command["operation"] != string(domain.IntakeCreate) {
		return
	}
	body, _ := command["body"].(map[string]any)
	for key := range body {
		if (key != "syncRepos" && strings.EqualFold(key, "syncRepos")) ||
			(key != "baseByProject" && strings.EqualFold(key, "baseByProject")) ||
			(key != "titleManual" && strings.EqualFold(key, "titleManual")) {
			return
		}
	}
	if body["syncRepos"] == false {
		delete(body, "syncRepos")
	}
	if body["titleManual"] == false {
		delete(body, "titleManual")
	}
	if bases, ok := body["baseByProject"].(map[string]any); ok && len(bases) == 0 {
		delete(body, "baseByProject")
	}
}

func (e *Engine) AcceptCommand(ctx context.Context, submission domain.IntakeSubmission) (domain.IntakeReceipt, error) {
	body, present, err := domain.DecodeJSONObjectWithNumbers(submission.Request)
	if err != nil || !present {
		return domain.IntakeReceipt{}, fmt.Errorf("%w: invalid command object", domain.ErrBadRequest)
	}
	omitDefaultSessionGitOptions(body)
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
	var fingerprint string
	if request.Operation == domain.IntakeCreateSecretFile {
		if e.secretFingerprints == nil {
			return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
		}
		// Never store an unsalted digest of potentially low-entropy secret values in SQLite.
		fingerprint, err = e.secretFingerprints.PeerCommandFingerprint(normalized)
		if err != nil {
			return domain.IntakeReceipt{}, fmt.Errorf("fingerprint secret command: %w", err)
		}
	} else {
		fingerprint = fmt.Sprintf("%x", sha256.Sum256(normalized))
	}
	identity := domain.IntakeIdentity{
		Address: submission.Address, Operation: request.Operation,
		Fingerprint: fingerprint,
	}
	return e.acceptIntake(ctx, identity, func() error {
		return e.executeIntake(ctx, &identity, request)
	})
}

func (e *Engine) AcceptLocalIntake(ctx context.Context, identity domain.IntakeIdentity, execute func() error) (domain.IntakeReceipt, error) {
	return e.acceptIntake(ctx, identity, execute)
}

func (e *Engine) acceptIntake(ctx context.Context, identity domain.IntakeIdentity, execute func() error) (domain.IntakeReceipt, error) {
	if err := e.validateIntakeAddress(ctx, identity.Address, true); err != nil {
		return domain.IntakeReceipt{}, err
	}
	// The empty session and the sentinel distinguish this owner-wide reservation
	// from the older create and input command reservations.
	release, err := e.claimInputIntake(ctx, inputIntakeKey{commandID: "\x00" + identity.Address.CommandID})
	if err != nil {
		return domain.IntakeReceipt{}, err
	}
	defer release()

	r, hash, err := e.intakeReceipts.GetIntakeReceipt(ctx, identity.Address)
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
	r, _, err = e.intakeReceipts.GetIntakeReceipt(readCtx, identity.Address)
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
	// Some commands address a queue or attachment directly. Old hubs cannot
	// represent the ownership of a background session, even by known ID.
	if domain.IsLegacyPeer(ctx) && r.SessionID != "" {
		if _, err := e.store.GetSession(ctx, r.SessionID); err != nil {
			return err
		}
	}
	switch r.Operation {
	case domain.IntakeSchedule:
		var change domain.ScheduleChange
		if err := decodeIntakeObject(r.Body, &change); err != nil {
			return err
		}
		return e.changeSchedule(ctx, r.SessionID, change, identity)
	case domain.IntakeCreate:
		var payload struct {
			Title, Harness, ModelID, ThinkingLevel, ServiceTier, PermissionMode, WorktreeBranch string
			TitleManual                                                                         bool
			ProjectPaths                                                                        []string
			Task                                                                                *domain.SessionTask
			domain.SessionGitOptions
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		_, err := e.CreateSession(ctx, domain.CreateSessionCmd{
			Intake: identity, CommandID: identity.Address.CommandID, Title: payload.Title,
			TitleManual: payload.TitleManual, Harness: payload.Harness, ModelID: payload.ModelID,
			ThinkingLevel: payload.ThinkingLevel, ServiceTier: payload.ServiceTier,
			PermissionMode: payload.PermissionMode, ProjectPaths: payload.ProjectPaths,
			WorktreeBranch: payload.WorktreeBranch, Task: payload.Task, SessionGitOptions: payload.SessionGitOptions,
		})
		return err
	case domain.IntakePatch:
		var payload struct {
			Title, ModelID, ThinkingLevel, ServiceTier, PermissionMode *string
			Snooze                                                     *domain.SessionSnoozePatch
			TaskPatch                                                  *domain.SessionTaskPatch
			GuardedArchive                                             *domain.GuardedArchiveCmd
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		if payload.Title == nil && payload.ModelID == nil && payload.ThinkingLevel == nil && payload.ServiceTier == nil && payload.PermissionMode == nil && payload.Snooze == nil && payload.TaskPatch == nil && payload.GuardedArchive == nil {
			return fmt.Errorf("%w: no session changes were requested", domain.ErrBadRequest)
		}
		_, err := e.PatchSession(ctx, domain.PatchSessionCmd{
			Intake: identity, SessionID: r.SessionID, Title: payload.Title, ModelID: payload.ModelID,
			ThinkingLevel: payload.ThinkingLevel, ServiceTier: payload.ServiceTier, PermissionMode: payload.PermissionMode,
			Snooze: payload.Snooze, TaskPatch: payload.TaskPatch, GuardedArchive: payload.GuardedArchive,
		})
		return err
	case domain.IntakeDelete:
		if len(r.Body) != 0 {
			return fmt.Errorf("%w: session deletion does not accept a body", domain.ErrBadRequest)
		}
		return e.deleteSession(ctx, r.SessionID, identity)
	case domain.IntakeInput:
		var payload struct {
			Mode          domain.InputMode
			Text          string
			Attachments   []domain.AttachmentRef
			SecretFileIDs []string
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
			SecretFileIDs: payload.SecretFileIDs,
		})
		return err
	case domain.IntakeSteer:
		var payload struct {
			ExpectedTurnID string
			Text           *string
			Attachments    []domain.AttachmentRef
			SecretFileIDs  []string
			QueuedMessage  *domain.SteerQueuedMessageRef
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		_, err := e.SteerSession(ctx, domain.SteerSessionCmd{
			Intake: identity, SessionID: r.SessionID, CommandID: identity.Address.CommandID,
			ExpectedTurnID: payload.ExpectedTurnID, Text: payload.Text,
			Attachments: payload.Attachments, SecretFileIDs: payload.SecretFileIDs,
			QueuedMessage: payload.QueuedMessage,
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
		_, _, _, err := e.retireSessionProcess(ctx, r.SessionID, false, identity)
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
	case domain.IntakeCreateSecretFile:
		var payload struct {
			SecretID         string
			Name             string
			Value            string
			KeepUntilDeleted bool
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		_, err := e.createSecretFile(ctx, domain.CreateSecretFileCmd{
			Intake:           identity,
			SecretID:         payload.SecretID,
			SessionID:        r.SessionID,
			Name:             payload.Name,
			SourceKind:       domain.SecretFileSourceManual,
			KeepUntilDeleted: payload.KeepUntilDeleted,
		}, []byte(payload.Value))
		return err
	case domain.IntakeUpdateSecretFile:
		var payload struct {
			SecretID         string
			KeepUntilDeleted bool
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		_, err := e.updateSecretFileRetention(ctx, r.SessionID, payload.SecretID, payload.KeepUntilDeleted, identity)
		return err
	case domain.IntakeDeleteSecretFile:
		var payload struct {
			SecretID string
		}
		if err := decodeIntakeObject(r.Body, &payload); err != nil {
			return err
		}
		return e.deleteSecretFile(ctx, r.SessionID, payload.SecretID, identity)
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

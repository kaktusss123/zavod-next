package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) AcceptCommandUpload(ctx context.Context, req domain.IntakeUploadRequest, source io.Reader) (domain.IntakeReceipt, error) {
	if source == nil || req.SessionID == "" || req.AttachmentID == "" {
		return domain.IntakeReceipt{}, domain.ErrBadRequest
	}
	work, ok := e.workspace.(domain.IntakeUploadWorkspace)
	if !ok {
		return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
	}
	if err := e.validateIntakeAddress(ctx, req.Address, true); err != nil {
		return domain.IntakeReceipt{}, err
	}
	if attachmentID, err := uuid.Parse(req.AttachmentID); err != nil || attachmentID == uuid.Nil || attachmentID.String() != req.AttachmentID {
		return domain.IntakeReceipt{}, domain.ErrBadRequest
	}

	if streamWork, ok := e.workspace.(domain.StreamingIntakeUploadWorkspace); ok {
		return e.acceptCommandUploadStream(ctx, work, streamWork, req, source)
	}

	data, err := io.ReadAll(source)
	if err != nil {
		return domain.IntakeReceipt{}, err
	}
	identity := domain.IntakeIdentity{
		Address: req.Address, Operation: domain.IntakeUpload,
		Fingerprint: computeBodyHash(struct {
			Upload domain.IntakeUploadRequest
			Digest [sha256.Size]byte
		}{req, sha256.Sum256(data)}),
	}
	return e.AcceptLocalIntake(ctx, identity, func() error {
		session, err := e.store.GetSession(ctx, req.SessionID)
		if err != nil {
			return err
		}
		if err := work.PrepareIntakeUpload(ctx, session.WorkspaceDir, req, data); err != nil {
			_ = work.DiscardIntakeUpload(session.WorkspaceDir, req.Address.CommandID)
			return err
		}
		e.commitPublishMu.Lock()
		defer e.commitPublishMu.Unlock()
		if e.isAdmissionClosed() {
			_ = work.DiscardIntakeUpload(session.WorkspaceDir, req.Address.CommandID)
			return domain.ErrLaunchSuperseded
		}
		if err := e.intakeUploads.BeginIntakeUpload(ctx, identity, session.ID, req.AttachmentID); err != nil {
			_ = work.DiscardIntakeUpload(session.WorkspaceDir, req.Address.CommandID)
			return err
		}
		e.scheduleIntakeUploadLocked(work, session.WorkspaceDir, req.Address, req.AttachmentID)
		return nil
	})
}

func (e *Engine) acceptCommandUploadStream(
	ctx context.Context,
	work domain.IntakeUploadWorkspace,
	streamWork domain.StreamingIntakeUploadWorkspace,
	req domain.IntakeUploadRequest,
	source io.Reader,
) (domain.IntakeReceipt, error) {
	session, sessErr := e.store.GetSession(ctx, req.SessionID)
	if sessErr != nil && !errors.Is(sessErr, domain.ErrNotFound) {
		return domain.IntakeReceipt{}, sessErr
	}

	var (
		staged domain.StagedIntakeUpload
		digest [sha256.Size]byte
	)
	if sessErr == nil {
		var err error
		staged, err = streamWork.StageIntakeUploadStream(ctx, session.WorkspaceDir, req, source)
		if err != nil {
			return domain.IntakeReceipt{}, err
		}
		defer func() { _ = staged.Discard() }()
		digest = staged.Digest()
	} else {
		hasher := sha256.New()
		if _, err := io.Copy(hasher, source); err != nil {
			return domain.IntakeReceipt{}, err
		}
		copy(digest[:], hasher.Sum(nil))
	}

	identity := domain.IntakeIdentity{
		Address: req.Address, Operation: domain.IntakeUpload,
		Fingerprint: computeBodyHash(struct {
			Upload domain.IntakeUploadRequest
			Digest [sha256.Size]byte
		}{req, digest}),
	}
	return e.AcceptLocalIntake(ctx, identity, func() error {
		currentSession, err := e.store.GetSession(ctx, req.SessionID)
		if err != nil {
			return err
		}
		if staged == nil || currentSession.WorkspaceDir != session.WorkspaceDir {
			return domain.ErrNotFound
		}
		if err := staged.Commit(ctx); err != nil {
			_ = work.DiscardIntakeUpload(currentSession.WorkspaceDir, req.Address.CommandID)
			return err
		}
		e.commitPublishMu.Lock()
		defer e.commitPublishMu.Unlock()
		if e.isAdmissionClosed() {
			_ = work.DiscardIntakeUpload(currentSession.WorkspaceDir, req.Address.CommandID)
			return domain.ErrLaunchSuperseded
		}
		if err := e.intakeUploads.BeginIntakeUpload(ctx, identity, currentSession.ID, req.AttachmentID); err != nil {
			_ = work.DiscardIntakeUpload(currentSession.WorkspaceDir, req.Address.CommandID)
			return err
		}
		e.scheduleIntakeUploadLocked(work, currentSession.WorkspaceDir, req.Address, req.AttachmentID)
		return nil
	})
}

func (e *Engine) scheduleIntakeUploadLocked(work domain.IntakeUploadWorkspace, sessionDir string, address domain.IntakeAddress, attachmentID string) {
	e.startIntakeWorkLocked(func(ctx context.Context) {
		state, reason := domain.IntakeApplied, ""
		if err := work.ApplyIntakeUpload(ctx, sessionDir, address.CommandID, attachmentID); err != nil {
			switch {
			case errors.Is(err, domain.ErrConflict):
				state, reason = domain.IntakeFailed, "attachment_conflict"
			case errors.Is(err, domain.ErrForbidden):
				state, reason = domain.IntakeFailed, "attachment_forbidden"
			case errors.Is(err, domain.ErrNotFound):
				state, reason = domain.IntakeFailed, "attachment_source_missing"
			default:
				// The durable stage survives cancellation, a partial link, and
				// temporary storage failure. Startup can continue it safely.
				if ctx.Err() == nil {
					e.cfg.Logger.Warn("apply accepted attachment", "commandId", address.CommandID)
				}
				return
			}
		}
		saveCtx, cancel := newFinalizationContext()
		defer cancel()
		if err := e.intakeUploads.CompleteStandaloneIntake(saveCtx, address, state, reason); err != nil {
			e.cfg.Logger.Warn("complete attachment receipt", "commandId", address.CommandID, "err", err)
			return
		}
		_ = work.DiscardIntakeUpload(sessionDir, address.CommandID)
	})
}

func (e *Engine) recoverIntakeUpload(ctx context.Context, pending domain.PendingIntake) error {
	work, ok := e.workspace.(domain.IntakeUploadWorkspace)
	if !ok {
		return e.intakeUploads.CompleteStandaloneIntake(ctx, pending.Address, domain.IntakeFailed, "workspace_unavailable")
	}
	meta, err := e.NodeMeta(ctx)
	if err != nil {
		return err
	}
	if pending.Address.NodeID != meta.NodeID || pending.Address.NodeEpoch != meta.NodeEpoch {
		return e.intakeUploads.CompleteStandaloneIntake(ctx, pending.Address, domain.IntakeFailed, "target_superseded")
	}
	session, err := e.store.GetSession(ctx, pending.SessionID)
	if errors.Is(err, domain.ErrNotFound) {
		return e.intakeUploads.CompleteStandaloneIntake(ctx, pending.Address, domain.IntakeFailed, "target_deleted")
	}
	if err != nil {
		return fmt.Errorf("load accepted attachment session: %w", err)
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	e.scheduleIntakeUploadLocked(work, session.WorkspaceDir, pending.Address, pending.ResultID)
	return nil
}

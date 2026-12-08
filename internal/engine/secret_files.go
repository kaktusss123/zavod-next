package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.SecretFileService = (*Engine)(nil)

var errSecretFileUnavailable = errors.New(domain.DeliveryErrorSecretFileUnavailable)

type secretFileStore interface {
	CreateSecretFileCommand(ctx context.Context, cmd domain.CreateSecretFileCmd, storageName string, sizeBytes int64, intake *domain.IntakeIdentity) (domain.SecretFileRecord, error)
	GetSecretFile(ctx context.Context, sessionID, secretID string) (domain.SecretFileRecord, error)
	GetSecretFileBySource(ctx context.Context, sessionID string, sourceKind domain.SecretFileSourceKind, sourceRef string) (*domain.SecretFileRecord, error)
	ListSecretFiles(ctx context.Context, sessionID string) ([]domain.SecretFile, error)
	UpdateSecretFileRetentionCommand(ctx context.Context, sessionID, secretID string, keepUntilDeleted bool, intake *domain.IntakeIdentity) (domain.SecretFile, string, error)
	DeleteSecretFileCommand(ctx context.Context, sessionID, secretID string, intake *domain.IntakeIdentity) (string, error)
	PruneExpiredSecretFiles(ctx context.Context) ([]string, error)
	ListAllSecretStorageNames(ctx context.Context) (map[string]struct{}, error)
	Now() time.Time
}

type secretFingerprintStore interface {
	PeerCommandFingerprint([]byte) (string, error)
}

func newSecretStorageName() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate secret filename: %w", err)
	}
	return hex.EncodeToString(raw[:]) + ".secret", nil
}

func secretFileUnavailableError(id, detail string) error {
	return fmt.Errorf("%w: %w: secret file %q (%s)", domain.ErrNotFound, errSecretFileUnavailable, id, detail)
}

func (e *Engine) supportsSecretFiles() bool {
	return e.secretFiles != nil && e.secretStorage != nil
}

// ListSecretFiles prunes expired files lazily and returns active session secret metadata.
// Secret bytes and filesystem paths are never returned.
func (e *Engine) ListSecretFiles(ctx context.Context, sessionID string) ([]domain.SecretFile, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if !e.supportsSecretFiles() {
		return nil, domain.ErrUnsupportedCapability
	}
	_ = e.pruneExpiredSecretFiles(ctx)
	return e.secretFiles.ListSecretFiles(ctx, sessionID)
}

func (e *Engine) createSecretFile(
	ctx context.Context,
	cmd domain.CreateSecretFileCmd,
	value []byte,
) (domain.SecretFile, error) {
	if !e.supportsSecretFiles() {
		return domain.SecretFile{}, domain.ErrUnsupportedCapability
	}
	if strings.TrimSpace(cmd.SessionID) == "" {
		return domain.SecretFile{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	name, err := domain.ValidateSecretFileName(cmd.Name)
	if err != nil {
		return domain.SecretFile{}, err
	}
	cmd.Name = name
	if len(value) == 0 {
		return domain.SecretFile{}, fmt.Errorf("%w: secret value is required", domain.ErrBadRequest)
	}
	if len(value) > domain.MaxSecretFileBytes {
		return domain.SecretFile{}, fmt.Errorf("%w: secret value exceeds %d bytes", domain.ErrPayloadTooLarge, domain.MaxSecretFileBytes)
	}
	if cmd.SecretID != "" {
		parsed, parseErr := uuid.Parse(cmd.SecretID)
		if parseErr != nil || parsed == uuid.Nil || parsed.String() != cmd.SecretID {
			return domain.SecretFile{}, fmt.Errorf("%w: secretId must be a nonzero canonical UUID", domain.ErrBadRequest)
		}
	} else {
		cmd.SecretID = newID()
	}

	storageName, err := newSecretStorageName()
	if err != nil {
		return domain.SecretFile{}, err
	}
	if err := e.secretStorage.WriteSecretFile(ctx, storageName, value); err != nil {
		return domain.SecretFile{}, err
	}

	rec, err := e.secretFiles.CreateSecretFileCommand(ctx, cmd, storageName, int64(len(value)), cmd.Intake)
	if err != nil {
		_ = e.secretStorage.RemoveSecretFile(storageName)
		return domain.SecretFile{}, err
	}
	return rec.SecretFile, nil
}

func (e *Engine) updateSecretFileRetention(
	ctx context.Context,
	sessionID, secretID string,
	keepUntilDeleted bool,
	intake *domain.IntakeIdentity,
) (domain.SecretFile, error) {
	if !e.supportsSecretFiles() {
		return domain.SecretFile{}, domain.ErrUnsupportedCapability
	}
	if strings.TrimSpace(sessionID) == "" {
		return domain.SecretFile{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if err := domain.ValidateSecretFileID(secretID); err != nil {
		return domain.SecretFile{}, err
	}
	updated, expiredStorageName, err := e.secretFiles.UpdateSecretFileRetentionCommand(ctx, sessionID, secretID, keepUntilDeleted, intake)
	if expiredStorageName != "" {
		_ = e.pruneExpiredSecretFiles(ctx)
		_ = e.secretStorage.RemoveSecretFile(expiredStorageName)
	}
	return updated, err
}

func (e *Engine) deleteSecretFile(
	ctx context.Context,
	sessionID, secretID string,
	intake *domain.IntakeIdentity,
) error {
	if !e.supportsSecretFiles() {
		return domain.ErrUnsupportedCapability
	}
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if err := domain.ValidateSecretFileID(secretID); err != nil {
		return err
	}
	storageName, err := e.secretFiles.DeleteSecretFileCommand(ctx, sessionID, secretID, intake)
	if err != nil {
		return err
	}
	if storageName != "" {
		_ = e.secretStorage.RemoveSecretFile(storageName)
	}
	return nil
}

// CaptureToolOutputSecret stores unambiguously attributed marked tool output bytes
// directly to a session-scoped 0600 secret file and returns a safe metadata reference.
func (e *Engine) CaptureToolOutputSecret(
	ctx context.Context,
	sessionID, name, sourceRef string,
	data []byte,
) (domain.SecretFileRef, error) {
	if !e.supportsSecretFiles() {
		return domain.SecretFileRef{}, domain.ErrUnsupportedCapability
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(sourceRef) == "" || len(data) == 0 {
		return domain.SecretFileRef{}, domain.ErrBadRequest
	}
	if len(data) > domain.MaxSecretFileBytes {
		return domain.SecretFileRef{}, domain.ErrPayloadTooLarge
	}

	if existing, err := e.secretFiles.GetSecretFileBySource(ctx, sessionID, domain.SecretFileSourceToolOutput, sourceRef); err == nil && existing != nil {
		if !existing.IsExpiredAt(e.secretFiles.Now()) {
			if _, verifyErr := e.secretStorage.VerifySecretFilePath(existing.StorageName); verifyErr == nil {
				return existing.Ref(), nil
			}
		}
	}

	safeName := strings.TrimSpace(name)
	if safeName == "" {
		safeName = "Tool output"
	}
	if len(safeName) > domain.MaxSecretFileNameLen {
		safeName = safeName[:domain.MaxSecretFileNameLen]
	}

	sf, err := e.createSecretFile(ctx, domain.CreateSecretFileCmd{
		SessionID:        sessionID,
		Name:             safeName,
		SourceKind:       domain.SecretFileSourceToolOutput,
		SourceRef:        sourceRef,
		KeepUntilDeleted: false,
	}, data)
	if err != nil {
		return domain.SecretFileRef{}, err
	}
	return sf.Ref(), nil
}

// resolveSecretFilesForUse validates every requested secret ID against sessionID,
// expiry at actual use time, and verified 0600 file presence on disk.
// Never silently drops or substitutes another secret with the same name.
func (e *Engine) resolveSecretFilesForUse(
	ctx context.Context,
	sessionID string,
	secretFileIDs []string,
) ([]domain.SecretFileRef, []domain.ResolvedSecretFile, error) {
	if len(secretFileIDs) == 0 {
		return nil, nil, nil
	}
	if !e.supportsSecretFiles() {
		return nil, nil, domain.ErrUnsupportedCapability
	}

	now := e.secretFiles.Now()
	seen := make(map[string]struct{}, len(secretFileIDs))
	refs := make([]domain.SecretFileRef, 0, len(secretFileIDs))
	resolved := make([]domain.ResolvedSecretFile, 0, len(secretFileIDs))

	for _, id := range secretFileIDs {
		if err := domain.ValidateSecretFileID(id); err != nil {
			return nil, nil, secretFileUnavailableError(id, "invalid id")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}

		rec, err := e.secretFiles.GetSecretFile(ctx, sessionID, id)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return nil, nil, secretFileUnavailableError(id, "not found in session")
			}
			return nil, nil, err
		}
		if rec.IsExpiredAt(now) {
			_ = e.pruneExpiredSecretFiles(ctx)
			return nil, nil, secretFileUnavailableError(id, "expired")
		}
		absPath, err := e.secretStorage.VerifySecretFilePath(rec.StorageName)
		if err != nil {
			return nil, nil, secretFileUnavailableError(id, "storage file unavailable")
		}
		refs = append(refs, rec.Ref())
		resolved = append(resolved, domain.ResolvedSecretFile{
			ID:   rec.ID,
			Name: rec.Name,
			Path: absPath,
		})
	}
	return refs, resolved, nil
}

func secretFileIDsFromRefs(refs []domain.SecretFileRef) []string {
	if len(refs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref.ID != "" {
			ids = append(ids, ref.ID)
		}
	}
	return ids
}

// formatDriverInputText builds the prompt text sent to the local trusted executor
// without embedding secret bytes and without modifying the persisted user message.
func formatDriverInputText(userText string, secrets []domain.ResolvedSecretFile) string {
	if len(secrets) == 0 {
		return userText
	}
	var b strings.Builder
	if userText != "" {
		b.WriteString(userText)
		b.WriteString("\n\n")
	}
	for i, s := range secrets {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "Secret file %q (mode 0600, read from disk, do not echo its contents): %s", s.Name, s.Path)
	}
	return b.String()
}

func (e *Engine) pruneExpiredSecretFiles(ctx context.Context) error {
	if !e.supportsSecretFiles() {
		return nil
	}
	removed, err := e.secretFiles.PruneExpiredSecretFiles(ctx)
	if err != nil {
		return err
	}
	for _, storageName := range removed {
		if rmErr := e.secretStorage.RemoveSecretFile(storageName); rmErr != nil {
			e.cfg.Logger.Warn("remove expired secret file", "err", rmErr)
		}
	}
	return nil
}

func (e *Engine) pruneSecretFilesOnStart(ctx context.Context) error {
	if !e.supportsSecretFiles() {
		return nil
	}
	if err := e.pruneExpiredSecretFiles(ctx); err != nil {
		return fmt.Errorf("prune expired secret files: %w", err)
	}
	live, err := e.secretFiles.ListAllSecretStorageNames(ctx)
	if err != nil {
		return fmt.Errorf("list active secret storage names: %w", err)
	}
	onDisk, err := e.secretStorage.ListSecretStorageNames()
	if err != nil {
		return fmt.Errorf("list on-disk secret storage names: %w", err)
	}
	for _, name := range onDisk {
		if _, ok := live[name]; !ok {
			if rmErr := e.secretStorage.RemoveSecretFile(name); rmErr != nil {
				e.cfg.Logger.Warn("remove orphan secret file", "err", rmErr)
			}
		}
	}
	return nil
}

func (e *Engine) unlinkSessionSecretFiles(storageNames []string) {
	if e.secretStorage == nil {
		return
	}
	for _, name := range storageNames {
		if name == "" {
			continue
		}
		if err := e.secretStorage.RemoveSecretFile(name); err != nil {
			e.cfg.Logger.Warn("remove deleted session secret file", "err", err)
		}
	}
}

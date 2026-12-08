package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type preparedUpload struct {
	Attachment domain.AttachmentRef
	Digest     [sha256.Size]byte
}

const (
	preparedBlobName   = "private.blob"
	preparedPublicName = "public.file"
	preparedMetaName   = "attachment.json"
	preparedProofName  = "prepared.json"
)

func (i *Inspector) PrepareIntakeUpload(ctx context.Context, sessionDir string, req domain.IntakeUploadRequest, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateCanonicalAttachmentID(req.AttachmentID); err != nil {
		return err
	}
	if strings.TrimSpace(req.Filename) == "" {
		return domain.ErrBadRequest
	}
	if int64(len(data)) > i.maxUploadBytes {
		return domain.ErrPayloadTooLarge
	}
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return err
	}
	uploadsRoot, _, err := openSessionUploadsRoot(canonicalSessionDir)
	if err != nil {
		return err
	}
	_ = uploadsRoot.Close()
	head := data[:min(512, len(data))]
	mimeType := resolveUploadMimeType(req.MIMEType, head)
	if strings.HasPrefix(mimeType, "image/") && len(data) > domain.MaxInlineImageBytes {
		return domain.ErrPayloadTooLarge
	}
	name := sanitizeUploadFilename(req.Filename)
	att := domain.AttachmentRef{
		ID: req.AttachmentID, Name: name, RelativePath: path.Join(uploadsSubdir, req.AttachmentID+"-"+name),
		MimeType: mimeType, SizeBytes: int64(len(data)), CreatedAt: i.clock(),
	}
	registry, err := ensureUploadRegistryRoot(dataDir, sessionID)
	if err != nil {
		return err
	}
	defer func() { _ = registry.Close() }()
	stageName := intakeUploadStage(req.Address.CommandID)
	if err := ensureContainedDir(registry, stageName, 0o700); err != nil {
		return err
	}
	stage, err := registry.OpenRoot(stageName)
	if err != nil {
		return mapRootError(err)
	}
	defer func() { _ = stage.Close() }()

	if err := writeFileAtomic(stage, preparedBlobName, data, 0o400); err != nil {
		return err
	}
	if err := writeFileAtomic(stage, preparedPublicName, data, 0o600); err != nil {
		return err
	}
	meta, err := json.Marshal(att)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(stage, preparedMetaName, meta, 0o600); err != nil {
		return err
	}
	proof, err := json.Marshal(preparedUpload{Attachment: att, Digest: sha256.Sum256(data)})
	if err != nil {
		return err
	}
	if err := writeFileAtomic(stage, preparedProofName, proof, 0o600); err != nil {
		return err
	}
	return syncIntakeDirectories(registry, stageName, ".")
}

func (i *Inspector) ApplyIntakeUpload(ctx context.Context, sessionDir, commandID, attachmentID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return err
	}
	registry, err := ensureUploadRegistryRoot(dataDir, sessionID)
	if err != nil {
		return err
	}
	defer func() { _ = registry.Close() }()

	stageName := intakeUploadStage(commandID)
	stagePath := filepath.Join(dataDir, uploadRegistrySubdir, sessionID, stageName)
	stageRoot, stageInfo, err := openVerifiedSubdir(registry, stageName, stagePath)
	if err != nil {
		return mapRootError(err)
	}
	defer func() { _ = stageRoot.Close() }()

	proof, err := stageRoot.ReadFile(preparedProofName)
	if err != nil {
		return mapRootError(err)
	}
	var prepared preparedUpload
	if err := json.Unmarshal(proof, &prepared); err != nil {
		return err
	}
	att := prepared.Attachment
	publicName := attachmentID + "-" + sanitizeUploadFilename(att.Name)
	if att.ID != attachmentID || att.RelativePath != path.Join(uploadsSubdir, publicName) {
		return fmt.Errorf("%w: prepared attachment address changed", domain.ErrConflict)
	}
	meta, err := json.Marshal(att)
	if err != nil {
		return err
	}
	preparedMeta, err := stageRoot.ReadFile(preparedMetaName)
	if err != nil {
		return mapRootError(err)
	}
	if !bytes.Equal(meta, preparedMeta) {
		return fmt.Errorf("%w: prepared upload metadata changed", domain.ErrConflict)
	}

	uploadsRoot, uploadsInfo, err := openSessionUploadsRoot(canonicalSessionDir)
	if err != nil {
		return err
	}
	defer func() { _ = uploadsRoot.Close() }()

	if err := verifyPreparedBytes(ctx, stageRoot, preparedBlobName, prepared.Digest, att.SizeBytes); err != nil {
		return err
	}
	if err := verifyPreparedBytes(ctx, stageRoot, preparedPublicName, prepared.Digest, att.SizeBytes); err != nil {
		return err
	}
	if err := linkPreparedUpload(registry, filepath.Join(stageName, preparedBlobName), attachmentID+".blob"); err != nil {
		return err
	}
	expectedUploadsPath := filepath.Join(canonicalSessionDir, uploadsSubdir)
	if err := linkAcrossVerifiedDirs(stagePath, stageInfo, preparedPublicName, expectedUploadsPath, uploadsInfo, publicName); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		from, srcErr := stageRoot.Lstat(preparedPublicName)
		to, dstErr := uploadsRoot.Lstat(publicName)
		if srcErr != nil || dstErr != nil {
			return errors.Join(srcErr, dstErr)
		}
		if !to.Mode().IsRegular() || !os.SameFile(from, to) {
			return fmt.Errorf("%w: attachment id already occupied", domain.ErrConflict)
		}
	}
	if err := syncIntakeDirectories(uploadsRoot, "."); err != nil {
		return err
	}
	if err := syncIntakeDirectories(registry, "."); err != nil {
		return err
	}
	if err := linkPreparedUpload(registry, filepath.Join(stageName, preparedMetaName), attachmentID+".meta.json"); err != nil {
		return err
	}
	return syncIntakeDirectories(registry, ".")
}

func (i *Inspector) DiscardIntakeUpload(sessionDir, commandID string) error {
	sessionID, dataDir, _, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return err
	}
	registry, err := openUploadRegistryRootReadOnly(dataDir, sessionID, false)
	if err != nil {
		return err
	}
	defer func() { _ = registry.Close() }()
	return registry.RemoveAll(intakeUploadStage(commandID))
}

// PruneIntakeUploadStages runs before live requests or recovery workers start.
// Only prepared files with a durable pending receipt can still be published.
func (i *Inspector) PruneIntakeUploadStages(ctx context.Context, pending []domain.PendingIntake) error {
	dataDir, err := filepath.Abs(i.dataDir)
	if err != nil {
		return err
	}
	dataDir, err = filepath.EvalSymlinks(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	root, err := openVerifiedRoot(dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	sessions, err := fs.ReadDir(root.FS(), uploadRegistrySubdir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	retained := make(map[string]struct{}, len(pending))
	for _, command := range pending {
		if command.Operation == domain.IntakeUpload {
			retained[filepath.Join(command.SessionID, intakeUploadStage(command.Address.CommandID))] = struct{}{}
		}
	}
	var failures error
	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, err)
		}
		if !session.IsDir() || validateSessionID(session.Name()) != nil {
			continue
		}
		failures = errors.Join(failures, pruneSessionUploadStages(dataDir, session.Name(), retained))
	}
	return failures
}

func pruneSessionUploadStages(dataDir, sessionID string, retained map[string]struct{}) error {
	registry, err := openUploadRegistryRootReadOnly(dataDir, sessionID, true)
	if err != nil || registry == nil {
		return err
	}
	defer func() { _ = registry.Close() }()
	stages, err := fs.ReadDir(registry.FS(), ".")
	if err != nil {
		return err
	}
	var failures error
	for _, stage := range stages {
		commandID, couldBeStage := strings.CutPrefix(stage.Name(), "command-")
		if !stage.IsDir() || !couldBeStage || validateCanonicalAttachmentID(commandID) != nil {
			continue
		}
		if _, keep := retained[filepath.Join(sessionID, stage.Name())]; !keep {
			failures = errors.Join(failures, registry.RemoveAll(stage.Name()))
		}
	}
	return failures
}

func intakeUploadStage(commandID string) string {
	return "command-" + commandID
}

func syncIntakeDirectories(root *os.Root, dirs ...string) error {
	for _, dir := range dirs {
		f, err := root.Open(dir)
		if err != nil {
			return err
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			return err
		}
	}
	return nil
}

func verifyPreparedBytes(ctx context.Context, root *os.Root, name string, digest [sha256.Size]byte, expectedSize int64) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != expectedSize {
		return fmt.Errorf("%w: prepared attachment changed", domain.ErrConflict)
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	hash := sha256.New()
	n, _, err := copyBoundedWithContext(ctx, hash, f, expectedSize)
	if err != nil {
		return err
	}
	if n != expectedSize || !bytes.Equal(hash.Sum(nil), digest[:]) {
		return fmt.Errorf("%w: prepared attachment changed", domain.ErrConflict)
	}
	return nil
}

func openSessionUploadsRoot(canonicalSessionDir string) (*os.Root, os.FileInfo, error) {
	sessionRoot, err := openVerifiedRoot(canonicalSessionDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = sessionRoot.Close() }()

	if err := ensureContainedDir(sessionRoot, uploadsSubdir, 0o700); err != nil {
		return nil, nil, err
	}
	uploadsRoot, uploadsInfo, err := openVerifiedSubdir(sessionRoot, uploadsSubdir, filepath.Join(canonicalSessionDir, uploadsSubdir))
	if err != nil {
		return nil, nil, mapRootError(err)
	}
	return uploadsRoot, uploadsInfo, nil
}

func linkPreparedUpload(root *os.Root, source, destination string) error {
	if err := root.Link(source, destination); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return mapRootError(err)
		}
		from, srcErr := root.Lstat(source)
		to, dstErr := root.Lstat(destination)
		if srcErr != nil || dstErr != nil {
			return errors.Join(srcErr, dstErr)
		}
		if !to.Mode().IsRegular() || !os.SameFile(from, to) {
			return fmt.Errorf("%w: attachment id already occupied", domain.ErrConflict)
		}
	}
	return nil
}

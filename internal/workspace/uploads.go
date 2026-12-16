package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type uploadMetaRecord struct {
	domain.AttachmentRef
	SHA256 string `json:"sha256,omitempty"`
}

// SaveUpload writes an uploaded attachment once into <sessionDir>/uploads/ and
// records authoritative metadata + SHA-256 in <dataDir>/upload-registry/<sessionID>/.
func (i *Inspector) SaveUpload(
	ctx context.Context,
	sessionDir, filename, mimeType string,
	content io.Reader,
) (domain.AttachmentRef, error) {
	return i.storeUpload(ctx, sessionDir, uuid.NewString(), filename, mimeType, content, false)
}

// PutUpload idempotently stores an upload under a client-supplied canonical UUID.
// A repeat with matching normalized filename, computed MIME type, and SHA-256
// returns the original metadata without rewriting files; mismatches return ErrConflict.
func (i *Inspector) PutUpload(
	ctx context.Context,
	sessionDir, attachmentID, filename, mimeType string,
	content io.Reader,
) (domain.AttachmentRef, error) {
	return i.storeUpload(ctx, sessionDir, attachmentID, filename, mimeType, content, true)
}

// GetUpload reads authoritative upload metadata without creating directories.
func (i *Inspector) GetUpload(
	ctx context.Context,
	sessionDir, attachmentID string,
) (domain.AttachmentRef, error) {
	if err := ctx.Err(); err != nil {
		return domain.AttachmentRef{}, err
	}
	if err := validateCanonicalAttachmentID(attachmentID); err != nil {
		return domain.AttachmentRef{}, err
	}
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	registryRoot, err := openUploadRegistryRootReadOnly(dataDir, sessionID, true)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	defer func() { _ = registryRoot.Close() }()

	meta, err := i.readUploadMeta(ctx, registryRoot, attachmentID, true)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	if err := verifyUploadFilePresent(canonicalSessionDir, meta.AttachmentRef); err != nil {
		return domain.AttachmentRef{}, err
	}
	return meta.AttachmentRef, nil
}

// ResolveUpload verifies authoritative metadata and reads upload bytes on demand
// from <sessionDir>/uploads/ via os.OpenRoot, verifying SHA-256 when bytes are read.
func (i *Inspector) ResolveUpload(
	ctx context.Context,
	sessionDir, attachmentID string,
	prepare func(domain.AttachmentRef) (bool, error),
) (domain.AttachmentRef, []byte, error) {
	if err := ctx.Err(); err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	if err := validateAttachmentID(attachmentID); err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	registryRoot, err := openUploadRegistryRootReadOnly(dataDir, sessionID, false)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	defer func() { _ = registryRoot.Close() }()

	meta, err := i.readUploadMeta(ctx, registryRoot, attachmentID, false)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	f, err := openUploadFile(ctx, canonicalSessionDir, meta.AttachmentRef)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	defer func() { _ = f.Close() }()

	if prepare != nil {
		read, err := prepare(meta.AttachmentRef)
		if err != nil || !read {
			return meta.AttachmentRef, nil, err
		}
	}
	data, err := readExactUploadBytes(ctx, f, meta.SizeBytes)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	if meta.SHA256 != "" {
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != meta.SHA256 {
			return domain.AttachmentRef{}, nil, fmt.Errorf("%w: upload %q digest mismatch", domain.ErrForbidden, attachmentID)
		}
	}
	if meta.IsImage() && resolveUploadMimeType("", data) != meta.MimeType {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: upload %q image type mismatch", domain.ErrForbidden, attachmentID)
	}
	return meta.AttachmentRef, data, nil
}

// OpenUploadContent verifies authoritative upload metadata, pre-checks exact size,
// image MIME, and SHA-256 on the opened descriptor in constant memory before
// rewinding to byte 0, and returns a streaming reader that re-verifies on EOF
// against concurrent modifications.
func (i *Inspector) OpenUploadContent(
	ctx context.Context,
	sessionDir, attachmentID string,
) (domain.AttachmentRef, io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	if err := validateAttachmentID(attachmentID); err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	registryRoot, err := openUploadRegistryRootReadOnly(dataDir, sessionID, false)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	defer func() { _ = registryRoot.Close() }()

	meta, err := i.readUploadMeta(ctx, registryRoot, attachmentID, false)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	f, err := openUploadFile(ctx, canonicalSessionDir, meta.AttachmentRef)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}

	if err := verifyUploadFileDescriptor(ctx, f, meta, attachmentID); err != nil {
		_ = f.Close()
		return domain.AttachmentRef{}, nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return domain.AttachmentRef{}, nil, fmt.Errorf("rewind upload %q: %w", attachmentID, err)
	}

	return meta.AttachmentRef, &verifiedUploadStream{
		reader:       f,
		closer:       f,
		expectedSize: meta.SizeBytes,
		expectedHash: meta.SHA256,
		attachmentID: attachmentID,
		hasher:       sha256.New(),
	}, nil
}

func verifyUploadFileDescriptor(ctx context.Context, f *os.File, meta uploadMetaRecord, attachmentID string) error {
	h := sha256.New()
	buf := make([]byte, uploadCopyBufBytes)
	var total int64
	sniff := make([]byte, 0, 512)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > meta.SizeBytes {
				return fmt.Errorf("%w: upload %q size mismatch", domain.ErrForbidden, attachmentID)
			}
			if len(sniff) < 512 {
				take := min(512-len(sniff), n)
				sniff = append(sniff, buf[:take]...)
			}
			_, _ = h.Write(buf[:n])
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return readErr
		}
	}
	if total != meta.SizeBytes {
		return fmt.Errorf("%w: upload %q size mismatch", domain.ErrForbidden, attachmentID)
	}
	if meta.SHA256 != "" && hex.EncodeToString(h.Sum(nil)) != meta.SHA256 {
		return fmt.Errorf("%w: upload %q digest mismatch", domain.ErrForbidden, attachmentID)
	}
	if meta.IsImage() && resolveUploadMimeType("", sniff) != meta.MimeType {
		return fmt.Errorf("%w: upload %q image type mismatch", domain.ErrForbidden, attachmentID)
	}
	return nil
}

type verifiedUploadStream struct {
	reader       io.Reader
	closer       io.Closer
	expectedSize int64
	expectedHash string
	attachmentID string
	hasher       hash.Hash
	readBytes    int64
	verified     bool
	once         sync.Once
	closeErr     error
}

func (v *verifiedUploadStream) Read(p []byte) (int, error) {
	n, err := v.reader.Read(p)
	if n > 0 {
		v.readBytes += int64(n)
		_, _ = v.hasher.Write(p[:n])
		if v.readBytes > v.expectedSize {
			return 0, fmt.Errorf("%w: upload %q size mismatch", domain.ErrForbidden, v.attachmentID)
		}
	}
	if errors.Is(err, io.EOF) && !v.verified {
		v.verified = true
		if v.readBytes != v.expectedSize {
			return 0, fmt.Errorf("%w: upload %q size mismatch", domain.ErrForbidden, v.attachmentID)
		}
		if v.expectedHash != "" && hex.EncodeToString(v.hasher.Sum(nil)) != v.expectedHash {
			return 0, fmt.Errorf("%w: upload %q digest mismatch", domain.ErrForbidden, v.attachmentID)
		}
	}
	return n, err
}

func (v *verifiedUploadStream) Close() error {
	v.once.Do(func() {
		if v.closer != nil {
			v.closeErr = v.closer.Close()
		}
	})
	return v.closeErr
}

func (i *Inspector) storeUpload(
	ctx context.Context,
	sessionDir, attachmentID, filename, mimeType string,
	content io.Reader,
	allowIdempotent bool,
) (domain.AttachmentRef, error) {
	if err := ctx.Err(); err != nil {
		return domain.AttachmentRef{}, err
	}
	if strings.TrimSpace(sessionDir) == "" || strings.TrimSpace(filename) == "" || content == nil {
		return domain.AttachmentRef{}, fmt.Errorf("%w: sessionDir, filename, and content are required", domain.ErrBadRequest)
	}
	if allowIdempotent {
		if err := validateCanonicalAttachmentID(attachmentID); err != nil {
			return domain.AttachmentRef{}, err
		}
	}

	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, err
	}

	safeName := sanitizeUploadFilename(filename)
	storedName := attachmentID + "-" + safeName
	metaName := attachmentID + ".meta.json"

	registryRoot, err := ensureUploadRegistryRoot(dataDir, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	defer func() { _ = registryRoot.Close() }()

	if _, statErr := registryRoot.Lstat(metaName); statErr == nil {
		if allowIdempotent {
			return i.verifyExistingPutUpload(ctx, registryRoot, canonicalSessionDir, attachmentID, safeName, mimeType, content)
		}
		return domain.AttachmentRef{}, fmt.Errorf("%w: upload metadata already exists", domain.ErrForbidden)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return domain.AttachmentRef{}, fmt.Errorf("stat upload metadata: %w", mapUploadPathError(statErr))
	}

	uploadsRoot, err := openSessionUploadsRoot(canonicalSessionDir)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	defer func() { _ = uploadsRoot.Close() }()

	tmpName := ".upload-" + uuid.NewString() + ".tmp"
	tmpFile, err := uploadsRoot.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("create upload temp file: %w", mapRootError(err))
	}
	removeTmp := true
	defer func() {
		if tmpFile != nil {
			_ = tmpFile.Close()
		}
		if removeTmp {
			_ = uploadsRoot.Remove(tmpName)
		}
	}()

	h := sha256.New()
	sizeBytes, resolvedMime, err := copyBoundedWithContext(ctx, io.MultiWriter(tmpFile, h), content, mimeType, i.maxUploadBytes)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	if err := tmpFile.Sync(); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("sync upload file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		tmpFile = nil
		return domain.AttachmentRef{}, fmt.Errorf("close upload file: %w", err)
	}
	tmpFile = nil

	sumHex := hex.EncodeToString(h.Sum(nil))
	if err := uploadsRoot.Link(tmpName, storedName); err != nil {
		if errors.Is(err, os.ErrExist) {
			if allowIdempotent {
				return i.verifyExistingPutUploadByDigest(ctx, registryRoot, canonicalSessionDir, attachmentID, safeName, resolvedMime, sizeBytes, sumHex)
			}
			return domain.AttachmentRef{}, fmt.Errorf("%w: upload file %s already exists", domain.ErrConflict, storedName)
		}
		return domain.AttachmentRef{}, fmt.Errorf("publish upload file: %w", mapRootError(err))
	}
	_ = uploadsRoot.Remove(tmpName)
	removeTmp = false

	meta := uploadMetaRecord{
		AttachmentRef: domain.AttachmentRef{
			ID:           attachmentID,
			Name:         safeName,
			RelativePath: path.Join(uploadsSubdir, storedName),
			MimeType:     resolvedMime,
			SizeBytes:    sizeBytes,
			CreatedAt:    i.clock(),
		},
		SHA256: sumHex,
	}
	if err := writeMetaExclusive(registryRoot, metaName, meta); err != nil {
		_ = uploadsRoot.Remove(storedName)
		if allowIdempotent && errors.Is(err, os.ErrExist) {
			return i.verifyExistingPutUploadByDigest(ctx, registryRoot, canonicalSessionDir, attachmentID, safeName, resolvedMime, sizeBytes, sumHex)
		}
		if errors.Is(err, os.ErrExist) {
			return domain.AttachmentRef{}, fmt.Errorf("%w: upload metadata already exists", domain.ErrForbidden)
		}
		return domain.AttachmentRef{}, fmt.Errorf("write upload metadata: %w", err)
	}

	syncDirBestEffort(filepath.Join(canonicalSessionDir, uploadsSubdir))
	syncDirBestEffort(filepath.Join(dataDir, uploadRegistrySubdir, sessionID))
	return meta.AttachmentRef, nil
}

func (i *Inspector) verifyExistingPutUpload(
	ctx context.Context,
	registryRoot *os.Root,
	canonicalSessionDir, attachmentID, safeName, clientMime string,
	content io.Reader,
) (domain.AttachmentRef, error) {
	h := sha256.New()
	sizeBytes, resolvedMime, err := copyBoundedWithContext(ctx, h, content, clientMime, i.maxUploadBytes)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	return i.verifyExistingPutUploadByDigest(ctx, registryRoot, canonicalSessionDir, attachmentID, safeName, resolvedMime, sizeBytes, hex.EncodeToString(h.Sum(nil)))
}

func (i *Inspector) verifyExistingPutUploadByDigest(
	ctx context.Context,
	registryRoot *os.Root,
	canonicalSessionDir, attachmentID, safeName, resolvedMime string,
	sizeBytes int64,
	sumHex string,
) (domain.AttachmentRef, error) {
	meta, err := i.readUploadMeta(ctx, registryRoot, attachmentID, true)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.AttachmentRef{}, fmt.Errorf("%w: upload %q already occupied", domain.ErrConflict, attachmentID)
		}
		return domain.AttachmentRef{}, err
	}
	if meta.Name != safeName {
		return domain.AttachmentRef{}, fmt.Errorf("%w: upload %q filename mismatch", domain.ErrConflict, attachmentID)
	}
	if meta.SizeBytes != sizeBytes || meta.MimeType != resolvedMime || (meta.SHA256 != "" && meta.SHA256 != sumHex) {
		return domain.AttachmentRef{}, fmt.Errorf("%w: upload %q payload mismatch", domain.ErrConflict, attachmentID)
	}
	if err := verifyUploadFilePresent(canonicalSessionDir, meta.AttachmentRef); err != nil {
		return domain.AttachmentRef{}, err
	}
	return meta.AttachmentRef, nil
}

// PrepareIntakeUpload stages upload bytes once inside <sessionDir>/uploads/ and
// writes compact stage metadata in <dataDir>/upload-registry/<sessionID>/.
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
	if i.maxUploadBytes > 0 && int64(len(data)) > i.maxUploadBytes {
		return domain.ErrPayloadTooLarge
	}
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return err
	}
	uploadsRoot, err := openSessionUploadsRoot(canonicalSessionDir)
	if err != nil {
		return err
	}
	defer func() { _ = uploadsRoot.Close() }()

	head := data[:min(512, len(data))]
	mimeType := resolveUploadMimeType(req.MIMEType, head)
	if strings.HasPrefix(mimeType, "image/") && len(data) > domain.MaxInlineImageBytes {
		return domain.ErrPayloadTooLarge
	}
	name := sanitizeUploadFilename(req.Filename)
	sum := sha256.Sum256(data)
	meta := uploadMetaRecord{
		AttachmentRef: domain.AttachmentRef{
			ID:           req.AttachmentID,
			Name:         name,
			RelativePath: path.Join(uploadsSubdir, req.AttachmentID+"-"+name),
			MimeType:     mimeType,
			SizeBytes:    int64(len(data)),
			CreatedAt:    i.clock(),
		},
		SHA256: hex.EncodeToString(sum[:]),
	}

	if err := writeFileAtomic(uploadsRoot, intakeStageBlobName(req.Address.CommandID), data, 0o600); err != nil {
		return err
	}
	registryRoot, err := ensureUploadRegistryRoot(dataDir, sessionID)
	if err != nil {
		_ = uploadsRoot.Remove(intakeStageBlobName(req.Address.CommandID))
		return err
	}
	defer func() { _ = registryRoot.Close() }()

	encoded, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(registryRoot, intakeStageMetaName(req.Address.CommandID), append(encoded, '\n'), 0o600); err != nil {
		_ = uploadsRoot.Remove(intakeStageBlobName(req.Address.CommandID))
		return err
	}
	syncDirBestEffort(filepath.Join(canonicalSessionDir, uploadsSubdir))
	syncDirBestEffort(filepath.Join(dataDir, uploadRegistrySubdir, sessionID))
	return nil
}

// StageIntakeUploadStream streams upload bytes directly into a unique temp file
// inside <sessionDir>/uploads/ while computing SHA-256 and sniffing MIME type.
// Commit publishes the intake stage atomically; Discard removes the temp file.
func (i *Inspector) StageIntakeUploadStream(
	ctx context.Context,
	sessionDir string,
	req domain.IntakeUploadRequest,
	source io.Reader,
) (domain.StagedIntakeUpload, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if source == nil {
		return nil, domain.ErrBadRequest
	}
	if err := validateCanonicalAttachmentID(req.AttachmentID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Filename) == "" {
		return nil, domain.ErrBadRequest
	}
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return nil, err
	}
	uploadsRoot, err := openSessionUploadsRoot(canonicalSessionDir)
	if err != nil {
		return nil, err
	}

	tmpName := ".intake-stream-" + uuid.NewString() + ".tmp"
	tmpFile, err := uploadsRoot.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = uploadsRoot.Close()
		return nil, fmt.Errorf("create intake upload temp file: %w", mapRootError(err))
	}

	cleanupTmp := true
	defer func() {
		if !cleanupTmp {
			return
		}
		if tmpFile != nil {
			_ = tmpFile.Close()
		}
		_ = uploadsRoot.Remove(tmpName)
		_ = uploadsRoot.Close()
	}()

	hasher := sha256.New()
	sizeBytes, mimeType, err := copyBoundedWithContext(ctx, io.MultiWriter(tmpFile, hasher), source, req.MIMEType, i.maxUploadBytes)
	if err != nil {
		return nil, err
	}
	if err := tmpFile.Sync(); err != nil {
		return nil, fmt.Errorf("sync intake upload file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		tmpFile = nil
		return nil, fmt.Errorf("close intake upload file: %w", err)
	}
	tmpFile = nil

	var sum [sha256.Size]byte
	copy(sum[:], hasher.Sum(nil))
	name := sanitizeUploadFilename(req.Filename)
	meta := uploadMetaRecord{
		AttachmentRef: domain.AttachmentRef{
			ID:           req.AttachmentID,
			Name:         name,
			RelativePath: path.Join(uploadsSubdir, req.AttachmentID+"-"+name),
			MimeType:     mimeType,
			SizeBytes:    sizeBytes,
			CreatedAt:    i.clock(),
		},
		SHA256: hex.EncodeToString(sum[:]),
	}

	cleanupTmp = false
	return &stagedIntakeUpload{
		uploadsRoot:         uploadsRoot,
		tmpName:             tmpName,
		stageBlobName:       intakeStageBlobName(req.Address.CommandID),
		stageMetaName:       intakeStageMetaName(req.Address.CommandID),
		dataDir:             dataDir,
		sessionID:           sessionID,
		canonicalSessionDir: canonicalSessionDir,
		meta:                meta,
		digest:              sum,
	}, nil
}

type stagedIntakeUpload struct {
	mu                  sync.Mutex
	uploadsRoot         *os.Root
	tmpName             string
	stageBlobName       string
	stageMetaName       string
	dataDir             string
	sessionID           string
	canonicalSessionDir string
	meta                uploadMetaRecord
	digest              [sha256.Size]byte
	done                bool
}

func (s *stagedIntakeUpload) Digest() [sha256.Size]byte {
	return s.digest
}

func (s *stagedIntakeUpload) Commit(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	defer func() {
		_ = s.uploadsRoot.Close()
		s.done = true
	}()
	if err := s.uploadsRoot.Rename(s.tmpName, s.stageBlobName); err != nil {
		_ = s.uploadsRoot.Remove(s.tmpName)
		return mapRootError(err)
	}
	registryRoot, err := ensureUploadRegistryRoot(s.dataDir, s.sessionID)
	if err != nil {
		_ = s.uploadsRoot.Remove(s.stageBlobName)
		return err
	}
	defer func() { _ = registryRoot.Close() }()

	encoded, err := json.Marshal(s.meta)
	if err != nil {
		_ = s.uploadsRoot.Remove(s.stageBlobName)
		return err
	}
	if err := writeFileAtomic(registryRoot, s.stageMetaName, append(encoded, '\n'), 0o600); err != nil {
		_ = s.uploadsRoot.Remove(s.stageBlobName)
		return err
	}
	syncDirBestEffort(filepath.Join(s.canonicalSessionDir, uploadsSubdir))
	syncDirBestEffort(filepath.Join(s.dataDir, uploadRegistrySubdir, s.sessionID))
	return nil
}

func (s *stagedIntakeUpload) Discard() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return nil
	}
	s.done = true
	return errors.Join(s.uploadsRoot.Remove(s.tmpName), s.uploadsRoot.Close())
}

// ApplyIntakeUpload atomically publishes a previously staged upload within
// <sessionDir>/uploads/ and records its metadata in upload-registry.
func (i *Inspector) ApplyIntakeUpload(ctx context.Context, sessionDir, commandID, attachmentID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return err
	}
	registryRoot, err := ensureUploadRegistryRoot(dataDir, sessionID)
	if err != nil {
		return err
	}
	defer func() { _ = registryRoot.Close() }()

	stageBytes, err := readBoundedRootFile(ctx, registryRoot, intakeStageMetaName(commandID), maxMetaReadBytes)
	if err != nil {
		return mapRootError(err)
	}
	var staged uploadMetaRecord
	if err := json.Unmarshal(stageBytes, &staged); err != nil {
		return fmt.Errorf("%w: invalid staged upload metadata", domain.ErrConflict)
	}
	publicName := attachmentID + "-" + sanitizeUploadFilename(staged.Name)
	if staged.ID != attachmentID || staged.RelativePath != path.Join(uploadsSubdir, publicName) {
		return fmt.Errorf("%w: prepared attachment address changed", domain.ErrConflict)
	}

	uploadsRoot, err := openSessionUploadsRoot(canonicalSessionDir)
	if err != nil {
		return err
	}
	defer func() { _ = uploadsRoot.Close() }()

	stageBlob := intakeStageBlobName(commandID)
	if err := uploadsRoot.Link(stageBlob, publicName); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return mapRootError(err)
		}
		from, srcErr := uploadsRoot.Lstat(stageBlob)
		to, dstErr := uploadsRoot.Lstat(publicName)
		if srcErr != nil || dstErr != nil {
			return errors.Join(mapRootError(srcErr), mapRootError(dstErr))
		}
		if !to.Mode().IsRegular() || !os.SameFile(from, to) {
			return fmt.Errorf("%w: attachment id already occupied", domain.ErrConflict)
		}
	}

	metaName := attachmentID + ".meta.json"
	if err := writeMetaExclusive(registryRoot, metaName, staged); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		existing, readErr := i.readUploadMeta(ctx, registryRoot, attachmentID, false)
		if readErr != nil {
			return readErr
		}
		if existing.Name != staged.Name || existing.MimeType != staged.MimeType ||
			existing.SizeBytes != staged.SizeBytes || existing.SHA256 != staged.SHA256 {
			return fmt.Errorf("%w: attachment id already occupied", domain.ErrConflict)
		}
	}
	syncDirBestEffort(filepath.Join(canonicalSessionDir, uploadsSubdir))
	syncDirBestEffort(filepath.Join(dataDir, uploadRegistrySubdir, sessionID))
	return nil
}

// DiscardIntakeUpload removes temporary intake staging files for commandID.
func (i *Inspector) DiscardIntakeUpload(sessionDir, commandID string) error {
	sessionID, dataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return err
	}
	var errs error
	if registryRoot, err := openUploadRegistryRootReadOnly(dataDir, sessionID, true); err == nil {
		if rmErr := registryRoot.Remove(intakeStageMetaName(commandID)); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			errs = errors.Join(errs, rmErr)
		}
		_ = registryRoot.Close()
	} else if !errors.Is(err, domain.ErrNotFound) {
		errs = errors.Join(errs, err)
	}
	if sessionRoot, err := openVerifiedRoot(canonicalSessionDir); err == nil {
		if uploadsRoot, _, err := openVerifiedSubdir(sessionRoot, uploadsSubdir, filepath.Join(canonicalSessionDir, uploadsSubdir)); err == nil {
			if rmErr := uploadsRoot.Remove(intakeStageBlobName(commandID)); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				errs = errors.Join(errs, rmErr)
			}
			_ = uploadsRoot.Close()
		}
		_ = sessionRoot.Close()
	}
	return errs
}

// PruneIntakeUploadStages removes orphaned upload stages that have no pending intake receipt.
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
	for _, cmd := range pending {
		if cmd.Operation == domain.IntakeUpload {
			retained[filepath.Join(cmd.SessionID, intakeStageMetaName(cmd.Address.CommandID))] = struct{}{}
		}
	}
	var failures error
	for _, sess := range sessions {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, err)
		}
		if !sess.IsDir() || validateSessionID(sess.Name()) != nil {
			continue
		}
		failures = errors.Join(failures, pruneSessionUploadStages(dataDir, sess.Name(), retained))
	}
	return failures
}

func pruneSessionUploadStages(dataDir, sessionID string, retained map[string]struct{}) error {
	registry, err := openUploadRegistryRootReadOnly(dataDir, sessionID, true)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		return err
	}
	defer func() { _ = registry.Close() }()

	entries, err := fs.ReadDir(registry.FS(), ".")
	if err != nil {
		return err
	}
	var failures error
	for _, entry := range entries {
		rest, hasPrefix := strings.CutPrefix(entry.Name(), "command-")
		commandID, hasSuffix := strings.CutSuffix(rest, ".stage.json")
		if entry.IsDir() || !hasPrefix || !hasSuffix || validateCanonicalAttachmentID(commandID) != nil {
			continue
		}
		if _, keep := retained[filepath.Join(sessionID, entry.Name())]; keep {
			continue
		}
		if rmErr := registry.Remove(entry.Name()); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			failures = errors.Join(failures, rmErr)
		}
		sessionDir := filepath.Join(dataDir, sessionsSubdir, sessionID)
		if sessionRoot, err := openVerifiedRoot(sessionDir); err == nil {
			if uploadsRoot, _, err := openVerifiedSubdir(sessionRoot, uploadsSubdir, filepath.Join(sessionDir, uploadsSubdir)); err == nil {
				_ = uploadsRoot.Remove(intakeStageBlobName(commandID))
				_ = uploadsRoot.Close()
			}
			_ = sessionRoot.Close()
		}
	}
	return failures
}

func intakeStageMetaName(commandID string) string { return "command-" + commandID + ".stage.json" }
func intakeStageBlobName(commandID string) string { return ".intake-" + commandID + ".tmp" }

func writeMetaExclusive(registryRoot *os.Root, metaName string, meta uploadMetaRecord) error {
	encoded, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmpMeta := ".meta-" + uuid.NewString() + ".tmp"
	f, err := registryRoot.OpenFile(tmpMeta, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return mapRootError(err)
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
		_ = registryRoot.Remove(tmpMeta)
	}()
	if _, err := f.Write(encoded); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		f = nil
		return err
	}
	f = nil
	if err := registryRoot.Link(tmpMeta, metaName); err != nil {
		return err
	}
	return nil
}

func (i *Inspector) readUploadMeta(
	ctx context.Context,
	registryRoot *os.Root,
	attachmentID string,
	allowMissing bool,
) (uploadMetaRecord, error) {
	metaName := attachmentID + ".meta.json"
	data, err := readBoundedRootFile(ctx, registryRoot, metaName, maxMetaReadBytes)
	if err != nil {
		if allowMissing && errors.Is(err, os.ErrNotExist) {
			return uploadMetaRecord{}, fmt.Errorf("upload %q: %w", attachmentID, domain.ErrNotFound)
		}
		if errors.Is(err, domain.ErrForbidden) {
			return uploadMetaRecord{}, err
		}
		return uploadMetaRecord{}, mapUploadPathError(err)
	}
	var meta uploadMetaRecord
	if err := json.Unmarshal(data, &meta); err != nil {
		return uploadMetaRecord{}, fmt.Errorf("%w: invalid upload metadata", domain.ErrForbidden)
	}
	if meta.ID != attachmentID || meta.SizeBytes < 0 || (i.maxUploadBytes > 0 && meta.SizeBytes > i.maxUploadBytes) || !isSafeUploadRelativePath(meta.RelativePath) {
		return uploadMetaRecord{}, fmt.Errorf("%w: invalid upload metadata fields", domain.ErrForbidden)
	}
	return meta, nil
}

func uploadFileNameFromRef(ref domain.AttachmentRef) (string, error) {
	name, ok := strings.CutPrefix(ref.RelativePath, uploadsSubdir+"/")
	if !ok || name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("%w: invalid upload relative path", domain.ErrForbidden)
	}
	return name, nil
}

func verifyUploadFilePresent(canonicalSessionDir string, ref domain.AttachmentRef) error {
	name, err := uploadFileNameFromRef(ref)
	if err != nil {
		return err
	}
	sessionRoot, _, err := openVerifiedRootWithRawError(canonicalSessionDir)
	if err != nil {
		return fmt.Errorf("%w: upload %q unavailable", domain.ErrForbidden, ref.ID)
	}
	defer func() { _ = sessionRoot.Close() }()

	uploadsRoot, _, err := openVerifiedSubdir(sessionRoot, uploadsSubdir, filepath.Join(canonicalSessionDir, uploadsSubdir))
	if err != nil {
		return fmt.Errorf("%w: upload %q unavailable", domain.ErrForbidden, ref.ID)
	}
	defer func() { _ = uploadsRoot.Close() }()

	info, err := uploadsRoot.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != ref.SizeBytes {
		return fmt.Errorf("%w: upload %q missing or invalid", domain.ErrForbidden, ref.ID)
	}
	return nil
}

func openUploadFile(ctx context.Context, canonicalSessionDir string, ref domain.AttachmentRef) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name, err := uploadFileNameFromRef(ref)
	if err != nil {
		return nil, err
	}
	sessionRoot, _, err := openVerifiedRootWithRawError(canonicalSessionDir)
	if err != nil {
		return nil, mapUploadPathError(err)
	}
	defer func() { _ = sessionRoot.Close() }()

	uploadsRoot, _, err := openVerifiedSubdir(sessionRoot, uploadsSubdir, filepath.Join(canonicalSessionDir, uploadsSubdir))
	if err != nil {
		return nil, mapUploadPathError(err)
	}
	defer func() { _ = uploadsRoot.Close() }()

	info, err := uploadsRoot.Lstat(name)
	if err != nil {
		return nil, mapUploadPathError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: upload file must be a regular file", domain.ErrForbidden)
	}
	f, err := uploadsRoot.Open(name)
	if err != nil {
		return nil, mapUploadPathError(err)
	}
	fInfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fInfo.Mode().IsRegular() || !os.SameFile(info, fInfo) || fInfo.Size() != ref.SizeBytes {
		_ = f.Close()
		return nil, fmt.Errorf("%w: upload file identity or size mismatch", domain.ErrForbidden)
	}
	return f, nil
}

func readBoundedRootFile(ctx context.Context, root *os.Root, name string, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: entry must be a regular file", domain.ErrForbidden)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, truncated, err := readBoundedWithContext(ctx, f, limit)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("%w: metadata exceeds size limit", domain.ErrForbidden)
	}
	return data, nil
}

func readExactUploadBytes(ctx context.Context, file io.Reader, size int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data := make([]byte, size+1)
	for offset := 0; offset < int(size); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunkEnd := min(offset+(32<<10), int(size))
		n, err := io.ReadFull(file, data[offset:chunkEnd])
		offset += n
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, fmt.Errorf("%w: upload size mismatch: %w", domain.ErrForbidden, err)
			}
			return nil, fmt.Errorf("read upload bytes: %w", err)
		}
	}
	n, err := file.Read(data[size:])
	if n != 0 {
		return nil, fmt.Errorf("%w: upload size mismatch", domain.ErrForbidden)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("check end of upload: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data[:size], nil
}

func (i *Inspector) resolveSessionDir(sessionDir string) (sessionID, canonicalDataDir, canonicalSessionDir string, err error) {
	if i.dataDir == "" {
		return "", "", "", fmt.Errorf("%w: workspace data directory is not configured", domain.ErrForbidden)
	}
	if strings.TrimSpace(sessionDir) == "" || !filepath.IsAbs(sessionDir) {
		return "", "", "", fmt.Errorf("%w: session directory must be absolute", domain.ErrForbidden)
	}
	if strings.ContainsRune(sessionDir, '\x00') || hasTraversalSegment(sessionDir) {
		return "", "", "", fmt.Errorf("%w: invalid session directory", domain.ErrForbidden)
	}
	absDataDir, err := filepath.Abs(i.dataDir)
	if err != nil {
		return "", "", "", fmt.Errorf("resolve data dir: %w", err)
	}
	evalDataDir, err := filepath.EvalSymlinks(absDataDir)
	if err != nil {
		return "", "", "", fmt.Errorf("canonicalize data dir: %w", mapUploadPathError(err))
	}
	canonicalDataDir = filepath.Clean(evalDataDir)

	sessionsBase := filepath.Join(canonicalDataDir, sessionsSubdir)
	sessionsLstat, err := os.Lstat(sessionsBase)
	if err != nil {
		return "", "", "", fmt.Errorf("stat sessions dir: %w", mapUploadPathError(err))
	}
	if sessionsLstat.Mode()&os.ModeSymlink != 0 || !sessionsLstat.IsDir() {
		return "", "", "", fmt.Errorf("%w: sessions dir must be a real directory", domain.ErrForbidden)
	}

	cleanSessionDir := filepath.Clean(sessionDir)
	sessionLstat, err := os.Lstat(cleanSessionDir)
	if err != nil {
		return "", "", "", fmt.Errorf("stat session dir: %w", mapUploadPathError(err))
	}
	if sessionLstat.Mode()&os.ModeSymlink != 0 || !sessionLstat.IsDir() {
		return "", "", "", fmt.Errorf("%w: session dir must be a real directory", domain.ErrForbidden)
	}
	evalSessionDir, err := filepath.EvalSymlinks(cleanSessionDir)
	if err != nil {
		return "", "", "", fmt.Errorf("canonicalize session dir: %w", mapUploadPathError(err))
	}
	canonicalSessionDir = filepath.Clean(evalSessionDir)
	if canonicalSessionDir != cleanSessionDir {
		return "", "", "", fmt.Errorf("%w: session dir symlink mismatch", domain.ErrForbidden)
	}

	rel, err := filepath.Rel(sessionsBase, canonicalSessionDir)
	if err != nil || rel == "." || rel == ".." || strings.ContainsAny(rel, `/\`) {
		return "", "", "", fmt.Errorf("%w: session dir is outside configured sessions directory", domain.ErrForbidden)
	}
	if err := validateSessionID(rel); err != nil {
		return "", "", "", fmt.Errorf("%w: %w", domain.ErrForbidden, err)
	}
	return rel, canonicalDataDir, canonicalSessionDir, nil
}

func openSessionUploadsRoot(canonicalSessionDir string) (*os.Root, error) {
	sessionRoot, err := openVerifiedRoot(canonicalSessionDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sessionRoot.Close() }()

	if err := ensureContainedDir(sessionRoot, uploadsSubdir, 0o700); err != nil {
		return nil, err
	}
	uploadsRoot, _, err := openVerifiedSubdir(sessionRoot, uploadsSubdir, filepath.Join(canonicalSessionDir, uploadsSubdir))
	if err != nil {
		return nil, mapRootError(err)
	}
	return uploadsRoot, nil
}

func ensureUploadRegistryRoot(canonicalDataDir, sessionID string) (*os.Root, error) {
	dataRoot, err := openVerifiedRoot(canonicalDataDir)
	if err != nil {
		return nil, fmt.Errorf("open data dir: %w", err)
	}
	defer func() { _ = dataRoot.Close() }()

	if err := ensureContainedDir(dataRoot, uploadRegistrySubdir, 0o700); err != nil {
		return nil, fmt.Errorf("ensure upload registry dir: %w", err)
	}
	registryBaseRoot, err := dataRoot.OpenRoot(uploadRegistrySubdir)
	if err != nil {
		return nil, fmt.Errorf("open upload registry dir: %w", mapRootError(err))
	}
	defer func() { _ = registryBaseRoot.Close() }()

	if err := ensureContainedDir(registryBaseRoot, sessionID, 0o700); err != nil {
		return nil, fmt.Errorf("ensure session upload registry dir: %w", err)
	}
	registryRoot, err := registryBaseRoot.OpenRoot(sessionID)
	if err != nil {
		return nil, fmt.Errorf("open session upload registry dir: %w", mapRootError(err))
	}
	if err := verifyOpenRootPath(registryRoot, filepath.Join(canonicalDataDir, uploadRegistrySubdir, sessionID)); err != nil {
		_ = registryRoot.Close()
		return nil, err
	}
	return registryRoot, nil
}

func openUploadRegistryRootReadOnly(canonicalDataDir, sessionID string, allowMissing bool) (*os.Root, error) {
	dataRoot, _, err := openVerifiedRootWithRawError(canonicalDataDir)
	if err != nil {
		return nil, mapRegistryDirError("upload registry", err, false)
	}
	defer func() { _ = dataRoot.Close() }()

	regBasePath := filepath.Join(canonicalDataDir, uploadRegistrySubdir)
	registryBaseRoot, _, err := openVerifiedSubdir(dataRoot, uploadRegistrySubdir, regBasePath)
	if err != nil {
		return nil, mapRegistryDirError("upload registry", err, allowMissing)
	}
	defer func() { _ = registryBaseRoot.Close() }()

	registryRoot, _, err := openVerifiedSubdir(registryBaseRoot, sessionID, filepath.Join(regBasePath, sessionID))
	if err != nil {
		return nil, mapRegistryDirError("session upload registry", err, allowMissing)
	}
	return registryRoot, nil
}

func openVerifiedSubdir(parent *os.Root, name, expectedPath string) (*os.Root, os.FileInfo, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, nil, domain.ErrForbidden
	}
	subRoot, err := parent.OpenRoot(name)
	if err != nil {
		return nil, nil, err
	}
	dotInfo, err := subRoot.Stat(".")
	if err != nil {
		_ = subRoot.Close()
		return nil, nil, err
	}
	if !dotInfo.IsDir() || !os.SameFile(info, dotInfo) {
		_ = subRoot.Close()
		return nil, nil, domain.ErrForbidden
	}
	if err := checkOpenRootPath(subRoot, expectedPath); err != nil {
		_ = subRoot.Close()
		return nil, nil, err
	}
	return subRoot, dotInfo, nil
}

func mapRegistryDirError(label string, err error, allowMissing bool) error {
	if allowMissing && errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", label, domain.ErrNotFound)
	}
	mapped := mapUploadPathError(err)
	if errors.Is(mapped, domain.ErrForbidden) {
		return fmt.Errorf("%w: %s unavailable", domain.ErrForbidden, label)
	}
	return fmt.Errorf("open %s: %w", label, mapped)
}

func mapUploadPathError(err error) error {
	var pathErr *os.PathError
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ELOOP) || errors.Is(err, domain.ErrBadRequest) ||
		(errors.As(err, &pathErr) && pathErr.Err.Error() == "path escapes from parent") {
		return fmt.Errorf("%w: %w", domain.ErrForbidden, err)
	}
	return err
}

func validateCanonicalAttachmentID(attachmentID string) error {
	if len(attachmentID) != 36 {
		return fmt.Errorf("%w: attachmentId must be a canonical UUID", domain.ErrBadRequest)
	}
	parsed, err := uuid.Parse(attachmentID)
	if err != nil || parsed.String() != attachmentID {
		return fmt.Errorf("%w: attachmentId must be a canonical UUID", domain.ErrBadRequest)
	}
	return nil
}

func validateAttachmentID(attachmentID string) error {
	if attachmentID == "" || strings.TrimSpace(attachmentID) != attachmentID ||
		attachmentID == "." || attachmentID == ".." || strings.Contains(attachmentID, "..") ||
		strings.ContainsAny(attachmentID, `/\`) {
		return fmt.Errorf("%w: invalid attachment id", domain.ErrForbidden)
	}
	for _, r := range attachmentID {
		if r == 0 || r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("%w: invalid attachment id", domain.ErrForbidden)
		}
	}
	return nil
}

func isSafeUploadRelativePath(rel string) bool {
	if rel == "" || strings.ContainsRune(rel, '\x00') || strings.Contains(rel, `\`) || hasTraversalSegment(rel) {
		return false
	}
	clean := path.Clean(rel)
	return clean == rel && strings.HasPrefix(clean, uploadsSubdir+"/") && len(clean) > len(uploadsSubdir)+1
}

func resolveUploadMimeType(clientMime string, sniffHead []byte) string {
	detected := "application/octet-stream"
	if len(sniffHead) > 0 {
		detected = http.DetectContentType(sniffHead)
	}
	detectedMediaType, _, err := mime.ParseMediaType(detected)
	if err != nil {
		detectedMediaType = strings.ToLower(strings.TrimSpace(detected))
	}
	if strings.HasPrefix(detectedMediaType, "image/") {
		return detectedMediaType
	}
	trimmedClient := strings.TrimSpace(clientMime)
	if trimmedClient == "" {
		return detected
	}
	clientMediaType, _, err := mime.ParseMediaType(trimmedClient)
	if err != nil || strings.HasPrefix(strings.ToLower(clientMediaType), "image/") {
		return detected
	}
	return trimmedClient
}

func sanitizeUploadFilename(raw string) string {
	cleaned := strings.ReplaceAll(raw, "\x00", "")
	cleaned = strings.ReplaceAll(cleaned, "\\", "/")
	cleaned = strings.TrimRight(cleaned, "/")
	base := path.Base(cleaned)
	if base == "" || base == "." || base == ".." || base == "/" {
		return "upload"
	}
	var b strings.Builder
	b.Grow(len(base))
	lastUnderscore := false
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			if r == '_' {
				if lastUnderscore {
					continue
				}
				lastUnderscore = true
			} else {
				lastUnderscore = false
			}
			b.WriteRune(r)
		} else if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	safe := b.String()
	for strings.Contains(safe, "..") {
		safe = strings.ReplaceAll(safe, "..", "_")
	}
	safe = strings.TrimLeft(safe, "._-")
	safe = strings.TrimRight(safe, "._")
	if safe == "" {
		return "upload"
	}
	if len(safe) > maxSafeNameBytes {
		ext := path.Ext(safe)
		if len(ext) > 0 && len(ext) <= 20 && len(ext) < maxSafeNameBytes {
			safe = safe[:maxSafeNameBytes-len(ext)] + ext
		} else {
			safe = safe[:maxSafeNameBytes]
		}
	}
	return safe
}

func copyBoundedWithContext(ctx context.Context, dst io.Writer, src io.Reader, clientMime string, limit int64) (int64, string, error) {
	buf := make([]byte, uploadCopyBufBytes)
	var total int64
	sniff := make([]byte, 0, 512)
	resolvedMime := ""
	mimeResolved := false
	effectiveLimit := limit
	imageLimited := false

	applySniffedLimit := func() {
		if mimeResolved {
			return
		}
		mimeResolved = true
		resolvedMime = resolveUploadMimeType(clientMime, sniff)
		if strings.HasPrefix(resolvedMime, "image/") && (effectiveLimit <= 0 || domain.MaxInlineImageBytes < effectiveLimit) {
			effectiveLimit = domain.MaxInlineImageBytes
			imageLimited = true
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return total, resolvedMime, err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			if len(sniff) < 512 {
				take := min(512-len(sniff), n)
				sniff = append(sniff, buf[:take]...)
				if len(sniff) == 512 {
					applySniffedLimit()
				}
			}
			if effectiveLimit > 0 && total+int64(n) > effectiveLimit {
				if imageLimited {
					return total, resolvedMime, fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
				}
				return total, resolvedMime, fmt.Errorf("%w: upload exceeds limit of %d bytes", domain.ErrPayloadTooLarge, limit)
			}
			written, writeErr := dst.Write(buf[:n])
			total += int64(written)
			if writeErr != nil {
				return total, resolvedMime, fmt.Errorf("write upload: %w", writeErr)
			}
			if written != n {
				return total, resolvedMime, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				applySniffedLimit()
				if imageLimited && total > domain.MaxInlineImageBytes {
					return total, resolvedMime, fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
				}
				return total, resolvedMime, nil
			}
			return total, resolvedMime, fmt.Errorf("read upload: %w", readErr)
		}
	}
}

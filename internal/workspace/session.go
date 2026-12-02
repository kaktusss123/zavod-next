package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	sessionsSubdir       = "sessions"
	uploadsSubdir        = "uploads"
	uploadRegistrySubdir = "upload-registry"
	manifestJSONName     = "workspace.json"
	manifestMDName       = "AGENTS.md"
	maxSafeNameBytes     = 100
)

type manifestProject struct {
	Name            string             `json:"name"`
	CanonicalPath   string             `json:"canonicalPath"`
	Kind            domain.ProjectKind `json:"kind"`
	AgentKitTaskRef string             `json:"agentKitTaskRef,omitempty"`
	AddedAt         *time.Time         `json:"addedAt,omitempty"`
}

type workspaceManifest struct {
	Version       int               `json:"version"`
	ReadOnly      bool              `json:"readOnly"`
	SourceOfTruth string            `json:"sourceOfTruth"`
	GeneratedAt   time.Time         `json:"generatedAt"`
	SessionDir    string            `json:"sessionDir"`
	Projects      []manifestProject `json:"projects"`
}

// EnsureSessionDir validates sessionID, creates <dataDir>/sessions/<sessionID>/ and
// <dataDir>/sessions/<sessionID>/uploads/ with mode 0700, and returns the canonical path.
func (i *Inspector) EnsureSessionDir(sessionID string) (string, error) {
	if i.dataDir == "" {
		return "", fmt.Errorf("%w: workspace data directory is not configured", domain.ErrBadRequest)
	}
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}

	absDataDir, err := filepath.Abs(i.dataDir)
	if err != nil {
		return "", fmt.Errorf("resolve data dir: %w", err)
	}
	sessionsBase := filepath.Join(absDataDir, sessionsSubdir)
	if err := os.MkdirAll(sessionsBase, 0o700); err != nil {
		return "", fmt.Errorf("create sessions dir: %w", err)
	}

	sessionsRoot, err := os.OpenRoot(sessionsBase)
	if err != nil {
		return "", fmt.Errorf("open sessions root: %w", mapRootError(err))
	}
	defer func() { _ = sessionsRoot.Close() }()

	if err := ensureContainedDir(sessionsRoot, sessionID, 0o700); err != nil {
		return "", fmt.Errorf("ensure session dir: %w", err)
	}

	sessionRoot, err := sessionsRoot.OpenRoot(sessionID)
	if err != nil {
		return "", fmt.Errorf("open session root: %w", mapRootError(err))
	}
	defer func() { _ = sessionRoot.Close() }()

	if err := ensureContainedDir(sessionRoot, uploadsSubdir, 0o700); err != nil {
		return "", fmt.Errorf("ensure uploads dir: %w", err)
	}

	rawSessionDir := filepath.Join(sessionsBase, sessionID)
	canonical, err := filepath.EvalSymlinks(rawSessionDir)
	if err != nil {
		return "", fmt.Errorf("canonicalize session dir: %w", err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return "", fmt.Errorf("abs session dir: %w", err)
	}
	return canonical, nil
}

// SyncAgentManifest atomically writes workspace.json and AGENTS.md strictly one-way
// from the provided SQLite-backed projects list. It never reads either file back.
func (i *Inspector) SyncAgentManifest(sessionDir string, projects []domain.ProjectRef) error {
	if strings.TrimSpace(sessionDir) == "" {
		return fmt.Errorf("%w: session directory is required", domain.ErrBadRequest)
	}

	root, err := openVerifiedRoot(sessionDir)
	if err != nil {
		return fmt.Errorf("open session dir: %w", err)
	}
	defer func() { _ = root.Close() }()

	manifestBytes, err := i.renderWorkspaceJSON(sessionDir, projects)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", manifestJSONName, err)
	}
	if err := writeFileAtomic(root, manifestJSONName, manifestBytes, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", manifestJSONName, err)
	}

	agentsBytes := renderAgentsMarkdown(sessionDir, projects)
	if err := writeFileAtomic(root, manifestMDName, agentsBytes, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", manifestMDName, err)
	}

	syncDirBestEffort(sessionDir)
	return nil
}

// SaveUpload saves an uploaded attachment copy inside <sessionDir>/uploads/ for user
// viewing and stores the authoritative metadata (<id>.meta.json) and immutable byte
// copy (<id>.blob, mode 0400) strictly outside sessionDir in
// <dataDir>/upload-registry/<sessionID>/.
func (i *Inspector) SaveUpload(
	ctx context.Context,
	sessionDir, filename, mimeType string,
	content io.Reader,
) (domain.AttachmentRef, error) {
	if err := ctx.Err(); err != nil {
		return domain.AttachmentRef{}, err
	}
	if strings.TrimSpace(sessionDir) == "" || strings.TrimSpace(filename) == "" || content == nil {
		return domain.AttachmentRef{}, fmt.Errorf("%w: sessionDir, filename, and content are required", domain.ErrBadRequest)
	}

	sessionID, canonicalDataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, err
	}

	safeName := sanitizeUploadFilename(filename)
	attachmentID := uuid.NewString()
	storedName := attachmentID + "-" + safeName
	blobName := attachmentID + ".blob"
	metaName := attachmentID + ".meta.json"

	sessionRoot, err := openVerifiedRoot(canonicalSessionDir)
	if err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("open session dir: %w", err)
	}
	defer func() { _ = sessionRoot.Close() }()

	if err := ensureContainedDir(sessionRoot, uploadsSubdir, 0o700); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("ensure uploads dir: %w", err)
	}

	uploadsRoot, err := sessionRoot.OpenRoot(uploadsSubdir)
	if err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("open uploads dir: %w", mapRootError(err))
	}
	defer func() { _ = uploadsRoot.Close() }()

	registryRoot, err := ensureUploadRegistryRoot(canonicalDataDir, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	defer func() { _ = registryRoot.Close() }()

	dstUpload, err := uploadsRoot.OpenFile(storedName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("create upload file: %w", mapRootError(err))
	}

	dstBlob, err := registryRoot.OpenFile(blobName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o400)
	if err != nil {
		_ = dstUpload.Close()
		_ = uploadsRoot.Remove(storedName)
		return domain.AttachmentRef{}, fmt.Errorf("create private upload blob: %w", mapRootError(err))
	}

	committed := false
	defer func() {
		if !committed {
			if dstUpload != nil {
				_ = dstUpload.Close()
			}
			if dstBlob != nil {
				_ = dstBlob.Close()
			}
			_ = uploadsRoot.Remove(storedName)
			_ = registryRoot.Remove(blobName)
			_ = registryRoot.Remove(metaName)
		}
	}()

	sizeBytes, sniffHead, err := copyBoundedWithContext(ctx, io.MultiWriter(dstUpload, dstBlob), content, i.maxUploadBytes)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	resolvedMime := resolveUploadMimeType(mimeType, sniffHead)
	if strings.HasPrefix(resolvedMime, "image/") && sizeBytes > domain.MaxInlineImageBytes {
		return domain.AttachmentRef{}, fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
	}
	if err := dstUpload.Sync(); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("sync upload file: %w", err)
	}
	if err := dstUpload.Close(); err != nil {
		dstUpload = nil
		return domain.AttachmentRef{}, fmt.Errorf("close upload file: %w", err)
	}
	dstUpload = nil

	if err := dstBlob.Chmod(0o400); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("chmod private upload blob: %w", err)
	}
	if err := dstBlob.Sync(); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("sync private upload blob: %w", err)
	}
	if err := dstBlob.Close(); err != nil {
		dstBlob = nil
		return domain.AttachmentRef{}, fmt.Errorf("close private upload blob: %w", err)
	}
	dstBlob = nil

	att := domain.AttachmentRef{
		ID:           attachmentID,
		Name:         safeName,
		RelativePath: path.Join(uploadsSubdir, storedName),
		MimeType:     resolvedMime,
		SizeBytes:    sizeBytes,
		CreatedAt:    i.clock(),
	}

	metaBytes, err := json.Marshal(att)
	if err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("marshal upload metadata: %w", err)
	}
	metaBytes = append(metaBytes, '\n')

	if err := writeFileAtomic(registryRoot, metaName, metaBytes, 0o600); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("write private upload metadata: %w", err)
	}
	committed = true

	syncDirBestEffort(filepath.Join(canonicalSessionDir, uploadsSubdir))
	syncDirBestEffort(filepath.Join(canonicalDataDir, uploadRegistrySubdir, sessionID))

	return att, nil
}

// ResolveUpload verifies attachmentID against server-private metadata and immutable bytes
// stored strictly outside sessionDir in <dataDir>/upload-registry/<sessionID>/.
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

	sessionID, canonicalDataDir, _, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}

	registryRoot, err := openUploadRegistryRootReadOnly(canonicalDataDir, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	defer func() { _ = registryRoot.Close() }()

	metaName := attachmentID + ".meta.json"
	metaBytes, err := readPrivateRegistryFile(ctx, registryRoot, metaName, maxMetaReadBytes)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}

	var ref domain.AttachmentRef
	if err := json.Unmarshal(metaBytes, &ref); err != nil {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: invalid upload metadata", domain.ErrForbidden)
	}
	if ref.ID != attachmentID {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: upload metadata id mismatch", domain.ErrForbidden)
	}
	if ref.SizeBytes < 0 || ref.SizeBytes > i.maxUploadBytes {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: upload metadata size out of bounds", domain.ErrForbidden)
	}
	if !isSafeUploadRelativePath(ref.RelativePath) {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: upload metadata relative path is invalid", domain.ErrForbidden)
	}

	blobName := attachmentID + ".blob"
	blobFile, size, err := openPrivateRegistryFile(ctx, registryRoot, blobName)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	defer func() { _ = blobFile.Close() }()
	if size != ref.SizeBytes {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: upload blob size mismatch", domain.ErrForbidden)
	}
	if prepare != nil {
		read, err := prepare(ref)
		if err != nil {
			return domain.AttachmentRef{}, nil, err
		}
		if !read {
			return ref, nil, nil
		}
	}

	blob, err := readPrivateUploadBlob(ctx, blobFile, ref.SizeBytes)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	if ref.IsImage() && resolveUploadMimeType("", blob) != ref.MimeType {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: upload blob image type mismatch", domain.ErrForbidden)
	}

	return ref, blob, nil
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
	if filepath.Join(sessionsBase, rel) != canonicalSessionDir {
		return "", "", "", fmt.Errorf("%w: session dir mismatch", domain.ErrForbidden)
	}

	return rel, canonicalDataDir, canonicalSessionDir, nil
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
	expectedPath := filepath.Join(canonicalDataDir, uploadRegistrySubdir, sessionID)
	if err := verifyOpenRootPath(registryRoot, expectedPath); err != nil {
		_ = registryRoot.Close()
		return nil, err
	}
	return registryRoot, nil
}

func openUploadRegistryRootReadOnly(canonicalDataDir, sessionID string) (*os.Root, error) {
	dataRoot, _, err := openVerifiedRootWithRawError(canonicalDataDir)
	if err != nil {
		return nil, fmt.Errorf("open data dir: %w", mapUploadPathError(err))
	}
	defer func() { _ = dataRoot.Close() }()

	regBaseInfo, err := dataRoot.Lstat(uploadRegistrySubdir)
	if err != nil {
		return nil, fmt.Errorf("stat upload registry: %w", mapUploadPathError(err))
	}
	if !regBaseInfo.IsDir() {
		return nil, fmt.Errorf("%w: upload registry must be a real directory", domain.ErrForbidden)
	}
	registryBaseRoot, err := dataRoot.OpenRoot(uploadRegistrySubdir)
	if err != nil {
		return nil, fmt.Errorf("open upload registry: %w", mapUploadPathError(err))
	}
	defer func() { _ = registryBaseRoot.Close() }()

	regSessInfo, err := registryBaseRoot.Lstat(sessionID)
	if err != nil {
		return nil, fmt.Errorf("stat session upload registry: %w", mapUploadPathError(err))
	}
	if !regSessInfo.IsDir() {
		return nil, fmt.Errorf("%w: session upload registry must be a real directory", domain.ErrForbidden)
	}
	registryRoot, err := registryBaseRoot.OpenRoot(sessionID)
	if err != nil {
		return nil, fmt.Errorf("open session upload registry: %w", mapUploadPathError(err))
	}
	expectedPath := filepath.Join(canonicalDataDir, uploadRegistrySubdir, sessionID)
	if err := checkOpenRootPath(registryRoot, expectedPath); err != nil {
		_ = registryRoot.Close()
		return nil, mapUploadPathError(err)
	}
	return registryRoot, nil
}

// Only absence or a known path violation makes a private upload unusable.
func mapUploadPathError(err error) error {
	var pathErr *os.PathError
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ELOOP) || errors.Is(err, domain.ErrBadRequest) ||
		(errors.As(err, &pathErr) && pathErr.Err.Error() == "path escapes from parent") {
		return fmt.Errorf("%w: %w", domain.ErrForbidden, err)
	}
	return err
}

func openPrivateRegistryFile(ctx context.Context, root *os.Root, name string) (*os.File, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, 0, fmt.Errorf("stat private upload entry %s: %w", name, mapUploadPathError(err))
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%w: private upload entry %s must be a regular file", domain.ErrForbidden, name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, 0, fmt.Errorf("open private upload entry %s: %w", name, mapUploadPathError(err))
	}
	fInfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("stat open private upload entry %s: %w", name, err)
	}
	if !fInfo.Mode().IsRegular() || !os.SameFile(info, fInfo) {
		_ = f.Close()
		return nil, 0, fmt.Errorf("%w: private upload entry %s identity mismatch", domain.ErrForbidden, name)
	}
	return f, fInfo.Size(), nil
}

func readPrivateRegistryFile(ctx context.Context, root *os.Root, name string, limit int64) ([]byte, error) {
	f, _, err := openPrivateRegistryFile(ctx, root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	data, truncated, err := readBoundedWithContext(ctx, f, limit)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("read private upload entry %s: %w", name, err)
	}
	if truncated {
		return nil, fmt.Errorf("%w: private upload entry %s exceeds size limit", domain.ErrForbidden, name)
	}
	return data, nil
}

func readPrivateUploadBlob(ctx context.Context, file io.Reader, size int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Read one extra byte to detect growth after the file was opened, without
	// dynamically expanding a buffer proportional to unverified input.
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
				return nil, fmt.Errorf("%w: upload blob size mismatch: %w", domain.ErrForbidden, err)
			}
			return nil, fmt.Errorf("read private upload blob: %w", err)
		}
	}
	n, err := file.Read(data[size:])
	if n != 0 {
		return nil, fmt.Errorf("%w: upload blob size mismatch", domain.ErrForbidden)
	}
	if err == nil {
		return nil, io.ErrNoProgress
	}
	if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("check end of private upload blob: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data[:size], nil
}

func validateAttachmentID(attachmentID string) error {
	if attachmentID == "" || strings.TrimSpace(attachmentID) != attachmentID {
		return fmt.Errorf("%w: invalid attachment id", domain.ErrForbidden)
	}
	if attachmentID == "." || attachmentID == ".." || strings.Contains(attachmentID, "..") {
		return fmt.Errorf("%w: attachment id contains path traversal", domain.ErrForbidden)
	}
	if strings.ContainsAny(attachmentID, `/\`) {
		return fmt.Errorf("%w: attachment id contains path separator", domain.ErrForbidden)
	}
	for _, r := range attachmentID {
		if r == 0 || r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("%w: attachment id contains invalid character", domain.ErrForbidden)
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

	// Real images are always classified from their magic bytes.
	if strings.HasPrefix(detectedMediaType, "image/") {
		return detectedMediaType
	}

	trimmedClient := strings.TrimSpace(clientMime)
	if trimmedClient == "" {
		return detected
	}

	clientMediaType, _, err := mime.ParseMediaType(trimmedClient)
	if err != nil {
		return detected
	}
	// Reject spoofed image/* MIME claims for non-image payloads.
	if strings.HasPrefix(strings.ToLower(clientMediaType), "image/") {
		return detected
	}
	return trimmedClient
}

func validateSessionID(sessionID string) error {
	if sessionID == "" || strings.TrimSpace(sessionID) != sessionID {
		return fmt.Errorf("%w: invalid session id", domain.ErrBadRequest)
	}
	if sessionID == "." || sessionID == ".." || strings.Contains(sessionID, "..") {
		return fmt.Errorf("%w: session id contains path traversal", domain.ErrBadRequest)
	}
	if strings.ContainsAny(sessionID, `/\`) {
		return fmt.Errorf("%w: session id contains path separator", domain.ErrBadRequest)
	}
	for _, r := range sessionID {
		if r == 0 || r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("%w: session id contains invalid character", domain.ErrBadRequest)
		}
	}
	return nil
}

func ensureContainedDir(root *os.Root, name string, perm os.FileMode) error {
	info, err := root.Lstat(name)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return mapRootError(err)
		}
		if mkErr := root.Mkdir(name, perm); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return mapRootError(mkErr)
		}
		if chErr := root.Chmod(name, perm); chErr != nil {
			return mapRootError(chErr)
		}
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s must not be a symlink", domain.ErrForbidden, name)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", domain.ErrBadRequest, name)
	}
	if chErr := root.Chmod(name, perm); chErr != nil {
		return mapRootError(chErr)
	}
	return nil
}

func (i *Inspector) renderWorkspaceJSON(sessionDir string, projects []domain.ProjectRef) ([]byte, error) {
	items := make([]manifestProject, 0, len(projects))
	for _, p := range projects {
		var addedAt *time.Time
		if !p.AddedAt.IsZero() {
			t := p.AddedAt.UTC()
			addedAt = &t
		}
		items = append(items, manifestProject{
			Name:            p.Name,
			CanonicalPath:   p.CanonicalPath,
			Kind:            p.Kind,
			AgentKitTaskRef: p.AgentKitTaskRef,
			AddedAt:         addedAt,
		})
	}
	doc := workspaceManifest{
		Version:       1,
		ReadOnly:      true,
		SourceOfTruth: "sqlite:session_projects",
		GeneratedAt:   i.clock(),
		SessionDir:    sessionDir,
		Projects:      items,
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func renderAgentsMarkdown(sessionDir string, projects []domain.ProjectRef) []byte {
	var b strings.Builder
	b.WriteString("# ZAVOD Session Workspace\n\n")
	b.WriteString("> Generated one-way by ZAVOD from SQLite `session_projects`.\n")
	b.WriteString("> Editing this file or `workspace.json` does not expand sandbox or file-access permissions.\n\n")
	b.WriteString("## Session Directory\n\n")
	fmt.Fprintf(&b, "- `%s`\n\n", sessionDir)
	b.WriteString("## Attached Projects\n\n")
	if len(projects) == 0 {
		b.WriteString("_No projects attached._\n")
		return []byte(b.String())
	}
	for _, p := range projects {
		kind := string(p.Kind)
		if kind == "" {
			kind = string(domain.ProjectKindDir)
		}
		fmt.Fprintf(&b, "- **%s** (`%s`): `%s`", p.Name, kind, p.CanonicalPath)
		if p.AgentKitTaskRef != "" {
			fmt.Fprintf(&b, " — agent-kit task `%s`", p.AgentKitTaskRef)
		}
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

func writeFileAtomic(root *os.Root, name string, data []byte, perm os.FileMode) error {
	tmpName := fmt.Sprintf(".%s.%s.tmp", name, uuid.NewString())
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return mapRootError(err)
	}

	committed := false
	defer func() {
		if !committed {
			_ = f.Close()
			_ = root.Remove(tmpName)
		}
	}()

	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpName, name); err != nil {
		return mapRootError(err)
	}
	committed = true
	return nil
}

func syncDirBestEffort(dirPath string) {
	d, err := os.Open(dirPath)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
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

func copyBoundedWithContext(ctx context.Context, dst io.Writer, src io.Reader, limit int64) (int64, []byte, error) {
	buf := make([]byte, uploadCopyBufBytes)
	var total int64
	sniff := make([]byte, 0, 512)

	for {
		if err := ctx.Err(); err != nil {
			return total, sniff, err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			if total+int64(n) > limit {
				return total, sniff, fmt.Errorf("%w: upload exceeds limit of %d bytes", domain.ErrPayloadTooLarge, limit)
			}
			if len(sniff) < 512 {
				take := min(512-len(sniff), n)
				sniff = append(sniff, buf[:take]...)
			}
			written, writeErr := dst.Write(buf[:n])
			total += int64(written)
			if writeErr != nil {
				return total, sniff, fmt.Errorf("write upload: %w", writeErr)
			}
			if written != n {
				return total, sniff, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return total, sniff, nil
			}
			return total, sniff, fmt.Errorf("read upload: %w", readErr)
		}
	}
}

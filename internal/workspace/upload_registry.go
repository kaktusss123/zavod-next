package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (i *Inspector) loadPrivateUpload(
	ctx context.Context,
	sessionDir, attachmentID string,
	allowMissing bool,
	prepare func(domain.AttachmentRef) (bool, error),
) (domain.AttachmentRef, []byte, error) {
	sessionID, canonicalDataDir, _, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}

	registryRoot, err := openUploadRegistryRootReadOnly(canonicalDataDir, sessionID, allowMissing)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	defer func() { _ = registryRoot.Close() }()

	return i.loadPrivateUploadFromRegistry(ctx, registryRoot, attachmentID, allowMissing, prepare)
}

func (i *Inspector) loadPrivateUploadFromRegistry(
	ctx context.Context,
	registryRoot *os.Root,
	attachmentID string,
	allowMissing bool,
	prepare func(domain.AttachmentRef) (bool, error),
) (domain.AttachmentRef, []byte, error) {
	metaName := attachmentID + ".meta.json"
	blobName := attachmentID + ".blob"

	if allowMissing {
		if _, err := registryRoot.Lstat(metaName); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if _, blobErr := registryRoot.Lstat(blobName); errors.Is(blobErr, os.ErrNotExist) {
					return domain.AttachmentRef{}, nil, fmt.Errorf("upload %q: %w", attachmentID, domain.ErrNotFound)
				} else if blobErr == nil {
					return domain.AttachmentRef{}, nil, fmt.Errorf("%w: incomplete upload record %q", domain.ErrForbidden, attachmentID)
				} else {
					return domain.AttachmentRef{}, nil, fmt.Errorf("stat private upload entry %s: %w", blobName, mapUploadPathError(blobErr))
				}
			}
			return domain.AttachmentRef{}, nil, fmt.Errorf("stat private upload entry %s: %w", metaName, mapUploadPathError(err))
		}
	}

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

func openUploadRegistryRootReadOnly(canonicalDataDir, sessionID string, allowMissing bool) (*os.Root, error) {
	dataRoot, _, err := openVerifiedRootWithRawError(canonicalDataDir)
	if err != nil {
		return nil, fmt.Errorf("open data dir: %w", mapUploadPathError(err))
	}
	defer func() { _ = dataRoot.Close() }()

	regBaseInfo, err := dataRoot.Lstat(uploadRegistrySubdir)
	if err != nil {
		if allowMissing && errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("upload registry: %w", domain.ErrNotFound)
		}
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
		if allowMissing && errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("session upload registry: %w", domain.ErrNotFound)
		}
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

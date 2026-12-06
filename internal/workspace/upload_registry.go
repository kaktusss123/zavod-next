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

func incompletePrivateUploadError(attachmentID string) error {
	return fmt.Errorf("%w: upload %q has an incomplete private record; partial files may remain and retrying does not resolve the uncertainty", domain.ErrForbidden, attachmentID)
}

func (i *Inspector) openPrivateUploadRecord(
	ctx context.Context,
	registryRoot *os.Root,
	attachmentID string,
	allowMissing bool,
) (domain.AttachmentRef, *os.File, error) {
	metaName := attachmentID + ".meta.json"
	blobName := attachmentID + ".blob"

	if _, err := registryRoot.Lstat(metaName); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, blobErr := registryRoot.Lstat(blobName); blobErr == nil {
				return domain.AttachmentRef{}, nil, incompletePrivateUploadError(attachmentID)
			} else if errors.Is(blobErr, os.ErrNotExist) {
				if allowMissing {
					return domain.AttachmentRef{}, nil, fmt.Errorf("upload %q: %w", attachmentID, domain.ErrNotFound)
				}
			} else {
				return domain.AttachmentRef{}, nil, fmt.Errorf("stat private upload entry %s: %w", blobName, mapUploadPathError(blobErr))
			}
		}
		return domain.AttachmentRef{}, nil, fmt.Errorf("stat private upload entry %s: %w", metaName, mapUploadPathError(err))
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
		if errors.Is(err, os.ErrNotExist) {
			return domain.AttachmentRef{}, nil, incompletePrivateUploadError(attachmentID)
		}
		return domain.AttachmentRef{}, nil, err
	}
	if size != ref.SizeBytes {
		_ = blobFile.Close()
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: upload blob size mismatch", domain.ErrForbidden)
	}
	return ref, blobFile, nil
}

func (i *Inspector) loadPrivateUploadFromRegistry(
	ctx context.Context,
	registryRoot *os.Root,
	attachmentID string,
	allowMissing bool,
	prepare func(domain.AttachmentRef) (bool, error),
) (domain.AttachmentRef, []byte, error) {
	ref, blobFile, err := i.openPrivateUploadRecord(ctx, registryRoot, attachmentID, allowMissing)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	defer func() { _ = blobFile.Close() }()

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
		return nil, mapRegistryDirError("upload registry", err, false)
	}
	defer func() { _ = dataRoot.Close() }()

	regBasePath := filepath.Join(canonicalDataDir, uploadRegistrySubdir)
	registryBaseRoot, _, err := openVerifiedSubdir(dataRoot, uploadRegistrySubdir, regBasePath)
	if err != nil {
		return nil, mapRegistryDirError("upload registry", err, allowMissing)
	}
	defer func() { _ = registryBaseRoot.Close() }()

	regSessPath := filepath.Join(regBasePath, sessionID)
	registryRoot, _, err := openVerifiedSubdir(registryBaseRoot, sessionID, regSessPath)
	if err != nil {
		return nil, mapRegistryDirError("session upload registry", err, allowMissing)
	}
	return registryRoot, nil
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

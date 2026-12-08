package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"unicode"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// SaveUpload saves an uploaded attachment copy inside <sessionDir>/uploads/ for user
// viewing and stores the authoritative metadata (<id>.meta.json) and immutable byte
// copy (<id>.blob, mode 0400) strictly outside sessionDir in
// <dataDir>/upload-registry/<sessionID>/.
func (i *Inspector) SaveUpload(
	ctx context.Context,
	sessionDir, filename, mimeType string,
	content io.Reader,
) (domain.AttachmentRef, error) {
	return i.storeUpload(ctx, sessionDir, uuid.NewString(), filename, mimeType, content, false)
}

// PutUpload idempotently stores an upload under a client-supplied canonical UUID.
// A repeat with the same key, normalized filename, computed MIME type, and bytes
// returns the original private registry record without modifying any files; for
// non-image uploads the public copy inside <sessionDir>/uploads/ must also still
// be a safe regular file matching the private bytes.
func (i *Inspector) PutUpload(
	ctx context.Context,
	sessionDir, attachmentID, filename, mimeType string,
	content io.Reader,
) (domain.AttachmentRef, error) {
	return i.storeUpload(ctx, sessionDir, attachmentID, filename, mimeType, content, true)
}

// GetUpload reads authoritative private upload metadata for attachmentID without
// creating any directories. For non-image uploads it also verifies that the
// current public copy inside <sessionDir>/uploads/ is a safe regular file
// matching the private bytes.
func (i *Inspector) GetUpload(
	ctx context.Context,
	sessionDir, attachmentID string,
) (domain.AttachmentRef, error) {
	return i.getVerifiedUpload(ctx, sessionDir, attachmentID, true, true)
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
	return i.loadPrivateUpload(ctx, sessionDir, attachmentID, false, prepare)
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

	sessionID, canonicalDataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, err
	}

	safeName := sanitizeUploadFilename(filename)
	storedName := attachmentID + "-" + safeName
	blobName := attachmentID + ".blob"
	metaName := attachmentID + ".meta.json"

	registryRoot, err := ensureUploadRegistryRoot(canonicalDataDir, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	defer func() { _ = registryRoot.Close() }()

	// Check metadata before reserving the blob so an orphan .meta.json never
	// creates a transient zero-byte .blob that concurrent GET/Resolve could accept.
	if _, statErr := registryRoot.Lstat(metaName); statErr == nil {
		if allowIdempotent {
			return i.verifyExistingPutUpload(ctx, registryRoot, canonicalSessionDir, attachmentID, safeName, mimeType, content)
		}
		return domain.AttachmentRef{}, fmt.Errorf("%w: upload metadata already exists", domain.ErrForbidden)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return domain.AttachmentRef{}, fmt.Errorf("stat private upload metadata: %w", mapUploadPathError(statErr))
	}

	// Reserve the private blob exclusively before creating any public copy so
	// concurrent writers for the same attachmentID cannot race across filenames.
	dstBlob, err := registryRoot.OpenFile(blobName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o400)
	if err != nil {
		if allowIdempotent && errors.Is(err, os.ErrExist) {
			return i.verifyExistingPutUpload(ctx, registryRoot, canonicalSessionDir, attachmentID, safeName, mimeType, content)
		}
		return domain.AttachmentRef{}, fmt.Errorf("create private upload blob: %w", mapRootError(err))
	}

	var (
		dstUpload     *os.File
		uploadsRoot   *os.Root
		createdUpload bool
		committed     bool
	)
	defer func() {
		if !committed {
			if dstUpload != nil {
				_ = dstUpload.Close()
			}
			if dstBlob != nil {
				_ = dstBlob.Close()
			}
			if createdUpload && uploadsRoot != nil {
				_ = uploadsRoot.Remove(storedName)
			}
			_ = registryRoot.Remove(blobName)
		}
		if uploadsRoot != nil {
			_ = uploadsRoot.Close()
		}
	}()

	sessionRoot, err := openVerifiedRoot(canonicalSessionDir)
	if err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("open session dir: %w", err)
	}
	defer func() { _ = sessionRoot.Close() }()

	if err := ensureContainedDir(sessionRoot, uploadsSubdir, 0o700); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("ensure uploads dir: %w", err)
	}

	uploadsRoot, err = sessionRoot.OpenRoot(uploadsSubdir)
	if err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("open uploads dir: %w", mapRootError(err))
	}

	dstUpload, err = uploadsRoot.OpenFile(storedName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return domain.AttachmentRef{}, fmt.Errorf("%w: upload file %s already exists", domain.ErrConflict, storedName)
		}
		return domain.AttachmentRef{}, fmt.Errorf("create upload file: %w", mapRootError(err))
	}
	createdUpload = true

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

func (i *Inspector) verifyExistingPutUpload(
	ctx context.Context,
	registryRoot *os.Root,
	canonicalSessionDir, attachmentID, safeName, mimeType string,
	content io.Reader,
) (domain.AttachmentRef, error) {
	metaName := attachmentID + ".meta.json"
	if _, err := registryRoot.Lstat(metaName); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.AttachmentRef{}, fmt.Errorf("%w: upload %q is incomplete or in progress; partial files may remain and retrying does not resolve the uncertainty", domain.ErrConflict, attachmentID)
		}
		return domain.AttachmentRef{}, fmt.Errorf("stat private upload entry %s: %w", metaName, mapUploadPathError(err))
	}

	existingRef, blobFile, err := i.openPrivateUploadRecord(ctx, registryRoot, attachmentID, false)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	defer func() { _ = blobFile.Close() }()

	if existingRef.Name != safeName {
		return domain.AttachmentRef{}, fmt.Errorf("%w: upload %q filename mismatch", domain.ErrConflict, attachmentID)
	}

	expectedSum, err := hashExactWithContext(ctx, blobFile, existingRef.SizeBytes)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	matched, incomingMime, err := compareUploadContentHash(ctx, content, existingRef.SizeBytes, expectedSum, mimeType, i.maxUploadBytes)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	if !matched || incomingMime != existingRef.MimeType {
		return domain.AttachmentRef{}, fmt.Errorf("%w: upload %q payload mismatch", domain.ErrConflict, attachmentID)
	}
	if !existingRef.IsImage() {
		if err := verifyPublicUploadCopy(ctx, canonicalSessionDir, existingRef, nil, &expectedSum); err != nil {
			return domain.AttachmentRef{}, err
		}
	}
	return existingRef, nil
}

func compareUploadContentHash(
	ctx context.Context,
	src io.Reader,
	expectedSize int64,
	expectedSum [sha256.Size]byte,
	clientMime string,
	limit int64,
) (bool, string, error) {
	h := sha256.New()
	sizeBytes, sniffHead, err := copyBoundedWithContext(ctx, h, src, limit)
	if err != nil {
		return false, "", err
	}
	if sizeBytes != expectedSize {
		return false, "", nil
	}
	if !bytes.Equal(h.Sum(nil), expectedSum[:]) {
		return false, "", nil
	}
	resolvedMime := resolveUploadMimeType(clientMime, sniffHead)
	if strings.HasPrefix(resolvedMime, "image/") && sizeBytes > domain.MaxInlineImageBytes {
		return false, "", fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
	}
	return true, resolvedMime, nil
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

func hashExactWithContext(ctx context.Context, src io.Reader, expectedSize int64) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	h := sha256.New()
	n, _, err := copyBoundedWithContext(ctx, h, src, expectedSize)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return zero, ctxErr
		}
		if errors.Is(err, domain.ErrPayloadTooLarge) {
			return zero, fmt.Errorf("%w: upload size mismatch", domain.ErrForbidden)
		}
		return zero, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return zero, ctxErr
	}
	if n != expectedSize {
		return zero, fmt.Errorf("%w: upload size mismatch", domain.ErrForbidden)
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

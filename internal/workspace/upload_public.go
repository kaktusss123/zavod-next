package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func publicUploadUnavailableError(attachmentID string) error {
	return fmt.Errorf("%w: upload %q is registered, but its public copy is missing, modified, or unavailable", domain.ErrForbidden, attachmentID)
}

func mapPublicUploadError(attachmentID string, err error) error {
	if errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.EISDIR) ||
		errors.Is(err, syscall.ELOOP) ||
		errors.Is(err, domain.ErrForbidden) ||
		errors.Is(err, domain.ErrBadRequest) ||
		isRootEscapeOrForbidden(err) {
		return publicUploadUnavailableError(attachmentID)
	}
	return fmt.Errorf("verify public upload %q: %w", attachmentID, err)
}

// VerifyPublicUpload checks that a registered non-image upload still has a safe
// regular public copy inside <sessionDir>/uploads/ whose bytes match the private
// blob. Images are delivered from private bytes and pass without inspecting the
// public path. Passing does not guarantee immutability after return.
func (i *Inspector) VerifyPublicUpload(ctx context.Context, sessionDir, attachmentID string) error {
	_, err := i.getVerifiedUpload(ctx, sessionDir, attachmentID, false, false)
	return err
}

func (i *Inspector) getVerifiedUpload(
	ctx context.Context,
	sessionDir, attachmentID string,
	strictUUID, allowMissing bool,
) (domain.AttachmentRef, error) {
	if err := ctx.Err(); err != nil {
		return domain.AttachmentRef{}, err
	}
	if strictUUID {
		if err := validateCanonicalAttachmentID(attachmentID); err != nil {
			return domain.AttachmentRef{}, err
		}
	} else {
		if err := validateAttachmentID(attachmentID); err != nil {
			return domain.AttachmentRef{}, err
		}
	}

	sessionID, canonicalDataDir, canonicalSessionDir, err := i.resolveSessionDir(sessionDir)
	if err != nil {
		return domain.AttachmentRef{}, err
	}

	registryRoot, err := openUploadRegistryRootReadOnly(canonicalDataDir, sessionID, allowMissing)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	defer func() { _ = registryRoot.Close() }()

	ref, blobFile, err := i.openPrivateUploadRecord(ctx, registryRoot, attachmentID, allowMissing)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	defer func() { _ = blobFile.Close() }()

	if !ref.IsImage() {
		if err := verifyPublicUploadCopy(ctx, canonicalSessionDir, ref, blobFile, nil); err != nil {
			return domain.AttachmentRef{}, err
		}
	}
	return ref, nil
}

func verifyPublicUploadCopy(
	ctx context.Context,
	canonicalSessionDir string,
	ref domain.AttachmentRef,
	privateBlob io.Reader,
	expectedSum *[sha256.Size]byte,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	publicName, ok := strings.CutPrefix(ref.RelativePath, uploadsSubdir+"/")
	if !ok || publicName == "" || publicName == "." || publicName == ".." || strings.ContainsAny(publicName, `/\`) {
		return publicUploadUnavailableError(ref.ID)
	}

	sessionRoot, sessInfo, err := openVerifiedRootWithRawError(canonicalSessionDir)
	if err != nil {
		return mapPublicUploadError(ref.ID, err)
	}
	defer func() { _ = sessionRoot.Close() }()

	expectedUploadsPath := filepath.Join(canonicalSessionDir, uploadsSubdir)
	uploadsRoot, uploadsInfo, err := openVerifiedSubdir(sessionRoot, uploadsSubdir, expectedUploadsPath)
	if err != nil {
		return mapPublicUploadError(ref.ID, err)
	}
	defer func() { _ = uploadsRoot.Close() }()

	lstatBefore, err := uploadsRoot.Lstat(publicName)
	if err != nil {
		return mapPublicUploadError(ref.ID, err)
	}
	if !lstatBefore.Mode().IsRegular() {
		return publicUploadUnavailableError(ref.ID)
	}

	// O_NOFOLLOW rejects both external and internal symlinks; O_NONBLOCK prevents
	// hanging if the path is swapped to a FIFO between Lstat and OpenFile.
	pubFile, err := uploadsRoot.OpenFile(publicName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return mapPublicUploadError(ref.ID, err)
	}
	defer func() { _ = pubFile.Close() }()

	expectedPublicPath := filepath.Join(expectedUploadsPath, publicName)
	fInfoBefore, err := verifyOpenRegularFile(pubFile, lstatBefore, ref.SizeBytes, expectedPublicPath)
	if err != nil {
		return mapPublicUploadError(ref.ID, err)
	}

	var wantSum [sha256.Size]byte
	if expectedSum != nil {
		wantSum = *expectedSum
	} else {
		wantSum, err = hashExactWithContext(ctx, privateBlob, ref.SizeBytes)
		if err != nil {
			return err
		}
	}

	pubSum, err := hashExactWithContext(ctx, pubFile, ref.SizeBytes)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return mapPublicUploadError(ref.ID, err)
	}
	if pubSum != wantSum {
		return publicUploadUnavailableError(ref.ID)
	}

	// Re-check directory, file identity, and mtime after reading so swaps or
	// same-size in-place edits during streaming fail closed.
	if err := ctx.Err(); err != nil {
		return err
	}
	sessAfter, err := os.Lstat(canonicalSessionDir)
	if err := verifyDirSame(sessAfter, err, sessInfo, sessionRoot, canonicalSessionDir); err != nil {
		return mapPublicUploadError(ref.ID, err)
	}
	uploadsAfter, err := sessionRoot.Lstat(uploadsSubdir)
	if err := verifyDirSame(uploadsAfter, err, uploadsInfo, uploadsRoot, expectedUploadsPath); err != nil {
		return mapPublicUploadError(ref.ID, err)
	}
	lstatAfter, err := uploadsRoot.Lstat(publicName)
	if err != nil {
		return mapPublicUploadError(ref.ID, err)
	}
	if !lstatAfter.Mode().IsRegular() || !os.SameFile(fInfoBefore, lstatAfter) {
		return publicUploadUnavailableError(ref.ID)
	}
	if _, err := verifyOpenRegularFile(pubFile, fInfoBefore, ref.SizeBytes, expectedPublicPath); err != nil {
		return mapPublicUploadError(ref.ID, err)
	}
	return nil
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

func verifyDirSame(info os.FileInfo, err error, expected os.FileInfo, root *os.Root, expectedPath string) error {
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !os.SameFile(expected, info) {
		return domain.ErrForbidden
	}
	return checkOpenRootPath(root, expectedPath)
}

func verifyOpenRegularFile(f *os.File, expectedInfo os.FileInfo, expectedSize int64, expectedPath string) (os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(expectedInfo, info) ||
		info.Size() != expectedSize || !info.ModTime().Equal(expectedInfo.ModTime()) {
		return nil, domain.ErrForbidden
	}
	if err := verifyOpenDirFilePath(f, expectedPath); err != nil {
		return nil, err
	}
	return info, nil
}

package workspace

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	handoffsSubdir      = "handoffs"
	maxHandoffFileBytes = 512 << 10
)

var _ domain.HandoffFileStorage = (*Inspector)(nil)

func validateHandoffID(id string) error {
	if id == "" || len(id) > 128 || strings.TrimSpace(id) != id {
		return fmt.Errorf("%w: invalid handoff id", domain.ErrBadRequest)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isUpper && !isDigit && c != '-' && c != '_' {
			return fmt.Errorf("%w: handoff id contains invalid character", domain.ErrBadRequest)
		}
	}
	return nil
}

func validateHandoffRelPath(relPath string) (string, error) {
	if relPath == "" || strings.ContainsAny(relPath, "\\\x00") || strings.Contains(relPath, "..") {
		return "", fmt.Errorf("%w: invalid handoff file path", domain.ErrForbidden)
	}
	cleaned := path.Clean(relPath)
	if cleaned != relPath || !strings.HasPrefix(cleaned, handoffsSubdir+"/") {
		return "", fmt.Errorf("%w: handoff file path must reside in handoffs/", domain.ErrForbidden)
	}
	leaf := strings.TrimPrefix(cleaned, handoffsSubdir+"/")
	if leaf == "" || leaf == "." || leaf == ".." || strings.Contains(leaf, "/") {
		return "", fmt.Errorf("%w: handoff file path must be a single leaf name", domain.ErrForbidden)
	}
	return leaf, nil
}

// WriteHandoffFiles atomically writes <sessionDir>/handoffs/<id>-transcript.md and
// <sessionDir>/handoffs/<id>-brief.md with 0700 directory and 0600 file permissions.
func (i *Inspector) WriteHandoffFiles(
	sessionDir, handoffID string,
	briefContent, transcriptContent []byte,
) (briefRelPath, transcriptRelPath string, err error) {
	if strings.TrimSpace(sessionDir) == "" {
		return "", "", fmt.Errorf("%w: session directory is required", domain.ErrBadRequest)
	}
	if err := validateHandoffID(handoffID); err != nil {
		return "", "", err
	}

	parent, err := openVerifiedRoot(sessionDir)
	if err != nil {
		return "", "", fmt.Errorf("open session dir for handoff: %w", err)
	}
	defer func() { _ = parent.Close() }()

	if err := ensureContainedDir(parent, handoffsSubdir, 0o700); err != nil {
		return "", "", fmt.Errorf("ensure handoffs dir: %w", err)
	}
	handoffsDir := filepath.Join(sessionDir, handoffsSubdir)
	handoffsRoot, _, err := openVerifiedSubdir(parent, handoffsSubdir, handoffsDir)
	if err != nil {
		return "", "", fmt.Errorf("open handoffs dir: %w", mapRootError(err))
	}
	defer func() { _ = handoffsRoot.Close() }()

	transcriptName := handoffID + "-transcript.md"
	briefName := handoffID + "-brief.md"
	if err := writeFileAtomic(handoffsRoot, transcriptName, transcriptContent, 0o600); err != nil {
		return "", "", fmt.Errorf("write handoff transcript: %w", err)
	}
	if err := writeFileAtomic(handoffsRoot, briefName, briefContent, 0o600); err != nil {
		return "", "", fmt.Errorf("write handoff brief: %w", err)
	}
	syncDirBestEffort(handoffsDir)
	return handoffsSubdir + "/" + briefName, handoffsSubdir + "/" + transcriptName, nil
}

// ReadHandoffFile reads a regular handoff artifact from <sessionDir>/handoffs/
// without following symlinks or allowing path traversal.
func (i *Inspector) ReadHandoffFile(sessionDir, relPath string) ([]byte, error) {
	if strings.TrimSpace(sessionDir) == "" {
		return nil, fmt.Errorf("%w: session directory is required", domain.ErrBadRequest)
	}
	leaf, err := validateHandoffRelPath(relPath)
	if err != nil {
		return nil, err
	}

	parent, err := openVerifiedRoot(sessionDir)
	if err != nil {
		return nil, fmt.Errorf("open session dir for handoff read: %w", err)
	}
	defer func() { _ = parent.Close() }()

	handoffsDir := filepath.Join(sessionDir, handoffsSubdir)
	handoffsRoot, _, err := openVerifiedSubdir(parent, handoffsSubdir, handoffsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("handoff file %q: %w", relPath, domain.ErrNotFound)
		}
		return nil, fmt.Errorf("open handoffs dir: %w", mapRootError(err))
	}
	defer func() { _ = handoffsRoot.Close() }()

	f, err := handoffsRoot.OpenFile(leaf, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, mapRootError(err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, mapRootError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: handoff artifact must be a regular file", domain.ErrForbidden)
	}
	if info.Size() > maxHandoffFileBytes {
		return nil, fmt.Errorf("%w: handoff artifact exceeds size limit", domain.ErrPayloadTooLarge)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxHandoffFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read handoff file: %w", err)
	}
	if len(data) > maxHandoffFileBytes {
		return nil, fmt.Errorf("%w: handoff artifact exceeds size limit", domain.ErrPayloadTooLarge)
	}
	return data, nil
}

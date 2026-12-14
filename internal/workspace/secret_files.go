package workspace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const secretFilesDirName = "secret-files"

var _ domain.SecretFileStorage = (*Inspector)(nil)

// WithSecretFilesDir overrides the dedicated 0700 directory used for session
// secret files (defaults to <dataDir>/secret-files).
func WithSecretFilesDir(dir string) Option {
	return func(i *Inspector) {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			i.secretFilesDir = trimmed
		}
	}
}

// NewSecretStorageName generates an opaque, unguessable filename inside secret-files/.
func NewSecretStorageName() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate secret filename: %w", err)
	}
	return hex.EncodeToString(raw[:]) + ".secret", nil
}

// SecretFilesDir returns the canonical path of the dedicated owner secret-files
// directory without creating it.
func (i *Inspector) SecretFilesDir() (string, error) {
	if i == nil {
		return "", fmt.Errorf("%w: workspace inspector not configured", domain.ErrForbidden)
	}
	raw := strings.TrimSpace(i.secretFilesDir)
	if raw == "" {
		if strings.TrimSpace(i.dataDir) == "" {
			return "", fmt.Errorf("%w: dataDir is required for secret file storage", domain.ErrForbidden)
		}
		raw = filepath.Join(i.dataDir, secretFilesDirName)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve secret files directory: %w", err)
	}
	return resolveCanonicalPrefix(filepath.Clean(abs)), nil
}

// WriteSecretFile creates one opaque 0600 file directly via O_CREATE|O_EXCL inside
// the verified 0700 secret-files directory, syncs its contents, and syncs the directory.
func (i *Inspector) WriteSecretFile(ctx context.Context, storageName string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateSecretStorageName(storageName); err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("%w: secret value must not be empty", domain.ErrBadRequest)
	}
	if len(data) > domain.MaxSecretFileBytes {
		return fmt.Errorf("%w: secret value exceeds %d bytes", domain.ErrPayloadTooLarge, domain.MaxSecretFileBytes)
	}

	root, dirPath, err := i.ensureSecretFilesRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	f, err := root.OpenFile(storageName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: secret file already exists", domain.ErrConflict)
		}
		return fmt.Errorf("create secret file: %w", mapRootError(err))
	}

	writeOK := false
	defer func() {
		if !writeOK {
			_ = f.Close()
			_ = root.Remove(storageName)
		}
	}()

	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("set secret file mode: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write secret file: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync secret file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close secret file: %w", err)
	}
	writeOK = true

	if dirFile, err := os.Open(dirPath); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}

// VerifySecretFilePath verifies the 0700 directory and regular 0600 file without
// following symlinks, returning the canonical absolute file path for trusted execution.
func (i *Inspector) VerifySecretFilePath(storageName string) (string, error) {
	if err := validateSecretStorageName(storageName); err != nil {
		return "", err
	}
	dirPath, err := i.SecretFilesDir()
	if err != nil {
		return "", err
	}
	root, dirInfo, err := openVerifiedRootWithInfo(dirPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	if dirInfo.Mode().Perm() != 0o700 {
		return "", fmt.Errorf("%w: secret files directory has unsafe permissions %04o", domain.ErrForbidden, dirInfo.Mode().Perm())
	}

	info, err := root.Lstat(storageName)
	if err != nil {
		return "", mapRootError(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: secret file is not a regular file", domain.ErrForbidden)
	}
	if info.Mode().Perm() != 0o600 {
		return "", fmt.Errorf("%w: secret file has unsafe permissions %04o", domain.ErrForbidden, info.Mode().Perm())
	}
	return filepath.Join(dirPath, storageName), nil
}

// RemoveSecretFile unlinks one secret file from the 0700 secret-files directory.
// Removing an already absent file succeeds idempotently.
func (i *Inspector) RemoveSecretFile(storageName string) error {
	if err := validateSecretStorageName(storageName); err != nil {
		return err
	}
	dirPath, err := i.SecretFilesDir()
	if err != nil {
		return err
	}
	root, err := openVerifiedRoot(dirPath)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		return err
	}
	defer func() { _ = root.Close() }()

	if err := root.Remove(storageName); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove secret file: %w", mapRootError(err))
	}
	if dirFile, err := os.Open(dirPath); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}

// ListSecretStorageNames returns the current filenames on disk inside secret-files/
// for startup orphan cleanup. Missing directory returns an empty slice.
func (i *Inspector) ListSecretStorageNames() ([]string, error) {
	dirPath, err := i.SecretFilesDir()
	if err != nil {
		return nil, err
	}
	root, err := openVerifiedRoot(dirPath)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = root.Close() }()

	dirFile, err := root.Open(".")
	if err != nil {
		return nil, mapRootError(err)
	}
	defer func() { _ = dirFile.Close() }()

	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read secret files directory: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if validateSecretStorageName(entry.Name()) == nil {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func (i *Inspector) ensureSecretFilesRoot() (*os.Root, string, error) {
	dirPath, err := i.SecretFilesDir()
	if err != nil {
		return nil, "", err
	}
	parentDir := filepath.Dir(dirPath)
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		return nil, "", fmt.Errorf("create secret files parent directory: %w", err)
	}
	if err := os.Mkdir(dirPath, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, "", fmt.Errorf("create secret files directory: %w", err)
	}
	// Re-resolve canonical path now that the directory exists.
	dirPath, err = i.SecretFilesDir()
	if err != nil {
		return nil, "", err
	}
	root, info, err := openVerifiedRootWithInfo(dirPath)
	if err != nil {
		return nil, "", err
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dirPath, 0o700); err != nil {
			_ = root.Close()
			return nil, "", fmt.Errorf("chmod secret files directory: %w", err)
		}
	}
	return root, dirPath, nil
}

func validateSecretStorageName(name string) error {
	if name == "" || name == "." || name == ".." || strings.TrimSpace(name) != name || len(name) > 128 {
		return fmt.Errorf("%w: invalid secret storage name", domain.ErrBadRequest)
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || strings.ContainsRune(name, '\x00') {
		return fmt.Errorf("%w: invalid secret storage name", domain.ErrBadRequest)
	}
	return nil
}

// secretDirIdentity returns the canonical path of the secret-files directory and,
// if it currently exists on disk, its FileInfo (device+inode identity).
func (i *Inspector) secretDirIdentity() (string, os.FileInfo) {
	if i == nil {
		return "", nil
	}
	dirPath, err := i.SecretFilesDir()
	if err != nil || dirPath == "" {
		return "", nil
	}
	info, err := os.Lstat(dirPath)
	if err != nil {
		return dirPath, nil
	}
	return dirPath, info
}

// isProtectedSecretPath reports whether candidatePath (resolved directly or via
// symlinks/ancestors) refers to or descends into the owner's secret-files directory.
// It checks both canonical path containment and OS device+inode identity (os.SameFile).
func (i *Inspector) isProtectedSecretPath(candidatePath string) bool {
	secretDir, secretInfo := i.secretDirIdentity()
	if secretDir == "" || strings.TrimSpace(candidatePath) == "" {
		return false
	}

	absCandidate, err := filepath.Abs(candidatePath)
	if err != nil {
		return true
	}
	absCandidate = filepath.Clean(absCandidate)
	if isSameOrSubpath(absCandidate, secretDir) {
		return true
	}

	resolved := resolveCanonicalPrefix(absCandidate)
	if isSameOrSubpath(resolved, secretDir) {
		return true
	}

	if secretInfo != nil {
		if pathHasAncestorSameFile(resolved, secretInfo) || pathHasAncestorSameFile(absCandidate, secretInfo) {
			return true
		}
	}
	return false
}

// isProtectedRootRel checks whether relPath inside rootDir resolves into or is
// the owner's secret-files directory.
func (i *Inspector) isProtectedRootRel(rootDir, relPath string) bool {
	if i == nil {
		return false
	}
	if i.isProtectedSecretPath(rootDir) {
		return true
	}
	if relPath == "" || relPath == "." {
		return false
	}
	return i.isProtectedSecretPath(filepath.Join(rootDir, relPath))
}

func isSameOrSubpath(candidate, dir string) bool {
	if candidate == "" || dir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolveCanonicalPrefix evaluates symlinks for the longest existing prefix of p
// (including dangling symlinks) and re-attaches any non-existent trailing components cleanly.
func resolveCanonicalPrefix(p string) string {
	return resolveCanonicalPrefixDepth(p, 0)
}

func resolveCanonicalPrefixDepth(p string, depth int) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	if depth >= 40 {
		return clean
	}
	var tail []string
	cur := clean
	for {
		if target, err := os.Readlink(cur); err == nil {
			if !filepath.IsAbs(target) {
				baseDir := resolveCanonicalPrefixDepth(filepath.Dir(cur), depth+1)
				target = filepath.Join(baseDir, target)
			}
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, target)
			for idx := len(tail) - 1; idx >= 0; idx-- {
				parts = append(parts, tail[idx])
			}
			return resolveCanonicalPrefixDepth(filepath.Join(parts...), depth+1)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, filepath.Clean(resolved))
			for idx := len(tail) - 1; idx >= 0; idx-- {
				parts = append(parts, tail[idx])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func pathHasAncestorSameFile(p string, targetInfo os.FileInfo) bool {
	cur := filepath.Clean(p)
	for {
		if info, err := os.Stat(cur); err == nil && os.SameFile(info, targetInfo) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

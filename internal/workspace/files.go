package workspace

import (
	"context"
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

// ReadAuthorizedFile reads any regular local file accessible to the owning node
// process by absolute path, or resolves relative paths against attached projects
// and sessionDir. Access to the internal secret-files store is always rejected,
// and workspace.json / AGENTS.md are never read back to discover relative roots.
func (i *Inspector) ReadAuthorizedFile(
	ctx context.Context,
	sessionDir string,
	projects []domain.ProjectRef,
	reqPath string,
) (domain.FileContent, error) {
	if err := ctx.Err(); err != nil {
		return domain.FileContent{}, err
	}
	if strings.TrimSpace(reqPath) == "" {
		return domain.FileContent{}, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	if strings.ContainsRune(reqPath, '\x00') {
		return domain.FileContent{}, fmt.Errorf("%w: path contains NUL byte", domain.ErrForbidden)
	}
	if hasTraversalSegment(reqPath) {
		return domain.FileContent{}, fmt.Errorf("%w: path traversal is not allowed", domain.ErrForbidden)
	}

	if filepath.IsAbs(reqPath) {
		cleanReq := filepath.Clean(reqPath)
		return i.readLocalFile(ctx, cleanReq, cleanReq, i.maxFileReadBytes)
	}
	return i.readAuthorizedRel(ctx, sessionDir, projects, reqPath)
}

func (i *Inspector) readAuthorizedRel(
	ctx context.Context,
	sessionDir string,
	projects []domain.ProjectRef,
	reqPath string,
) (domain.FileContent, error) {
	normalized := strings.ReplaceAll(reqPath, "\\", "/")
	cleanRel := path.Clean(normalized)
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." ||
		strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
		return domain.FileContent{}, fmt.Errorf("%w: invalid relative path", domain.ErrForbidden)
	}

	firstSeg, rest, hasSlash := strings.Cut(cleanRel, "/")
	if hasSlash && rest != "" {
		for _, p := range projects {
			if p.Name == "" || p.CanonicalPath == "" || p.Name != firstSeg {
				continue
			}
			res, err := i.readLocalFile(ctx, filepath.Join(p.CanonicalPath, filepath.FromSlash(rest)), cleanRel, i.maxFileReadBytes)
			if err == nil {
				return res, nil
			}
			if !errors.Is(err, domain.ErrNotFound) {
				return domain.FileContent{}, err
			}
			// If a project happens to share a name with a directory inside sessionDir,
			// fall back to sessionDir only on ErrNotFound.
			if strings.TrimSpace(sessionDir) != "" {
				sessionRes, sessionErr := i.readLocalFile(ctx, filepath.Join(sessionDir, filepath.FromSlash(cleanRel)), cleanRel, i.maxFileReadBytes)
				if sessionErr == nil || !errors.Is(sessionErr, domain.ErrNotFound) {
					return sessionRes, sessionErr
				}
			}
			return domain.FileContent{}, err
		}
	}

	if strings.TrimSpace(sessionDir) == "" {
		return domain.FileContent{}, fmt.Errorf("%w: path is outside authorized workspace", domain.ErrForbidden)
	}
	return i.readLocalFile(ctx, filepath.Join(sessionDir, filepath.FromSlash(cleanRel)), cleanRel, i.maxFileReadBytes)
}

func hasTraversalSegment(p string) bool {
	normalized := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func (i *Inspector) readLocalFile(
	ctx context.Context,
	absPath, displayPath string,
	maxBytes int64,
) (domain.FileContent, error) {
	if err := ctx.Err(); err != nil {
		return domain.FileContent{}, err
	}
	if strings.TrimSpace(absPath) == "" || !filepath.IsAbs(absPath) {
		return domain.FileContent{}, fmt.Errorf("%w: path must be absolute", domain.ErrForbidden)
	}
	cleanPath := filepath.Clean(absPath)
	if i.isProtectedSecretPath(cleanPath) {
		return domain.FileContent{}, fmt.Errorf("%w: path is inside protected secret storage", domain.ErrForbidden)
	}

	resolved, err := filepath.EvalSymlinks(cleanPath)
	if err != nil {
		return domain.FileContent{}, mapRootError(err)
	}
	resolved = filepath.Clean(resolved)
	if i.isProtectedSecretPath(resolved) {
		return domain.FileContent{}, fmt.Errorf("%w: path is inside protected secret storage", domain.ErrForbidden)
	}

	lstatInfo, err := os.Lstat(resolved)
	if err != nil {
		return domain.FileContent{}, mapRootError(err)
	}
	if lstatInfo.IsDir() {
		return domain.FileContent{}, fmt.Errorf("%w: path is a directory", domain.ErrBadRequest)
	}
	if !lstatInfo.Mode().IsRegular() {
		return domain.FileContent{}, fmt.Errorf("%w: only regular files can be read", domain.ErrForbidden)
	}

	parentDir := filepath.Dir(resolved)
	baseName := filepath.Base(resolved)
	if resolved == parentDir || baseName == "" || baseName == "." || baseName == string(filepath.Separator) {
		return domain.FileContent{}, fmt.Errorf("%w: path is a directory", domain.ErrBadRequest)
	}

	root, err := openVerifiedRoot(parentDir)
	if err != nil {
		return domain.FileContent{}, err
	}
	defer func() { _ = root.Close() }()

	f, err := root.OpenFile(baseName, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return domain.FileContent{}, mapRootError(err)
	}
	defer func() { _ = f.Close() }()

	if i.isProtectedRootRel(parentDir, baseName) || i.isProtectedSecretPath(cleanPath) {
		return domain.FileContent{}, fmt.Errorf("%w: path is inside protected secret storage", domain.ErrForbidden)
	}

	info, err := f.Stat()
	if err != nil {
		return domain.FileContent{}, mapRootError(err)
	}
	if info.IsDir() {
		return domain.FileContent{}, fmt.Errorf("%w: path is a directory", domain.ErrBadRequest)
	}
	if !info.Mode().IsRegular() {
		return domain.FileContent{}, fmt.Errorf("%w: only regular files can be read", domain.ErrForbidden)
	}

	data, truncated, err := readBoundedWithContext(ctx, f, maxBytes)
	if err != nil {
		return domain.FileContent{}, err
	}

	if isBinarySample(data, binarySniffLimit, truncated) {
		return domain.FileContent{
			Path:      displayPath,
			SizeBytes: info.Size(),
			Binary:    true,
			Truncated: false,
			Content:   "",
		}, nil
	}

	if truncated {
		data = trimIncompleteTrailingUTF8(data)
	}

	return domain.FileContent{
		Path:      displayPath,
		SizeBytes: info.Size(),
		Binary:    false,
		Truncated: truncated,
		Content:   string(data),
	}, nil
}

func readBoundedWithContext(ctx context.Context, r io.Reader, limit int64) ([]byte, bool, error) {
	buf := make([]byte, 0, min(limit+1, 64<<10))
	chunk := make([]byte, 32<<10)
	maxRead := limit + 1

	for int64(len(buf)) < maxRead {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		remaining := maxRead - int64(len(buf))
		readSlice := chunk
		if int64(len(readSlice)) > remaining {
			readSlice = chunk[:remaining]
		}
		n, err := r.Read(readSlice)
		if n > 0 {
			buf = append(buf, readSlice[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, false, err
		}
	}

	if int64(len(buf)) > limit {
		return buf[:limit], true, nil
	}
	return buf, false, nil
}

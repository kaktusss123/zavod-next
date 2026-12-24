package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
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

// ResolveRelativeFile resolves a session-relative file path against existing
// regular files across attached projects and sessionDir. Protected secret
// storage paths and non-regular files (directories, FIFOs, sockets) are never
// returned. When multiple roots map to the exact same full path, the narrowest
// root (longest canonical path) wins.
func (i *Inspector) ResolveRelativeFile(
	ctx context.Context,
	sessionDir string,
	projects []domain.ProjectRef,
	reqPath string,
) (domain.ResolveSessionFileResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.ResolveSessionFileResult{}, err
	}
	if strings.TrimSpace(reqPath) == "" {
		return domain.ResolveSessionFileResult{}, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	if strings.ContainsRune(reqPath, '\x00') {
		return domain.ResolveSessionFileResult{}, fmt.Errorf("%w: path contains NUL byte", domain.ErrForbidden)
	}
	normalized := strings.ReplaceAll(reqPath, "\\", "/")
	if filepath.IsAbs(reqPath) || strings.HasPrefix(normalized, "/") {
		return domain.ResolveSessionFileResult{}, fmt.Errorf("%w: relative path is required", domain.ErrBadRequest)
	}
	if hasTraversalSegment(reqPath) {
		return domain.ResolveSessionFileResult{}, fmt.Errorf("%w: path traversal is not allowed", domain.ErrForbidden)
	}
	cleanRel := path.Clean(normalized)
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." ||
		strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
		return domain.ResolveSessionFileResult{}, fmt.Errorf("%w: invalid relative path", domain.ErrForbidden)
	}

	raw := make([]domain.ResolvedFileCandidate, 0, len(projects)+2)
	addIfExists := func(rootKind domain.ResolvedFileRootKind, proj domain.ProjectRef, rootDir, rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		cleanRoot := filepath.Clean(strings.TrimSpace(rootDir))
		if cleanRoot == "" || !filepath.IsAbs(cleanRoot) {
			return nil
		}
		fullPath := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(rel)))
		if !i.isExistingReadableRegularFile(fullPath) {
			return nil
		}
		raw = append(raw, domain.ResolvedFileCandidate{
			RootKind:      rootKind,
			ProjectName:   proj.Name,
			BindingID:     proj.BindingID,
			CanonicalPath: cleanRoot,
			FullPath:      fullPath,
			RelativePath:  rel,
		})
		return nil
	}

	firstSeg, rest, hasSlash := strings.Cut(cleanRel, "/")
	if hasSlash && rest != "" {
		for _, p := range projects {
			if p.Name == "" || p.CanonicalPath == "" || p.Name != firstSeg {
				continue
			}
			if err := addIfExists(domain.ResolvedFileRootProject, p, p.CanonicalPath, rest); err != nil {
				return domain.ResolveSessionFileResult{}, err
			}
		}
	}

	for _, p := range projects {
		if p.CanonicalPath == "" {
			continue
		}
		if err := addIfExists(domain.ResolvedFileRootProject, p, p.CanonicalPath, cleanRel); err != nil {
			return domain.ResolveSessionFileResult{}, err
		}
	}

	if strings.TrimSpace(sessionDir) != "" {
		if err := addIfExists(domain.ResolvedFileRootSession, domain.ProjectRef{}, sessionDir, cleanRel); err != nil {
			return domain.ResolveSessionFileResult{}, err
		}
	}

	candidates := make([]domain.ResolvedFileCandidate, 0, len(raw))
	byFullPath := make(map[string]int, len(raw))
	for _, cand := range raw {
		if idx, exists := byFullPath[cand.FullPath]; exists {
			if len(cand.CanonicalPath) > len(candidates[idx].CanonicalPath) {
				candidates[idx] = cand
			}
			continue
		}
		byFullPath[cand.FullPath] = len(candidates)
		candidates = append(candidates, cand)
	}

	return domain.ResolveSessionFileResult{
		Path:       cleanRel,
		Candidates: candidates,
	}, nil
}

func (i *Inspector) isExistingReadableRegularFile(absPath string) bool {
	cleanPath := filepath.Clean(absPath)
	if !filepath.IsAbs(cleanPath) || i.isProtectedSecretPath(cleanPath) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(cleanPath)
	if err != nil {
		return false
	}
	resolved = filepath.Clean(resolved)
	if i.isProtectedSecretPath(resolved) {
		return false
	}
	lstatInfo, err := os.Lstat(resolved)
	if err != nil || lstatInfo.IsDir() || !lstatInfo.Mode().IsRegular() {
		return false
	}
	parentDir := filepath.Dir(resolved)
	baseName := filepath.Base(resolved)
	if resolved == parentDir || baseName == "" || baseName == "." || baseName == string(filepath.Separator) {
		return false
	}
	if i.isProtectedRootRel(parentDir, baseName) {
		return false
	}
	return true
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

// OpenAuthorizedFile opens an authorized local file for unlimited streaming reads,
// enforcing the exact same containment, symlink resolution, regular-file, and
// secret-storage protections as ReadAuthorizedFile.
func (i *Inspector) OpenAuthorizedFile(
	ctx context.Context,
	sessionDir string,
	projects []domain.ProjectRef,
	reqPath string,
) (domain.FileStream, error) {
	if err := ctx.Err(); err != nil {
		return domain.FileStream{}, err
	}
	if strings.TrimSpace(reqPath) == "" {
		return domain.FileStream{}, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	if strings.ContainsRune(reqPath, '\x00') {
		return domain.FileStream{}, fmt.Errorf("%w: path contains NUL byte", domain.ErrForbidden)
	}
	if hasTraversalSegment(reqPath) {
		return domain.FileStream{}, fmt.Errorf("%w: path traversal is not allowed", domain.ErrForbidden)
	}

	if filepath.IsAbs(reqPath) {
		cleanReq := filepath.Clean(reqPath)
		return i.openLocalFileStream(ctx, cleanReq, cleanReq)
	}
	return i.openAuthorizedRelStream(ctx, sessionDir, projects, reqPath)
}

func (i *Inspector) openAuthorizedRelStream(
	ctx context.Context,
	sessionDir string,
	projects []domain.ProjectRef,
	reqPath string,
) (domain.FileStream, error) {
	normalized := strings.ReplaceAll(reqPath, "\\", "/")
	cleanRel := path.Clean(normalized)
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." ||
		strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
		return domain.FileStream{}, fmt.Errorf("%w: invalid relative path", domain.ErrForbidden)
	}

	firstSeg, rest, hasSlash := strings.Cut(cleanRel, "/")
	if hasSlash && rest != "" {
		for _, p := range projects {
			if p.Name == "" || p.CanonicalPath == "" || p.Name != firstSeg {
				continue
			}
			res, err := i.openLocalFileStream(ctx, filepath.Join(p.CanonicalPath, filepath.FromSlash(rest)), cleanRel)
			if err == nil {
				return res, nil
			}
			if !errors.Is(err, domain.ErrNotFound) {
				return domain.FileStream{}, err
			}
			if strings.TrimSpace(sessionDir) != "" {
				sessionRes, sessionErr := i.openLocalFileStream(ctx, filepath.Join(sessionDir, filepath.FromSlash(cleanRel)), cleanRel)
				if sessionErr == nil || !errors.Is(sessionErr, domain.ErrNotFound) {
					return sessionRes, sessionErr
				}
			}
			return domain.FileStream{}, err
		}
	}

	if strings.TrimSpace(sessionDir) == "" {
		return domain.FileStream{}, fmt.Errorf("%w: path is outside authorized workspace", domain.ErrForbidden)
	}
	return i.openLocalFileStream(ctx, filepath.Join(sessionDir, filepath.FromSlash(cleanRel)), cleanRel)
}

func (i *Inspector) openLocalFileStream(
	ctx context.Context,
	absPath, displayPath string,
) (domain.FileStream, error) {
	if err := ctx.Err(); err != nil {
		return domain.FileStream{}, err
	}
	if strings.TrimSpace(absPath) == "" || !filepath.IsAbs(absPath) {
		return domain.FileStream{}, fmt.Errorf("%w: path must be absolute", domain.ErrForbidden)
	}
	cleanPath := filepath.Clean(absPath)
	if i.isProtectedSecretPath(cleanPath) {
		return domain.FileStream{}, fmt.Errorf("%w: path is inside protected secret storage", domain.ErrForbidden)
	}

	resolved, err := filepath.EvalSymlinks(cleanPath)
	if err != nil {
		return domain.FileStream{}, mapRootError(err)
	}
	resolved = filepath.Clean(resolved)
	if i.isProtectedSecretPath(resolved) {
		return domain.FileStream{}, fmt.Errorf("%w: path is inside protected secret storage", domain.ErrForbidden)
	}

	lstatInfo, err := os.Lstat(resolved)
	if err != nil {
		return domain.FileStream{}, mapRootError(err)
	}
	if lstatInfo.IsDir() {
		return domain.FileStream{}, fmt.Errorf("%w: path is a directory", domain.ErrBadRequest)
	}
	if !lstatInfo.Mode().IsRegular() {
		return domain.FileStream{}, fmt.Errorf("%w: only regular files can be read", domain.ErrForbidden)
	}

	parentDir := filepath.Dir(resolved)
	baseName := filepath.Base(resolved)
	if resolved == parentDir || baseName == "" || baseName == "." || baseName == string(filepath.Separator) {
		return domain.FileStream{}, fmt.Errorf("%w: path is a directory", domain.ErrBadRequest)
	}

	root, err := openVerifiedRoot(parentDir)
	if err != nil {
		return domain.FileStream{}, err
	}

	f, err := root.OpenFile(baseName, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		_ = root.Close()
		return domain.FileStream{}, mapRootError(err)
	}

	if i.isProtectedRootRel(parentDir, baseName) || i.isProtectedSecretPath(cleanPath) {
		_ = f.Close()
		_ = root.Close()
		return domain.FileStream{}, fmt.Errorf("%w: path is inside protected secret storage", domain.ErrForbidden)
	}

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		_ = root.Close()
		return domain.FileStream{}, mapRootError(err)
	}
	if info.IsDir() {
		_ = f.Close()
		_ = root.Close()
		return domain.FileStream{}, fmt.Errorf("%w: path is a directory", domain.ErrBadRequest)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		_ = root.Close()
		return domain.FileStream{}, fmt.Errorf("%w: only regular files can be read", domain.ErrForbidden)
	}

	head := make([]byte, 512)
	n, readErr := io.ReadFull(f, head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		_ = f.Close()
		_ = root.Close()
		return domain.FileStream{}, readErr
	}
	head = head[:n]

	name := filepath.Base(cleanPath)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = baseName
	}

	return domain.FileStream{
		Name:      name,
		Path:      displayPath,
		MimeType:  detectStreamMimeType(name, head),
		SizeBytes: info.Size(),
		Reader: &multiCloserReader{
			reader: io.MultiReader(bytes.NewReader(head), f),
			closeFn: func() error {
				return errors.Join(f.Close(), root.Close())
			},
		},
	}, nil
}

type multiCloserReader struct {
	reader  io.Reader
	closeFn func() error
	once    sync.Once
	err     error
}

func (r *multiCloserReader) Read(p []byte) (int, error) {
	return r.reader.Read(p)
}

func (r *multiCloserReader) Close() error {
	r.once.Do(func() {
		if r.closeFn != nil {
			r.err = r.closeFn()
		}
	})
	return r.err
}

func detectStreamMimeType(filename string, head []byte) string {
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".avif":
		if len(head) >= 12 && string(head[4:8]) == "ftyp" {
			return "image/avif"
		}
	}
	if len(head) > 0 {
		sniffed := http.DetectContentType(head)
		mediaType, _, err := mime.ParseMediaType(sniffed)
		if err == nil {
			mediaType = strings.ToLower(strings.TrimSpace(mediaType))
			if strings.HasPrefix(mediaType, "image/") {
				return mediaType
			}
		}
		if sniffed != "application/octet-stream" {
			if extType := mime.TypeByExtension(ext); extType != "" && !strings.HasPrefix(strings.ToLower(extType), "image/") {
				return extType
			}
			return sniffed
		}
	}
	if extType := mime.TypeByExtension(ext); extType != "" && !strings.HasPrefix(strings.ToLower(extType), "image/") {
		return extType
	}
	return "application/octet-stream"
}

package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const maxVisualizationBytes = 1 << 20

var visualizationID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func pageID(html string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(html)))
}

func validPage(html string) bool {
	return len(html) <= maxVisualizationBytes && utf8.ValidString(html) && !strings.ContainsRune(html, 0) && strings.TrimSpace(html) != ""
}

func visualizationSubdir(parent *os.Root, dir string, create bool) (*os.Root, error) {
	const name = "visualizations"
	if create {
		if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, mapRootError(err)
		}
	}
	root, _, err := openVerifiedSubdir(parent, name, filepath.Join(dir, name))
	return root, mapRootError(err)
}

func visualizationRoot(dir string, create bool) (*os.Root, error) {
	parent, err := openVerifiedRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	return visualizationSubdir(parent, dir, create)
}

func publishVisualizationInRoot(parent *os.Root, sessionDir, html string) (string, error) {
	if !validPage(html) {
		return "", domain.ErrBadRequest
	}
	root, err := visualizationSubdir(parent, sessionDir, true)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	id := pageID(html)
	if err := writeFileAtomic(root, id+".html", []byte(html), 0600); err != nil {
		return "", err
	}
	return "zavod-viz:" + id, nil
}

// PublishVisualization returns a content address scoped to the current session.
// A retry writes identical bytes; an edit always gets a different address.
func PublishVisualization(sessionDir, html string) (string, error) {
	if !validPage(html) {
		return "", domain.ErrBadRequest
	}
	parent, err := openVerifiedRoot(sessionDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = parent.Close() }()
	return publishVisualizationInRoot(parent, sessionDir, html)
}

func resolveVisualizationSourcePath(sessionDir, reqPath string) ([]string, error) {
	if strings.TrimSpace(reqPath) == "" {
		return nil, domain.ErrBadRequest
	}
	if strings.ContainsRune(reqPath, 0) || strings.ContainsRune(reqPath, '\\') || hasTraversalSegment(reqPath) {
		return nil, domain.ErrForbidden
	}

	var rel string
	if filepath.IsAbs(reqPath) {
		var err error
		rel, err = filepath.Rel(filepath.Clean(sessionDir), filepath.Clean(reqPath))
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			return nil, domain.ErrForbidden
		}
		rel = filepath.ToSlash(rel)
	} else {
		cleanRel := path.Clean(reqPath)
		if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "/") || !filepath.IsLocal(filepath.FromSlash(cleanRel)) {
			return nil, domain.ErrForbidden
		}
		rel = cleanRel
	}

	segs := strings.Split(rel, "/")
	if len(segs) == 0 {
		return nil, domain.ErrForbidden
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return nil, domain.ErrForbidden
		}
	}
	if strings.EqualFold(segs[0], uploadsSubdir) {
		return nil, domain.ErrForbidden
	}
	if strings.HasSuffix(reqPath, "/") || strings.HasSuffix(reqPath, string(filepath.Separator)) {
		return nil, domain.ErrBadRequest
	}
	ext := strings.ToLower(path.Ext(segs[len(segs)-1]))
	if ext != ".html" && ext != ".htm" {
		return nil, domain.ErrBadRequest
	}
	return segs, nil
}

func readVisualizationSource(ctx context.Context, root *os.Root, name string) (string, error) {
	lstatInfo, err := root.Lstat(name)
	if err != nil {
		return "", mapRootError(err)
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 || !lstatInfo.Mode().IsRegular() {
		return "", domain.ErrForbidden
	}
	if lstatInfo.Size() > maxVisualizationBytes {
		return "", domain.ErrBadRequest
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", mapRootError(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", mapRootError(err)
	}
	if !info.Mode().IsRegular() || !os.SameFile(lstatInfo, info) {
		return "", domain.ErrForbidden
	}
	if info.Size() > maxVisualizationBytes {
		return "", domain.ErrBadRequest
	}
	data, truncated, err := readBoundedWithContext(ctx, f, maxVisualizationBytes)
	if err != nil {
		return "", err
	}
	html := string(data)
	if truncated || !validPage(html) {
		return "", domain.ErrBadRequest
	}
	return html, nil
}

// PublishVisualizationFile reads a regular .html/.htm file inside sessionDir
// (outside uploads/, without following symlinks) and publishes a content-addressed
// snapshot scoped to the current session.
func PublishVisualizationFile(ctx context.Context, sessionDir, reqPath string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	parent, err := openVerifiedRoot(sessionDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = parent.Close() }()

	segs, err := resolveVisualizationSourcePath(sessionDir, reqPath)
	if err != nil {
		return "", err
	}

	cur := parent
	curPath := filepath.Clean(sessionDir)
	for _, seg := range segs[:len(segs)-1] {
		nextPath := filepath.Join(curPath, seg)
		next, _, err := openVerifiedSubdir(cur, seg, nextPath)
		if err != nil {
			if cur != parent {
				_ = cur.Close()
			}
			return "", mapRootError(err)
		}
		if cur != parent {
			_ = cur.Close()
		}
		cur = next
		curPath = nextPath
	}
	if cur != parent {
		defer func() { _ = cur.Close() }()
	}

	html, err := readVisualizationSource(ctx, cur, segs[len(segs)-1])
	if err != nil {
		return "", err
	}
	return publishVisualizationInRoot(parent, sessionDir, html)
}

func readPage(ctx context.Context, root *os.Root, name string) (string, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", mapRootError(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > maxVisualizationBytes {
		return "", domain.ErrForbidden
	}
	data, truncated, err := readBoundedWithContext(ctx, f, maxVisualizationBytes)
	if err != nil {
		return "", err
	}
	html := string(data)
	if truncated || !validPage(html) {
		return "", domain.ErrForbidden
	}
	return html, nil
}

var codexPage = regexp.MustCompile(`^codex/([a-zA-Z0-9_-]{1,128})/([a-zA-Z0-9_-]{1,128}\.html)$`)

// A legacy Codex message carries a path, not a snapshot. Resolve only its leaf
// in the owning native thread and pin the first complete copy for future reads.
func (i *Inspector) importCodexPage(ctx context.Context, root *os.Root, thread, file, alias string) (string, error) {
	cached, err := readPage(ctx, root, alias)
	if !errors.Is(err, domain.ErrNotFound) {
		return cached, err
	}
	home := i.resolveHomeDir()
	if home == "" {
		return "", domain.ErrNotFound
	}
	source, err := openVerifiedRoot(filepath.Join(home, ".codex", "visualizations", thread))
	if err != nil {
		return "", err
	}
	defer func() { _ = source.Close() }()
	html, err := readPage(ctx, source, file)
	if err != nil {
		return "", err
	}
	name := pageID(html) + ".html"
	if err := writeFileAtomic(root, name, []byte(html), 0600); err != nil {
		return "", err
	}
	// Concurrent first reads must agree even if the original changes between them.
	if err := root.Link(name, alias); err != nil && !errors.Is(err, os.ErrExist) {
		return "", mapRootError(err)
	}
	return readPage(ctx, root, alias)
}

func (i *Inspector) ReadVisualization(ctx context.Context, sess domain.Session, key string) (domain.FileContent, error) {
	return i.ReadVisualizationWithAuthorizedThread(ctx, sess, key, nil)
}

func (i *Inspector) ReadVisualizationWithAuthorizedThread(
	ctx context.Context,
	sess domain.Session,
	key string,
	allowCodexThread func(threadID string) (bool, error),
) (domain.FileContent, error) {
	id, ok := strings.CutPrefix(key, "zavod-viz:")
	native := codexPage.FindStringSubmatch(id)
	if !ok || (!visualizationID.MatchString(id) && native == nil) {
		return domain.FileContent{}, domain.ErrForbidden
	}
	if native != nil {
		authorized := sess.Harness == "codex" && sess.NativeSessionID == native[1]
		if !authorized && allowCodexThread != nil {
			var err error
			authorized, err = allowCodexThread(native[1])
			if err != nil {
				return domain.FileContent{}, err
			}
		}
		if !authorized {
			return domain.FileContent{}, domain.ErrForbidden
		}
	}
	root, err := visualizationRoot(sess.WorkspaceDir, native != nil)
	if err != nil {
		return domain.FileContent{}, err
	}
	defer func() { _ = root.Close() }()
	var html string
	if native != nil {
		html, err = i.importCodexPage(ctx, root, native[1], native[2], "codex-"+pageID(id)+".html")
	} else {
		html, err = readPage(ctx, root, id+".html")
		if err == nil && pageID(html) != id {
			return domain.FileContent{}, domain.ErrForbidden
		}
	}
	if err != nil {
		return domain.FileContent{}, err
	}
	return domain.FileContent{Path: key, SizeBytes: int64(len(html)), Content: html}, nil
}

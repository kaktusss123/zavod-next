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
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	sessionsSubdir   = "sessions"
	uploadsSubdir    = "uploads"
	manifestJSONName = "workspace.json"
	manifestMDName   = "AGENTS.md"
	maxSafeNameBytes = 100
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

// SaveUpload saves an uploaded attachment inside <sessionDir>/uploads/ using filename
// sanitization, os.OpenRoot containment, and a strict byte limit.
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

	safeName := sanitizeUploadFilename(filename)
	attachmentID := uuid.NewString()
	storedName := attachmentID + "-" + safeName

	sessionRoot, err := openVerifiedRoot(sessionDir)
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

	dst, err := uploadsRoot.OpenFile(storedName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("create upload file: %w", mapRootError(err))
	}

	committed := false
	defer func() {
		if !committed {
			_ = dst.Close()
			_ = uploadsRoot.Remove(storedName)
		}
	}()

	sizeBytes, sniffHead, err := copyBoundedWithContext(ctx, dst, content, i.maxUploadBytes)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	if err := dst.Sync(); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("sync upload file: %w", err)
	}
	if err := dst.Close(); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("close upload file: %w", err)
	}
	committed = true

	resolvedMime := resolveUploadMimeType(mimeType, sniffHead)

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
		_ = uploadsRoot.Remove(storedName)
		return domain.AttachmentRef{}, fmt.Errorf("marshal upload metadata: %w", err)
	}
	metaBytes = append(metaBytes, '\n')

	metaName := attachmentID + ".meta.json"
	if err := writeFileAtomic(uploadsRoot, metaName, metaBytes, 0o600); err != nil {
		_ = uploadsRoot.Remove(storedName)
		return domain.AttachmentRef{}, fmt.Errorf("write upload metadata: %w", err)
	}
	syncDirBestEffort(filepath.Join(sessionDir, uploadsSubdir))

	return att, nil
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

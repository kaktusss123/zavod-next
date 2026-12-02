package workspace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestEnsureSessionDir(t *testing.T) {
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-123_abc")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	info, err := os.Stat(sessionDir)
	if err != nil {
		t.Fatalf("stat sessionDir: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("sessionDir is not a directory")
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("sessionDir perm = %o, want 0700", got)
	}

	uploadsDir := filepath.Join(sessionDir, "uploads")
	upInfo, err := os.Stat(uploadsDir)
	if err != nil {
		t.Fatalf("stat uploadsDir: %v", err)
	}
	if !upInfo.IsDir() || upInfo.Mode().Perm() != 0o700 {
		t.Fatalf("uploadsDir dir=%v perm=%o, want dir with 0700", upInfo.IsDir(), upInfo.Mode().Perm())
	}

	// Idempotent second call returns identical canonical path.
	sessionDir2, err := ins.EnsureSessionDir("sess-123_abc")
	if err != nil {
		t.Fatalf("second EnsureSessionDir: %v", err)
	}
	if sessionDir2 != sessionDir {
		t.Fatalf("canonical path mismatch: %q vs %q", sessionDir2, sessionDir)
	}

	// Invalid / traversal session IDs are rejected.
	invalidIDs := []string{
		"",
		" ",
		".",
		"..",
		"../escape",
		"a/b",
		`a\b`,
		"sess..1",
		"bad\x00id",
		"has space",
	}
	for _, id := range invalidIDs {
		if _, err := ins.EnsureSessionDir(id); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("EnsureSessionDir(%q) error = %v, want ErrBadRequest", id, err)
		}
	}
}

func TestSyncAgentManifestAtomicAndOneWay(t *testing.T) {
	fixedTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	ins := workspace.New(dataDir, workspace.WithClock(func() time.Time { return fixedTime }))

	sessionDir, err := ins.EnsureSessionDir("sess-manifest")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	// Plant a symlink at workspace.json pointing to an outside file to ensure atomic rename
	// replaces the symlink itself rather than overwriting the external target.
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "victim.txt")
	if err := os.WriteFile(outsideFile, []byte("untouched"), 0o600); err != nil {
		t.Fatalf("write outsideFile: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(sessionDir, "workspace.json")); err != nil {
		t.Fatalf("symlink workspace.json: %v", err)
	}

	projects := []domain.ProjectRef{
		{
			Name:            "repo-alpha",
			CanonicalPath:   "/tmp/repo-alpha",
			Kind:            domain.ProjectKindWorktree,
			AgentKitTaskRef: "TASK-42",
			AddedAt:         fixedTime,
		},
	}

	if err := ins.SyncAgentManifest(sessionDir, projects); err != nil {
		t.Fatalf("SyncAgentManifest: %v", err)
	}

	// External victim file must remain completely untouched.
	victimData, err := os.ReadFile(outsideFile)
	if err != nil {
		t.Fatalf("read victim: %v", err)
	}
	if string(victimData) != "untouched" {
		t.Fatalf("external symlink target was modified: %q", string(victimData))
	}

	// workspace.json is now a regular file containing only the passed projects.
	wsPath := filepath.Join(sessionDir, "workspace.json")
	wsInfo, err := os.Lstat(wsPath)
	if err != nil {
		t.Fatalf("lstat workspace.json: %v", err)
	}
	if wsInfo.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("workspace.json is still a symlink after atomic rename")
	}

	rawJSON, err := os.ReadFile(wsPath)
	if err != nil {
		t.Fatalf("read workspace.json: %v", err)
	}
	var parsed struct {
		Version       int    `json:"version"`
		ReadOnly      bool   `json:"readOnly"`
		SourceOfTruth string `json:"sourceOfTruth"`
		Projects      []struct {
			Name            string `json:"name"`
			CanonicalPath   string `json:"canonicalPath"`
			Kind            string `json:"kind"`
			AgentKitTaskRef string `json:"agentKitTaskRef"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(rawJSON, &parsed); err != nil {
		t.Fatalf("unmarshal workspace.json: %v", err)
	}
	if !parsed.ReadOnly || len(parsed.Projects) != 1 || parsed.Projects[0].Name != "repo-alpha" || parsed.Projects[0].AgentKitTaskRef != "TASK-42" {
		t.Fatalf("unexpected workspace.json contents: %+v", parsed)
	}

	agentsMD, err := os.ReadFile(filepath.Join(sessionDir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	if !strings.Contains(string(agentsMD), "repo-alpha") || !strings.Contains(string(agentsMD), "TASK-42") {
		t.Fatalf("AGENTS.md missing project info:\n%s", string(agentsMD))
	}

	// Re-sync with empty list overwrites one-way without reading back previous projects.
	if err := ins.SyncAgentManifest(sessionDir, nil); err != nil {
		t.Fatalf("SyncAgentManifest empty: %v", err)
	}
	rawJSON2, err := os.ReadFile(wsPath)
	if err != nil {
		t.Fatalf("read workspace.json 2: %v", err)
	}
	if strings.Contains(string(rawJSON2), "repo-alpha") {
		t.Fatalf("expected one-way overwrite to clear previous projects, got:\n%s", string(rawJSON2))
	}

	// Ensure no leftover .tmp files exist in sessionDir.
	entries, err := os.ReadDir(sessionDir)
	if err != nil {
		t.Fatalf("readdir sessionDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("leftover temp file in sessionDir: %s", e.Name())
		}
	}
}

func TestSaveUploadSuccessTraversalAndLimit(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	const maxUpload = 1024
	ins := workspace.New(dataDir, workspace.WithMaxUploadBytes(maxUpload))

	sessionDir, err := ins.EnsureSessionDir("sess-upload")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	// 1. Happy path.
	payload := []byte("hello attachment content")
	att, err := ins.SaveUpload(ctx, sessionDir, "report.txt", "text/plain", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("SaveUpload: %v", err)
	}
	if att.ID == "" || att.Name != "report.txt" || att.MimeType != "text/plain" || att.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected AttachmentRef: %+v", att)
	}
	if !strings.HasPrefix(att.RelativePath, "uploads/") || strings.Contains(att.RelativePath, "..") {
		t.Fatalf("unexpected RelativePath: %q", att.RelativePath)
	}

	// Uploaded file can be read back via ReadAuthorizedFile.
	fc, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, att.RelativePath)
	if err != nil {
		t.Fatalf("ReadAuthorizedFile uploaded file: %v", err)
	}
	if fc.Content != string(payload) {
		t.Fatalf("uploaded content = %q, want %q", fc.Content, string(payload))
	}

	// 2. Path traversal in filename is neutralized and stays strictly inside uploads/.
	traversalNames := []string{
		"../../etc/passwd",
		"../outside.txt",
		`..\..\windows\system32\evil.dll`,
		"..",
		"/.hidden/../../secret.env",
	}
	for _, badName := range traversalNames {
		ref, err := ins.SaveUpload(ctx, sessionDir, badName, "", strings.NewReader("safe-bytes"))
		if err != nil {
			t.Fatalf("SaveUpload(%q): %v", badName, err)
		}
		if !strings.HasPrefix(ref.RelativePath, "uploads/") || strings.Contains(ref.RelativePath, "..") {
			t.Fatalf("traversal leaked into RelativePath for %q: %q", badName, ref.RelativePath)
		}
		if strings.ContainsAny(ref.Name, `/\`) || strings.Contains(ref.Name, "..") {
			t.Fatalf("unsafe AttachmentRef.Name for %q: %q", badName, ref.Name)
		}
		storedAbs := filepath.Join(sessionDir, filepath.FromSlash(ref.RelativePath))
		if filepath.Dir(storedAbs) != filepath.Join(sessionDir, "uploads") {
			t.Fatalf("file stored outside uploads dir: %q", storedAbs)
		}
		if _, err := os.Stat(storedAbs); err != nil {
			t.Fatalf("stored file missing: %v", err)
		}
	}

	// Verify nothing was written to parent directories.
	if _, err := os.Stat(filepath.Join(sessionDir, "outside.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("traversal wrote outside uploads dir")
	}

	// 3. Exceeding maxUploadBytes returns domain.ErrPayloadTooLarge and cleans up partial file.
	beforeEntries, err := os.ReadDir(filepath.Join(sessionDir, "uploads"))
	if err != nil {
		t.Fatalf("readdir uploads: %v", err)
	}
	oversized := bytes.Repeat([]byte("A"), maxUpload+1)
	if _, err := ins.SaveUpload(ctx, sessionDir, "huge.bin", "application/octet-stream", bytes.NewReader(oversized)); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized SaveUpload error = %v, want ErrPayloadTooLarge", err)
	}
	afterEntries, err := os.ReadDir(filepath.Join(sessionDir, "uploads"))
	if err != nil {
		t.Fatalf("readdir uploads after limit error: %v", err)
	}
	if len(afterEntries) != len(beforeEntries) {
		t.Fatalf("oversized upload left partial file behind: before=%d after=%d", len(beforeEntries), len(afterEntries))
	}

	// 4. Replacing uploads/ with a symlink pointing outside is rejected by os.OpenRoot.
	outsideDir := t.TempDir()
	evilSessionDir, err := ins.EnsureSessionDir("sess-symlink-uploads")
	if err != nil {
		t.Fatalf("EnsureSessionDir evil: %v", err)
	}
	uploadsPath := filepath.Join(evilSessionDir, "uploads")
	if err := os.RemoveAll(uploadsPath); err != nil {
		t.Fatalf("remove uploads: %v", err)
	}
	if err := os.Symlink(outsideDir, uploadsPath); err != nil {
		t.Fatalf("symlink uploads: %v", err)
	}
	if _, err := ins.SaveUpload(ctx, evilSessionDir, "pwn.txt", "text/plain", strings.NewReader("nope")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("SaveUpload with symlinked uploads error = %v, want ErrForbidden", err)
	}
	outsideEntries, err := os.ReadDir(outsideDir)
	if err != nil {
		t.Fatalf("readdir outsideDir: %v", err)
	}
	if len(outsideEntries) != 0 {
		t.Fatalf("symlinked uploads wrote to outsideDir: %v", outsideEntries)
	}
}

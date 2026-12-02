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

func TestF16SaveUploadMetadataSidecarAndServerMimeDetection(t *testing.T) {
	ctx := context.Background()
	fixedTime := time.Date(2026, 6, 15, 10, 30, 0, 0, time.UTC)
	ins := workspace.New(t.TempDir(), workspace.WithClock(func() time.Time { return fixedTime }))

	sessionDir, err := ins.EnsureSessionDir("sess-upload-meta")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	// Valid minimal PNG header (magic bytes recognized by http.DetectContentType).
	pngPayload := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 24)...)
	// Valid JPEG magic header.
	jpegPayload := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	textPayload := []byte("plain text pretending to be an image\n")
	binPayload := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05}

	cases := []struct {
		name       string
		filename   string
		clientMime string
		payload    []byte
		wantMime   string
	}{
		{
			name:       "real PNG with empty client mime",
			filename:   "shot.png",
			clientMime: "",
			payload:    pngPayload,
			wantMime:   "image/png",
		},
		{
			name:       "real PNG with generic octet-stream client mime",
			filename:   "shot2.bin",
			clientMime: "application/octet-stream",
			payload:    pngPayload,
			wantMime:   "image/png",
		},
		{
			name:       "real PNG with wrong client image mime",
			filename:   "mismatch.jpg",
			clientMime: "image/jpeg",
			payload:    pngPayload,
			wantMime:   "image/png",
		},
		{
			name:       "real JPEG with empty client mime",
			filename:   "photo.jpg",
			clientMime: "",
			payload:    jpegPayload,
			wantMime:   "image/jpeg",
		},
		{
			name:       "spoofed image/png for plain text falls back to detected text mime",
			filename:   "fake.png",
			clientMime: "image/png",
			payload:    textPayload,
			wantMime:   "text/plain; charset=utf-8",
		},
		{
			name:       "spoofed image/jpeg for non-image binary falls back to octet-stream",
			filename:   "fake.jpg",
			clientMime: "image/jpeg",
			payload:    binPayload,
			wantMime:   "application/octet-stream",
		},
		{
			name:       "non-image client mime preserved for non-image text",
			filename:   "data.json",
			clientMime: "application/json",
			payload:    []byte(`{"ok":true}`),
			wantMime:   "application/json",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			att, err := ins.SaveUpload(ctx, sessionDir, tc.filename, tc.clientMime, bytes.NewReader(tc.payload))
			if err != nil {
				t.Fatalf("SaveUpload: %v", err)
			}
			if att.MimeType != tc.wantMime {
				t.Fatalf("att.MimeType = %q, want %q", att.MimeType, tc.wantMime)
			}
			if att.SizeBytes != int64(len(tc.payload)) {
				t.Fatalf("att.SizeBytes = %d, want %d", att.SizeBytes, len(tc.payload))
			}
			if !att.CreatedAt.Equal(fixedTime) {
				t.Fatalf("att.CreatedAt = %v, want %v", att.CreatedAt, fixedTime)
			}

			// Verify sidecar uploads/<id>.meta.json exists and is readable via ReadAuthorizedFile(..., projects=nil).
			metaRelPath := "uploads/" + att.ID + ".meta.json"
			metaFC, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, metaRelPath)
			if err != nil {
				t.Fatalf("ReadAuthorizedFile(%q): %v", metaRelPath, err)
			}
			if metaFC.Binary || metaFC.Truncated {
				t.Fatalf("unexpected meta file flags: binary=%v truncated=%v", metaFC.Binary, metaFC.Truncated)
			}

			var decoded domain.AttachmentRef
			if err := json.Unmarshal([]byte(metaFC.Content), &decoded); err != nil {
				t.Fatalf("unmarshal %s: %v\nraw=%s", metaRelPath, err, metaFC.Content)
			}
			if decoded.ID != att.ID ||
				decoded.Name != att.Name ||
				decoded.RelativePath != att.RelativePath ||
				decoded.MimeType != tc.wantMime ||
				decoded.SizeBytes != int64(len(tc.payload)) ||
				!decoded.CreatedAt.Equal(fixedTime) {
				t.Fatalf("meta.json mismatch:\ngot:  %+v\nwant: %+v", decoded, att)
			}

			// Verify the uploaded file itself is present and readable via ReadAuthorizedFile.
			if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, decoded.RelativePath); err != nil {
				t.Fatalf("ReadAuthorizedFile(%q): %v", decoded.RelativePath, err)
			}
		})
	}
}

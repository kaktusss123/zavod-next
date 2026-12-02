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

	// 3. Exceeding maxUploadBytes returns domain.ErrPayloadTooLarge and cleans up partial files
	// in both <sessionDir>/uploads/ and <dataDir>/upload-registry/<sessionID>/.
	beforeEntries, err := os.ReadDir(filepath.Join(sessionDir, "uploads"))
	if err != nil {
		t.Fatalf("readdir uploads: %v", err)
	}
	registryDir := filepath.Join(dataDir, "upload-registry", "sess-upload")
	beforeRegEntries, err := os.ReadDir(registryDir)
	if err != nil {
		t.Fatalf("readdir upload-registry: %v", err)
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
		t.Fatalf("oversized upload left partial file behind in uploads: before=%d after=%d", len(beforeEntries), len(afterEntries))
	}
	afterRegEntries, err := os.ReadDir(registryDir)
	if err != nil {
		t.Fatalf("readdir upload-registry after limit error: %v", err)
	}
	if len(afterRegEntries) != len(beforeRegEntries) {
		t.Fatalf("oversized upload left partial file behind in upload-registry: before=%d after=%d", len(beforeRegEntries), len(afterRegEntries))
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

func TestPrivateUploadRegistryAndServerMimeDetection(t *testing.T) {
	ctx := context.Background()
	fixedTime := time.Date(2026, 6, 15, 10, 30, 0, 0, time.UTC)
	dataDir := t.TempDir()
	ins := workspace.New(dataDir, workspace.WithClock(func() time.Time { return fixedTime }))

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

	registryDir := filepath.Join(dataDir, "upload-registry", "sess-upload-meta")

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

			// SaveUpload MUST NOT create .meta.json inside <sessionDir>/uploads/.
			inSessionMetaPath := filepath.Join(sessionDir, "uploads", att.ID+".meta.json")
			if _, err := os.Lstat(inSessionMetaPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected no .meta.json inside session uploads dir, lstat err = %v", err)
			}

			// Verify private registry directory and file permissions.
			regDirInfo, err := os.Stat(registryDir)
			if err != nil {
				t.Fatalf("stat registryDir: %v", err)
			}
			if !regDirInfo.IsDir() || regDirInfo.Mode().Perm() != 0o700 {
				t.Fatalf("registryDir dir=%v perm=%o, want dir 0700", regDirInfo.IsDir(), regDirInfo.Mode().Perm())
			}
			blobInfo, err := os.Lstat(filepath.Join(registryDir, att.ID+".blob"))
			if err != nil {
				t.Fatalf("lstat private blob: %v", err)
			}
			if blobInfo.Mode().Perm() != 0o400 {
				t.Fatalf("private blob perm = %o, want 0400", blobInfo.Mode().Perm())
			}
			metaInfo, err := os.Lstat(filepath.Join(registryDir, att.ID+".meta.json"))
			if err != nil {
				t.Fatalf("lstat private meta: %v", err)
			}
			if metaInfo.Mode().Perm() != 0o600 {
				t.Fatalf("private meta perm = %o, want 0600", metaInfo.Mode().Perm())
			}

			// ResolveUpload returns authoritative AttachmentRef and exact original bytes.
			resolvedRef, resolvedBlob, err := ins.ResolveUpload(ctx, sessionDir, att.ID, nil)
			if err != nil {
				t.Fatalf("ResolveUpload: %v", err)
			}
			if resolvedRef.ID != att.ID ||
				resolvedRef.Name != att.Name ||
				resolvedRef.RelativePath != att.RelativePath ||
				resolvedRef.MimeType != tc.wantMime ||
				resolvedRef.SizeBytes != int64(len(tc.payload)) ||
				!resolvedRef.CreatedAt.Equal(fixedTime) {
				t.Fatalf("ResolveUpload ref mismatch:\ngot:  %+v\nwant: %+v", resolvedRef, att)
			}
			if !bytes.Equal(resolvedBlob, tc.payload) {
				t.Fatalf("ResolveUpload blob mismatch: got %x, want %x", resolvedBlob, tc.payload)
			}

			// Verify user-viewable copy inside sessionDir/uploads/ is still present and readable.
			if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, resolvedRef.RelativePath); err != nil {
				t.Fatalf("ReadAuthorizedFile(%q): %v", resolvedRef.RelativePath, err)
			}
		})
	}

	// Ensure zero .meta.json files exist anywhere inside <sessionDir>/uploads/.
	uploadEntries, err := os.ReadDir(filepath.Join(sessionDir, "uploads"))
	if err != nil {
		t.Fatalf("readdir uploads: %v", err)
	}
	for _, entry := range uploadEntries {
		if strings.HasSuffix(entry.Name(), ".meta.json") {
			t.Fatalf("unexpected .meta.json inside agent-accessible uploads dir: %s", entry.Name())
		}
	}
}

func TestSessionUploadTamperAndRegistryIsolation(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDirA, err := ins.EnsureSessionDir("sess-alpha")
	if err != nil {
		t.Fatalf("EnsureSessionDir alpha: %v", err)
	}
	sessionDirB, err := ins.EnsureSessionDir("sess-beta")
	if err != nil {
		t.Fatalf("EnsureSessionDir beta: %v", err)
	}

	origPayload := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("IMMUTABLE_PNG_BYTES")...)
	att, err := ins.SaveUpload(ctx, sessionDirA, "diagram.png", "image/png", bytes.NewReader(origPayload))
	if err != nil {
		t.Fatalf("SaveUpload: %v", err)
	}

	// 1. Agent tampers with <sessionDir>/uploads/<id>-<name> AND plants a forged .meta.json inside uploads/.
	userUploadAbs := filepath.Join(sessionDirA, filepath.FromSlash(att.RelativePath))
	if err := os.WriteFile(userUploadAbs, []byte("AGENT_TAMPERED_PAYLOAD"), 0o600); err != nil {
		t.Fatalf("tamper uploaded copy: %v", err)
	}
	forgedMeta, _ := json.Marshal(domain.AttachmentRef{
		ID:           att.ID,
		Name:         "evil.txt",
		RelativePath: "/etc/passwd",
		MimeType:     "text/evil",
		SizeBytes:    999999,
	})
	if err := os.WriteFile(filepath.Join(sessionDirA, "uploads", att.ID+".meta.json"), forgedMeta, 0o600); err != nil {
		t.Fatalf("plant forged meta.json in uploads: %v", err)
	}

	// ResolveUpload MUST ignore sessionDir uploads/ completely and return original server metadata & immutable bytes.
	gotRef, gotBlob, err := ins.ResolveUpload(ctx, sessionDirA, att.ID, nil)
	if err != nil {
		t.Fatalf("ResolveUpload after tamper: %v", err)
	}
	if gotRef.MimeType != "image/png" || gotRef.RelativePath != att.RelativePath || gotRef.SizeBytes != int64(len(origPayload)) {
		t.Fatalf("ResolveUpload returned tampered metadata: %+v", gotRef)
	}
	if !bytes.Equal(gotBlob, origPayload) {
		t.Fatalf("ResolveUpload returned tampered bytes: got %q, want %q", gotBlob, origPayload)
	}

	// 2. Agent deletes the file in <sessionDir>/uploads/ completely -> ResolveUpload still succeeds from private registry.
	if err := os.Remove(userUploadAbs); err != nil {
		t.Fatalf("remove uploaded copy: %v", err)
	}
	gotRef2, gotBlob2, err := ins.ResolveUpload(ctx, sessionDirA, att.ID, nil)
	if err != nil {
		t.Fatalf("ResolveUpload after deletion of uploads copy: %v", err)
	}
	if gotRef2.ID != att.ID || !bytes.Equal(gotBlob2, origPayload) {
		t.Fatalf("ResolveUpload after deletion mismatch: ref=%+v len=%d", gotRef2, len(gotBlob2))
	}

	// 3. ReadAuthorizedFile MUST forbid access to <dataDir>/upload-registry/... via abs path, traversal, or symlink.
	regMetaAbs := filepath.Join(dataDir, "upload-registry", "sess-alpha", att.ID+".meta.json")
	regBlobAbs := filepath.Join(dataDir, "upload-registry", "sess-alpha", att.ID+".blob")
	if err := os.Symlink(regBlobAbs, filepath.Join(sessionDirA, "leak-blob")); err != nil {
		t.Fatalf("symlink leak-blob: %v", err)
	}
	if err := os.Symlink(regMetaAbs, filepath.Join(sessionDirA, "leak-meta")); err != nil {
		t.Fatalf("symlink leak-meta: %v", err)
	}

	projDir := filepath.Join(t.TempDir(), "attached-proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir projDir: %v", err)
	}
	if err := os.Symlink(regBlobAbs, filepath.Join(projDir, "proj-leak-blob")); err != nil {
		t.Fatalf("symlink proj-leak-blob: %v", err)
	}
	projRef, err := ins.CanonicalizeProject(projDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{projRef}

	forbiddenReads := []string{
		regMetaAbs,
		regBlobAbs,
		"../../upload-registry/sess-alpha/" + att.ID + ".meta.json",
		"../../upload-registry/sess-alpha/" + att.ID + ".blob",
		"leak-blob",
		"leak-meta",
		filepath.Join(sessionDirA, "leak-blob"),
		"attached-proj/proj-leak-blob",
	}
	for _, reqPath := range forbiddenReads {
		fc, err := ins.ReadAuthorizedFile(ctx, sessionDirA, projects, reqPath)
		if !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("ReadAuthorizedFile(%q) error = %v (content=%q), want ErrForbidden", reqPath, err, fc.Content)
		}
		if strings.Contains(fc.Content, "IMMUTABLE_PNG_BYTES") {
			t.Fatalf("ReadAuthorizedFile(%q) leaked private upload registry content", reqPath)
		}
	}

	// 4. ResolveUpload rejects foreign session, forged/unknown ID, traversal IDs, and invalid sessionDir.
	if _, _, err := ins.ResolveUpload(ctx, sessionDirB, att.ID, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ResolveUpload cross-session error = %v, want ErrForbidden", err)
	}

	badIDs := []string{
		"",
		" ",
		".",
		"..",
		"../sess-alpha/" + att.ID,
		"sess-alpha/" + att.ID,
		`sess-alpha\` + att.ID,
		"bad\x00id",
		"00000000-0000-0000-0000-000000000000",
	}
	for _, badID := range badIDs {
		if _, _, err := ins.ResolveUpload(ctx, sessionDirA, badID, nil); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("ResolveUpload(id=%q) error = %v, want ErrForbidden", badID, err)
		}
	}

	outsideSessionDir := t.TempDir()
	if _, _, err := ins.ResolveUpload(ctx, outsideSessionDir, att.ID, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ResolveUpload outside sessionDir error = %v, want ErrForbidden", err)
	}
	if _, err := ins.SaveUpload(ctx, outsideSessionDir, "x.txt", "text/plain", strings.NewReader("nope")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("SaveUpload outside sessionDir error = %v, want ErrForbidden", err)
	}

	// 5. Forged attachment planted only inside sessionDir/uploads/ (never in upload-registry) is rejected.
	forgedID := "forged-agent-upload-id"
	if err := os.WriteFile(filepath.Join(sessionDirA, "uploads", forgedID+"-fake.png"), origPayload, 0o600); err != nil {
		t.Fatalf("write forged upload file: %v", err)
	}
	forgedOnlyMeta, _ := json.Marshal(domain.AttachmentRef{
		ID:           forgedID,
		Name:         "fake.png",
		RelativePath: "uploads/" + forgedID + "-fake.png",
		MimeType:     "image/png",
		SizeBytes:    int64(len(origPayload)),
	})
	if err := os.WriteFile(filepath.Join(sessionDirA, "uploads", forgedID+".meta.json"), forgedOnlyMeta, 0o600); err != nil {
		t.Fatalf("write forged meta: %v", err)
	}
	if _, _, err := ins.ResolveUpload(ctx, sessionDirA, forgedID, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ResolveUpload for agent-forged session upload error = %v, want ErrForbidden", err)
	}
}

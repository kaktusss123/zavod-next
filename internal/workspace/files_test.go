package workspace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestReadAuthorizedFileWorkspaceJSONTamperDoesNotExpandScope(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-trust")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	// Authorized project A.
	projDir := filepath.Join(t.TempDir(), "proj-alpha")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir proj-alpha: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "hello.txt"), []byte("authorized-hello"), 0o600); err != nil {
		t.Fatalf("write hello.txt: %v", err)
	}

	projRef, err := ins.CanonicalizeProject(projDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{projRef}

	if err := ins.SyncAgentManifest(sessionDir, projects); err != nil {
		t.Fatalf("SyncAgentManifest: %v", err)
	}

	// Unauthorized outside directory with secret file.
	outsideDir := filepath.Join(t.TempDir(), "outside-secret")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outsideDir: %v", err)
	}
	secretPath := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("TOP_SECRET_VALUE"), 0o600); err != nil {
		t.Fatalf("write secret.txt: %v", err)
	}

	// Tamper workspace.json inside sessionDir to inject outsideDir.
	tampered := map[string]any{
		"version": 1,
		"projects": []map[string]any{
			{"name": projRef.Name, "canonicalPath": projRef.CanonicalPath, "kind": "dir"},
			{"name": "outside-secret", "canonicalPath": outsideDir, "kind": "dir"},
		},
	}
	rawTampered, err := json.MarshalIndent(tampered, "", "  ")
	if err != nil {
		t.Fatalf("marshal tampered workspace.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "workspace.json"), rawTampered, 0o600); err != nil {
		t.Fatalf("write tampered workspace.json: %v", err)
	}

	// Attempt to read the injected outside path -> MUST be ErrForbidden.
	if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, secretPath); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ReadAuthorizedFile(outside abs) error = %v, want ErrForbidden", err)
	}

	// Attempt via tampered project name without sessionDir -> ErrForbidden.
	if _, err := ins.ReadAuthorizedFile(ctx, "", projects, "outside-secret/secret.txt"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ReadAuthorizedFile(outside rel without sessionDir) error = %v, want ErrForbidden", err)
	}

	// Attempt via tampered project name with sessionDir must never return secret content.
	if fc, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, "outside-secret/secret.txt"); err == nil || strings.Contains(fc.Content, "TOP_SECRET_VALUE") {
		t.Fatalf("ReadAuthorizedFile(outside rel) leaked content: fc=%+v err=%v", fc, err)
	}

	// Authorized project reads still work via both <projectName>/<rel> and absolute path.
	fcRel, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, "proj-alpha/hello.txt")
	if err != nil {
		t.Fatalf("ReadAuthorizedFile(proj rel): %v", err)
	}
	if fcRel.Content != "authorized-hello" {
		t.Fatalf("content = %q, want authorized-hello", fcRel.Content)
	}

	fcAbs, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, filepath.Join(projRef.CanonicalPath, "hello.txt"))
	if err != nil {
		t.Fatalf("ReadAuthorizedFile(proj abs): %v", err)
	}
	if fcAbs.Content != "authorized-hello" {
		t.Fatalf("abs content = %q, want authorized-hello", fcAbs.Content)
	}
}

func TestReadAuthorizedFileSymlinkEscapeRejected(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-symlinks")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("OUTSIDE_SECRET"), 0o600); err != nil {
		t.Fatalf("write outsideSecret: %v", err)
	}

	projDir := filepath.Join(t.TempDir(), "repo-a")
	if err := os.MkdirAll(filepath.Join(projDir, "a", "b"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "a", "b", "legit.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write legit.txt: %v", err)
	}

	// Direct absolute symlink pointing outside root.
	if err := os.Symlink(outsideSecret, filepath.Join(projDir, "direct-link.txt")); err != nil {
		t.Fatalf("symlink direct: %v", err)
	}
	// Nested symlink a/b/link pointing outside root.
	if err := os.Symlink(outsideSecret, filepath.Join(projDir, "a", "b", "link")); err != nil {
		t.Fatalf("symlink nested abs: %v", err)
	}
	// Relative symlink escaping root.
	relOutside, err := filepath.Rel(filepath.Join(projDir, "a", "b"), outsideSecret)
	if err != nil {
		t.Fatalf("rel path: %v", err)
	}
	if err := os.Symlink(relOutside, filepath.Join(projDir, "a", "b", "rel-link")); err != nil {
		t.Fatalf("symlink nested rel: %v", err)
	}
	// Symlink inside sessionDir pointing outside.
	if err := os.Symlink(outsideSecret, filepath.Join(sessionDir, "escape.txt")); err != nil {
		t.Fatalf("symlink sessionDir: %v", err)
	}

	projRef, err := ins.CanonicalizeProject(projDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{projRef}

	forbiddenPaths := []string{
		"repo-a/direct-link.txt",
		filepath.Join(projRef.CanonicalPath, "direct-link.txt"),
		"repo-a/a/b/link",
		filepath.Join(projRef.CanonicalPath, "a", "b", "link"),
		"repo-a/a/b/rel-link",
		filepath.Join(projRef.CanonicalPath, "a", "b", "rel-link"),
		"escape.txt",
		filepath.Join(sessionDir, "escape.txt"),
		"../outside/secret.txt",
		"repo-a/../../etc/passwd",
		filepath.Join(projRef.CanonicalPath, "..", "secret.txt"),
	}
	for _, reqPath := range forbiddenPaths {
		fc, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, reqPath)
		if !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("ReadAuthorizedFile(%q) error = %v (content=%q), want ErrForbidden", reqPath, err, fc.Content)
		}
		if strings.Contains(fc.Content, "OUTSIDE_SECRET") {
			t.Fatalf("ReadAuthorizedFile(%q) leaked outside secret", reqPath)
		}
	}

	// Missing normal file inside authorized project -> ErrNotFound.
	if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, "repo-a/does-not-exist.txt"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing file error = %v, want ErrNotFound", err)
	}
}

func TestReadAuthorizedFileSubdirectoryReplacedBySymlink(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-sub-swap")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "target.txt"), []byte("SECRET_OUTSIDE_DATA"), 0o600); err != nil {
		t.Fatalf("write outside target.txt: %v", err)
	}

	projDir := filepath.Join(t.TempDir(), "proj-swap")
	subDir := filepath.Join(projDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "target.txt"), []byte("legit-inside-data"), 0o600); err != nil {
		t.Fatalf("write inside target.txt: %v", err)
	}

	projRef, err := ins.CanonicalizeProject(projDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{projRef}

	// Initially readable.
	fc, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, "proj-swap/sub/target.txt")
	if err != nil {
		t.Fatalf("initial ReadAuthorizedFile: %v", err)
	}
	if fc.Content != "legit-inside-data" {
		t.Fatalf("initial content = %q, want legit-inside-data", fc.Content)
	}

	// Replace subdirectory `sub` with a symlink pointing outside root.
	if err := os.RemoveAll(subDir); err != nil {
		t.Fatalf("remove subDir: %v", err)
	}
	if err := os.Symlink(outsideDir, subDir); err != nil {
		t.Fatalf("symlink subDir -> outsideDir: %v", err)
	}

	for _, req := range []string{
		"proj-swap/sub/target.txt",
		filepath.Join(projRef.CanonicalPath, "sub", "target.txt"),
	} {
		fc2, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, req)
		if !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("after subdir swap ReadAuthorizedFile(%q) error = %v, want ErrForbidden", req, err)
		}
		if fc2.Content != "" {
			t.Fatalf("after subdir swap ReadAuthorizedFile(%q) returned content %q", req, fc2.Content)
		}
	}

	// Also verify swapping the entire project directory itself with a symlink is rejected.
	if err := os.RemoveAll(projDir); err != nil {
		t.Fatalf("remove projDir: %v", err)
	}
	if err := os.Symlink(outsideDir, projDir); err != nil {
		t.Fatalf("symlink projDir -> outsideDir: %v", err)
	}
	if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, "proj-swap/target.txt"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("after root swap ReadAuthorizedFile error = %v, want ErrForbidden", err)
	}
}

func TestReadAuthorizedFileLimitsAndBinaryDetection(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-limits")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	// 1. Default 2 MiB truncation boundary with valid UTF-8.
	largeSize := int(workspace.DefaultMaxFileReadBytes) + 128
	largeData := bytes.Repeat([]byte("a"), largeSize)
	if err := os.WriteFile(filepath.Join(sessionDir, "large.txt"), largeData, 0o600); err != nil {
		t.Fatalf("write large.txt: %v", err)
	}
	fcLarge, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, "large.txt")
	if err != nil {
		t.Fatalf("ReadAuthorizedFile large.txt: %v", err)
	}
	if !fcLarge.Truncated || fcLarge.Binary {
		t.Fatalf("large.txt flags: truncated=%v binary=%v, want true/false", fcLarge.Truncated, fcLarge.Binary)
	}
	if fcLarge.SizeBytes != int64(largeSize) {
		t.Fatalf("large.txt SizeBytes = %d, want %d", fcLarge.SizeBytes, largeSize)
	}
	if int64(len(fcLarge.Content)) != workspace.DefaultMaxFileReadBytes {
		t.Fatalf("large.txt len(Content) = %d, want %d", len(fcLarge.Content), workspace.DefaultMaxFileReadBytes)
	}

	// 2. Binary file with NUL byte -> Binary: true, empty content.
	nulData := []byte("ELF\x00\x01\x02binary-payload")
	if err := os.WriteFile(filepath.Join(sessionDir, "app.bin"), nulData, 0o600); err != nil {
		t.Fatalf("write app.bin: %v", err)
	}
	fcBin, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, "app.bin")
	if err != nil {
		t.Fatalf("ReadAuthorizedFile app.bin: %v", err)
	}
	if !fcBin.Binary || fcBin.Content != "" || fcBin.SizeBytes != int64(len(nulData)) {
		t.Fatalf("unexpected binary FileContent: %+v", fcBin)
	}

	// 3. Invalid UTF-8 bytes without NUL -> Binary: true, empty content.
	badUTF8 := []byte{0xff, 0xfe, 0xfd, 0x80, 0x81}
	if err := os.WriteFile(filepath.Join(sessionDir, "invalid-utf8.dat"), badUTF8, 0o600); err != nil {
		t.Fatalf("write invalid-utf8.dat: %v", err)
	}
	fcBad, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, "invalid-utf8.dat")
	if err != nil {
		t.Fatalf("ReadAuthorizedFile invalid-utf8.dat: %v", err)
	}
	if !fcBad.Binary || fcBad.Content != "" {
		t.Fatalf("expected invalid UTF-8 to be binary with empty content, got %+v", fcBad)
	}

	// 4. Multi-byte UTF-8 text (Cyrillic) straddling the 8 KiB sniff boundary is NOT misclassified as binary.
	// 8191 ASCII bytes + 2-byte Cyrillic 'Я' puts the first byte at index 8191 and second byte at 8192.
	utf8Straddle := strings.Repeat("x", 8191) + "ЯПриветмир"
	if err := os.WriteFile(filepath.Join(sessionDir, "cyrillic.txt"), []byte(utf8Straddle), 0o600); err != nil {
		t.Fatalf("write cyrillic.txt: %v", err)
	}
	fcUTF8, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, "cyrillic.txt")
	if err != nil {
		t.Fatalf("ReadAuthorizedFile cyrillic.txt: %v", err)
	}
	if fcUTF8.Binary || fcUTF8.Content != utf8Straddle || !utf8.ValidString(fcUTF8.Content) {
		t.Fatalf("Cyrillic UTF-8 straddling 8 KiB was misclassified: binary=%v len=%d", fcUTF8.Binary, len(fcUTF8.Content))
	}
}

func TestReadAuthorizedFileRejectsFIFOWithoutBlockingAndAllowsInternalSymlink(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	ins := workspace.New(dataDir)
	sessionDir, err := ins.EnsureSessionDir("sess-fifo")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	fifoPath := filepath.Join(sessionDir, "pipe.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, "pipe.fifo")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("ReadAuthorizedFile(fifo) = %v, want ErrForbidden", err)
		}
	case <-time.After(time.Second):
		t.Fatal("ReadAuthorizedFile blocked on FIFO")
	}

	// Internal symlink to a regular file within the same root remains allowed.
	targetPath := filepath.Join(sessionDir, "real.txt")
	if err := os.WriteFile(targetPath, []byte("inside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.txt", filepath.Join(sessionDir, "alias.txt")); err != nil {
		t.Fatal(err)
	}
	fc, err := ins.ReadAuthorizedFile(ctx, sessionDir, nil, "alias.txt")
	if err != nil || fc.Content != "inside" {
		t.Fatalf("ReadAuthorizedFile(internal symlink) = (%+v, %v), want content 'inside'", fc, err)
	}
}

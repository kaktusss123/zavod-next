package workspace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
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

	if err := ins.SyncAgentManifest(sessionDir, projects, nil); err != nil {
		t.Fatalf("SyncAgentManifest: %v", err)
	}

	// Outside directory with a regular local file.
	outsideDir := filepath.Join(t.TempDir(), "outside-secret")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outsideDir: %v", err)
	}
	outsidePath := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsidePath, []byte("OUTSIDE_LOCAL_VALUE"), 0o600); err != nil {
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

	// Direct absolute read of an ordinary local file outside session roots succeeds.
	fcOutside, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, outsidePath)
	if err != nil || fcOutside.Content != "OUTSIDE_LOCAL_VALUE" {
		t.Fatalf("ReadAuthorizedFile(outside abs) = (%+v, %v), want OUTSIDE_LOCAL_VALUE", fcOutside, err)
	}

	// Tampered workspace.json must NOT register relative project roots.
	if _, err := ins.ReadAuthorizedFile(ctx, "", projects, "outside-secret/secret.txt"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ReadAuthorizedFile(outside rel without sessionDir) error = %v, want ErrForbidden", err)
	}

	if fc, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, "outside-secret/secret.txt"); err == nil || strings.Contains(fc.Content, "OUTSIDE_LOCAL_VALUE") {
		t.Fatalf("ReadAuthorizedFile(outside rel) resolved tampered workspace.json: fc=%+v err=%v", fc, err)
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

func TestReadAuthorizedFileSymlinksTraversalAndSecrets(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-symlinks")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "shared.txt")
	if err := os.WriteFile(outsideFile, []byte("OUTSIDE_SHARED"), 0o600); err != nil {
		t.Fatalf("write outsideFile: %v", err)
	}

	secretName, err := workspace.NewSecretStorageName()
	if err != nil {
		t.Fatalf("NewSecretStorageName: %v", err)
	}
	if err := ins.WriteSecretFile(ctx, secretName, []byte("ZAVOD_SECRET_STORE")); err != nil {
		t.Fatalf("WriteSecretFile: %v", err)
	}
	secretAbs, err := ins.VerifySecretFilePath(secretName)
	if err != nil {
		t.Fatalf("VerifySecretFilePath: %v", err)
	}

	projDir := filepath.Join(t.TempDir(), "repo-a")
	if err := os.MkdirAll(filepath.Join(projDir, "a", "b"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "a", "b", "legit.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write legit.txt: %v", err)
	}

	// Ordinary symlinks pointing to local files outside the project or sessionDir are readable.
	if err := os.Symlink(outsideFile, filepath.Join(projDir, "direct-link.txt")); err != nil {
		t.Fatalf("symlink direct: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(projDir, "a", "b", "link")); err != nil {
		t.Fatalf("symlink nested abs: %v", err)
	}
	relOutside, err := filepath.Rel(filepath.Join(projDir, "a", "b"), outsideFile)
	if err != nil {
		t.Fatalf("rel path: %v", err)
	}
	if err := os.Symlink(relOutside, filepath.Join(projDir, "a", "b", "rel-link")); err != nil {
		t.Fatalf("symlink nested rel: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(sessionDir, "escape.txt")); err != nil {
		t.Fatalf("symlink sessionDir: %v", err)
	}

	// Symlinks pointing into protected secret-files storage remain strictly forbidden.
	if err := os.Symlink(secretAbs, filepath.Join(projDir, "secret-link.txt")); err != nil {
		t.Fatalf("symlink secret-link: %v", err)
	}
	if err := os.Symlink(secretAbs, filepath.Join(outsideDir, "outside-secret-link.txt")); err != nil {
		t.Fatalf("symlink outside-secret-link: %v", err)
	}
	if err := os.Symlink(filepath.Join(filepath.Dir(secretAbs), "missing.secret"), filepath.Join(outsideDir, "dangling-secret-link.txt")); err != nil {
		t.Fatalf("symlink dangling-secret-link: %v", err)
	}
	// Relative dangling symlink accessed through a symlinked ancestor directory
	// must resolve its parent directory canonically before joining "../secret-files/...".
	dataSubDir := filepath.Join(dataDir, "sub")
	if err := os.MkdirAll(dataSubDir, 0o755); err != nil {
		t.Fatalf("mkdir dataSubDir: %v", err)
	}
	if err := os.Symlink(filepath.Join("..", "secret-files", "missing.secret"), filepath.Join(dataSubDir, "dangling-rel.secret")); err != nil {
		t.Fatalf("symlink dangling-rel: %v", err)
	}
	if err := os.Symlink(dataSubDir, filepath.Join(outsideDir, "dirlink")); err != nil {
		t.Fatalf("symlink dirlink: %v", err)
	}

	projRef, err := ins.CanonicalizeProject(projDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{projRef}

	allowedPaths := []string{
		outsideFile,
		"repo-a/direct-link.txt",
		filepath.Join(projRef.CanonicalPath, "direct-link.txt"),
		"repo-a/a/b/link",
		filepath.Join(projRef.CanonicalPath, "a", "b", "link"),
		"repo-a/a/b/rel-link",
		filepath.Join(projRef.CanonicalPath, "a", "b", "rel-link"),
		"escape.txt",
		filepath.Join(sessionDir, "escape.txt"),
	}
	for _, reqPath := range allowedPaths {
		fc, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, reqPath)
		if err != nil || fc.Content != "OUTSIDE_SHARED" {
			t.Errorf("ReadAuthorizedFile(%q) = (%q, %v), want OUTSIDE_SHARED", reqPath, fc.Content, err)
		}
	}

	forbiddenPaths := []string{
		secretAbs,
		"repo-a/secret-link.txt",
		filepath.Join(projRef.CanonicalPath, "secret-link.txt"),
		filepath.Join(outsideDir, "outside-secret-link.txt"),
		filepath.Join(outsideDir, "dangling-secret-link.txt"),
		filepath.Join(outsideDir, "dirlink", "dangling-rel.secret"),
		"../outside/secret.txt",
		"repo-a/../../etc/passwd",
		projRef.CanonicalPath + "/../secret.txt",
	}
	for _, reqPath := range forbiddenPaths {
		fc, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, reqPath)
		if !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("ReadAuthorizedFile(%q) error = %v (content=%q), want ErrForbidden", reqPath, err, fc.Content)
		}
		if strings.Contains(fc.Content, "ZAVOD_SECRET_STORE") {
			t.Fatalf("ReadAuthorizedFile(%q) leaked protected secret", reqPath)
		}
	}

	// Missing normal file inside authorized project -> ErrNotFound.
	if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, "repo-a/does-not-exist.txt"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing file error = %v, want ErrNotFound", err)
	}
	// Directory path -> ErrBadRequest.
	if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, outsideDir); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("directory path error = %v, want ErrBadRequest", err)
	}

	// Unix domain socket -> ErrForbidden before open().
	sockDir, err := os.MkdirTemp("", "zv-sock-")
	if err != nil {
		t.Fatalf("MkdirTemp sockDir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "test.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, sockPath); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unix socket error = %v, want ErrForbidden", err)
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
	if err := os.WriteFile(filepath.Join(outsideDir, "target.txt"), []byte("OUTSIDE_LOCAL_DATA"), 0o600); err != nil {
		t.Fatalf("write outside target.txt: %v", err)
	}

	secretName, err := workspace.NewSecretStorageName()
	if err != nil {
		t.Fatalf("NewSecretStorageName: %v", err)
	}
	if err := ins.WriteSecretFile(ctx, secretName, []byte("TOP_SECRET_DATA")); err != nil {
		t.Fatalf("WriteSecretFile: %v", err)
	}
	secretDir, err := ins.SecretFilesDir()
	if err != nil {
		t.Fatalf("SecretFilesDir: %v", err)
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
	if err != nil || fc.Content != "legit-inside-data" {
		t.Fatalf("initial ReadAuthorizedFile = (%q, %v), want legit-inside-data", fc.Content, err)
	}

	// Replacing subDir with a symlink to an ordinary local directory remains readable.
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
		if err != nil || fc2.Content != "OUTSIDE_LOCAL_DATA" {
			t.Fatalf("after ordinary subdir swap ReadAuthorizedFile(%q) = (%q, %v), want OUTSIDE_LOCAL_DATA", req, fc2.Content, err)
		}
	}

	// Replacing subDir with a symlink to protected secret-files storage MUST be rejected.
	if err := os.Remove(subDir); err != nil {
		t.Fatalf("remove subDir symlink: %v", err)
	}
	if err := os.Symlink(secretDir, subDir); err != nil {
		t.Fatalf("symlink subDir -> secretDir: %v", err)
	}
	for _, req := range []string{
		"proj-swap/sub/" + secretName,
		filepath.Join(projRef.CanonicalPath, "sub", secretName),
	} {
		fc3, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, req)
		if !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("after secret subdir swap ReadAuthorizedFile(%q) error = %v, want ErrForbidden", req, err)
		}
		if fc3.Content != "" {
			t.Fatalf("after secret subdir swap ReadAuthorizedFile(%q) leaked content %q", req, fc3.Content)
		}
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

func TestResolveRelativeFile(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	sessionDir, err := ins.EnsureSessionDir("sess-resolve")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	rootBase := t.TempDir()
	projADir := filepath.Join(rootBase, "trino-instance")
	projBDir := filepath.Join(rootBase, "trino-lib")
	nestedDir := filepath.Join(projADir, "sub")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.MkdirAll(projBDir, 0o755); err != nil {
		t.Fatalf("mkdir projB: %v", err)
	}

	// Only in sessionDir (the exact motivating scenario).
	if err := os.WriteFile(filepath.Join(sessionDir, "tfvalidator-531.md"), []byte("# report"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Present in projA and sessionDir, absent in projB.
	if err := os.WriteFile(filepath.Join(projADir, "README.md"), []byte("projA readme"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "README.md"), []byte("session readme"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Present inside nested project directory (reachable both as projA/sub/app.go and nested/app.go).
	if err := os.WriteFile(filepath.Join(nestedDir, "app.go"), []byte("package sub"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Directory with the same name as a requested path must not match.
	if err := os.MkdirAll(filepath.Join(projBDir, "only-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Secret file symlink inside projB must be hidden.
	secretName, err := workspace.NewSecretStorageName()
	if err != nil {
		t.Fatalf("NewSecretStorageName: %v", err)
	}
	if err := ins.WriteSecretFile(ctx, secretName, []byte("SECRET_PAYLOAD")); err != nil {
		t.Fatalf("WriteSecretFile: %v", err)
	}
	secretDir, err := ins.SecretFilesDir()
	if err != nil {
		t.Fatalf("SecretFilesDir: %v", err)
	}
	if err := os.Symlink(filepath.Join(secretDir, secretName), filepath.Join(projBDir, "leak.txt")); err != nil {
		t.Fatal(err)
	}

	projA, err := ins.CanonicalizeProject(projADir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(projA): %v", err)
	}
	projA.BindingID = "bind-a"
	projB, err := ins.CanonicalizeProject(projBDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(projB): %v", err)
	}
	projB.BindingID = "bind-b"
	projNested, err := ins.CanonicalizeProject(nestedDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(nested): %v", err)
	}
	projNested.BindingID = "bind-nested"

	projects := []domain.ProjectRef{projA, projB}

	// 1. Single match in sessionDir among multiple projects.
	resSession, err := ins.ResolveRelativeFile(ctx, sessionDir, projects, "tfvalidator-531.md")
	if err != nil {
		t.Fatalf("ResolveRelativeFile(tfvalidator-531.md): %v", err)
	}
	if len(resSession.Candidates) != 1 {
		t.Fatalf("expected 1 candidate, got %+v", resSession.Candidates)
	}
	if resSession.Candidates[0].RootKind != domain.ResolvedFileRootSession ||
		resSession.Candidates[0].FullPath != filepath.Join(filepath.Clean(sessionDir), "tfvalidator-531.md") {
		t.Fatalf("unexpected session candidate: %+v", resSession.Candidates[0])
	}

	// 2. Multiple matches return ONLY roots where the file exists (projA + sessionDir, not projB).
	resMulti, err := ins.ResolveRelativeFile(ctx, sessionDir, projects, "README.md")
	if err != nil {
		t.Fatalf("ResolveRelativeFile(README.md): %v", err)
	}
	if len(resMulti.Candidates) != 2 {
		t.Fatalf("expected 2 candidates for README.md, got %+v", resMulti.Candidates)
	}
	if resMulti.Candidates[0].RootKind != domain.ResolvedFileRootProject ||
		resMulti.Candidates[0].ProjectName != "trino-instance" ||
		resMulti.Candidates[0].BindingID != "bind-a" ||
		resMulti.Candidates[1].RootKind != domain.ResolvedFileRootSession {
		t.Fatalf("unexpected README.md candidates: %+v", resMulti.Candidates)
	}

	// 3. Explicit project prefix resolves cleanly without duplicates.
	resPrefixed, err := ins.ResolveRelativeFile(ctx, sessionDir, projects, "trino-instance/sub/app.go")
	if err != nil {
		t.Fatalf("ResolveRelativeFile(prefixed): %v", err)
	}
	if len(resPrefixed.Candidates) != 1 ||
		resPrefixed.Candidates[0].ProjectName != "trino-instance" ||
		resPrefixed.Candidates[0].RelativePath != "sub/app.go" {
		t.Fatalf("unexpected prefixed candidate: %+v", resPrefixed.Candidates)
	}

	// 4. Nested projects deduplicate identical full paths in favor of the narrowest root.
	resNested, err := ins.ResolveRelativeFile(ctx, sessionDir, []domain.ProjectRef{projA, projNested}, "sub/app.go")
	if err != nil {
		t.Fatalf("ResolveRelativeFile(nested): %v", err)
	}
	if len(resNested.Candidates) != 1 ||
		resNested.Candidates[0].ProjectName != "sub" ||
		resNested.Candidates[0].RelativePath != "app.go" {
		t.Fatalf("expected single narrowest candidate for nested root, got %+v", resNested.Candidates)
	}

	// 5. Missing file, directory-only match, and symlink to secret storage return empty non-nil slice.
	for _, name := range []string{"does-not-exist.md", "only-dir", "leak.txt"} {
		resEmpty, err := ins.ResolveRelativeFile(ctx, sessionDir, projects, name)
		if err != nil {
			t.Fatalf("ResolveRelativeFile(%q): %v", name, err)
		}
		if resEmpty.Candidates == nil || len(resEmpty.Candidates) != 0 {
			t.Fatalf("ResolveRelativeFile(%q) candidates = %#v, want empty non-nil slice", name, resEmpty.Candidates)
		}
	}

	// 6. Invalid paths are rejected with appropriate domain errors.
	if _, err := ins.ResolveRelativeFile(ctx, sessionDir, projects, ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("empty path err = %v, want ErrBadRequest", err)
	}
	if _, err := ins.ResolveRelativeFile(ctx, sessionDir, projects, "/etc/hosts"); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("absolute path err = %v, want ErrBadRequest", err)
	}
	for _, bad := range []string{"../escape.txt", "a/../../escape.txt", "bad\x00name.txt", "."} {
		if _, err := ins.ResolveRelativeFile(ctx, sessionDir, projects, bad); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("ResolveRelativeFile(%q) err = %v, want ErrForbidden", bad, err)
		}
	}
}

package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSecretFileStoragePermissionsAndLifecycle(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	ins := New(dataDir)
	ctx := context.Background()

	storageName, err := NewSecretStorageName()
	if err != nil {
		t.Fatalf("NewSecretStorageName: %v", err)
	}
	payload := []byte("super-secret-token-value-123")
	if err := ins.WriteSecretFile(ctx, storageName, payload); err != nil {
		t.Fatalf("WriteSecretFile: %v", err)
	}

	// Duplicate O_EXCL create must fail with ErrConflict.
	if err := ins.WriteSecretFile(ctx, storageName, payload); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate WriteSecretFile err = %v, want ErrConflict", err)
	}

	dirPath, err := ins.SecretFilesDir()
	if err != nil {
		t.Fatalf("SecretFilesDir: %v", err)
	}
	dirInfo, err := os.Lstat(dirPath)
	if err != nil {
		t.Fatalf("Lstat secret dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("secret dir mode = %04o, want 0700", dirInfo.Mode().Perm())
	}

	absPath, err := ins.VerifySecretFilePath(storageName)
	if err != nil {
		t.Fatalf("VerifySecretFilePath: %v", err)
	}
	fileInfo, err := os.Lstat(absPath)
	if err != nil {
		t.Fatalf("Lstat secret file: %v", err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode = %04o, want 0600", fileInfo.Mode().Perm())
	}
	gotBytes, err := os.ReadFile(absPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(gotBytes) != string(payload) {
		t.Fatalf("stored bytes = %q, want %q", gotBytes, payload)
	}

	names, err := ins.ListSecretStorageNames()
	if err != nil {
		t.Fatalf("ListSecretStorageNames: %v", err)
	}
	if len(names) != 1 || names[0] != storageName {
		t.Fatalf("ListSecretStorageNames = %v, want [%s]", names, storageName)
	}

	if err := ins.RemoveSecretFile(storageName); err != nil {
		t.Fatalf("RemoveSecretFile: %v", err)
	}
	if err := ins.RemoveSecretFile(storageName); err != nil {
		t.Fatalf("idempotent RemoveSecretFile: %v", err)
	}
	if _, err := ins.VerifySecretFilePath(storageName); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("VerifySecretFilePath after remove err = %v, want ErrNotFound", err)
	}
}

func TestSecretFileIsolation_ParentDirReadAndSymlinks(t *testing.T) {
	t.Parallel()

	parentDir := t.TempDir()
	dataDir := filepath.Join(parentDir, "zavod-data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}
	siblingFile := filepath.Join(parentDir, "normal.txt")
	if err := os.WriteFile(siblingFile, []byte("hello normal sibling\n"), 0o644); err != nil {
		t.Fatalf("write siblingFile: %v", err)
	}
	dataSibling := filepath.Join(dataDir, "public-note.txt")
	if err := os.WriteFile(dataSibling, []byte("normal file inside dataDir\n"), 0o644); err != nil {
		t.Fatalf("write dataSibling: %v", err)
	}

	ins := New(dataDir)
	ctx := context.Background()
	sessionDir, err := ins.EnsureSessionDir("sess-1")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	storageName, err := NewSecretStorageName()
	if err != nil {
		t.Fatalf("NewSecretStorageName: %v", err)
	}
	if err := ins.WriteSecretFile(ctx, storageName, []byte("TOP-SECRET-BYTES-XYZ")); err != nil {
		t.Fatalf("WriteSecretFile: %v", err)
	}
	secretAbsPath, err := ins.VerifySecretFilePath(storageName)
	if err != nil {
		t.Fatalf("VerifySecretFilePath: %v", err)
	}
	secretDir, err := ins.SecretFilesDir()
	if err != nil {
		t.Fatalf("SecretFilesDir: %v", err)
	}

	// Attaching secret-files itself as a project must be forbidden.
	if _, err := ins.CanonicalizeProject(secretDir); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("CanonicalizeProject(secretDir) err = %v, want ErrForbidden", err)
	}

	// Attaching the parent directory remains allowed so normal sibling files keep working.
	parentProj, err := ins.CanonicalizeProject(parentDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(parentDir): %v", err)
	}
	projects := []domain.ProjectRef{parentProj}

	// Symlink inside parentDir pointing directly to the secret file or secret dir.
	fileLink := filepath.Join(parentProj.CanonicalPath, "sneaky-file-link")
	if err := os.Symlink(secretAbsPath, fileLink); err != nil {
		t.Fatalf("symlink fileLink: %v", err)
	}
	dirLink := filepath.Join(parentProj.CanonicalPath, "sneaky-dir-link")
	if err := os.Symlink(secretDir, dirLink); err != nil {
		t.Fatalf("symlink dirLink: %v", err)
	}

	blockedPaths := []string{
		secretAbsPath,
		parentProj.Name + "/zavod-data/secret-files/" + storageName,
		fileLink,
		parentProj.Name + "/sneaky-file-link",
		filepath.Join(dirLink, storageName),
		parentProj.Name + "/sneaky-dir-link/" + storageName,
	}
	for _, p := range blockedPaths {
		if _, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, p); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("ReadAuthorizedFile(%q) err = %v, want ErrForbidden", p, err)
		}
	}

	// Normal sibling files in parentDir and dataDir must remain readable.
	gotSibling, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, filepath.Join(parentProj.CanonicalPath, "normal.txt"))
	if err != nil || gotSibling.Content != "hello normal sibling\n" {
		t.Fatalf("ReadAuthorizedFile(siblingFile) = (%q, %v), want normal content", gotSibling.Content, err)
	}
	gotDataSibling, err := ins.ReadAuthorizedFile(ctx, sessionDir, projects, parentProj.Name+"/zavod-data/public-note.txt")
	if err != nil || gotDataSibling.Content != "normal file inside dataDir\n" {
		t.Fatalf("ReadAuthorizedFile(dataSibling) = (%q, %v), want normal content", gotDataSibling.Content, err)
	}

	// Ordinary upload lookup cannot read a secret file by ID.
	if _, err := ins.GetUpload(ctx, sessionDir, strings.TrimSuffix(storageName, ".secret")); err == nil {
		t.Fatalf("GetUpload unexpectedly succeeded for secret storage name")
	}
}

func TestSecretFileIsolation_ParentGitRepoInspectAndDiff(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	// Place dataDir next to repoDir so Git snapshot temp dir is outside repoDir,
	// while placing the secret-files directory inside repoDir to simulate a parent
	// Git repository containing the secret-files directory.
	outer := t.TempDir()
	repoDir := filepath.Join(outer, "parent-repo")
	dataDir := filepath.Join(outer, "zavod-data")
	secretDir := filepath.Join(repoDir, "private-vault", "secret-files")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repoDir: %v", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}

	runGitCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(sanitizedGitEnv(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGitCmd("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "tracked.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write tracked.txt: %v", err)
	}
	runGitCmd("add", "tracked.txt")
	runGitCmd("commit", "-m", "initial")

	// Modify tracked file and create a normal untracked sibling file.
	if err := os.WriteFile(filepath.Join(repoDir, "tracked.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("update tracked.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "sibling-untracked.txt"), []byte("visible sibling\n"), 0o644); err != nil {
		t.Fatalf("write sibling-untracked.txt: %v", err)
	}

	ins := New(dataDir, WithSecretFilesDir(secretDir))
	ctx := context.Background()

	storageName, err := NewSecretStorageName()
	if err != nil {
		t.Fatalf("NewSecretStorageName: %v", err)
	}
	secretMarker := "SECRET_GIT_DIFF_MUST_NEVER_LEAK_998877"
	if err := ins.WriteSecretFile(ctx, storageName, []byte(secretMarker)); err != nil {
		t.Fatalf("WriteSecretFile: %v", err)
	}

	proj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}

	view, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{proj})
	if err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	if len(view.Projects) != 1 {
		t.Fatalf("projects count = %d, want 1", len(view.Projects))
	}
	if view.Projects[0].Error != "" {
		t.Fatalf("project inspect error = %q", view.Projects[0].Error)
	}
	if view.Projects[0].UnstagedCount != 1 || view.Projects[0].UntrackedCount != 1 {
		t.Fatalf("counts = (unstaged=%d, untracked=%d), want (1, 1)", view.Projects[0].UnstagedCount, view.Projects[0].UntrackedCount)
	}

	diff, err := ins.LocalDiff(ctx, []domain.ProjectRef{proj}, domain.DiffOpts{})
	if err != nil {
		t.Fatalf("LocalDiff: %v", err)
	}
	if len(diff.Files) != 2 {
		t.Fatalf("diff files count = %d (%+v), want 2 (tracked.txt + sibling-untracked.txt)", len(diff.Files), diff.Files)
	}
	for _, f := range diff.Files {
		if strings.Contains(f.Path, "secret-files") || strings.Contains(f.Path, storageName) || strings.Contains(f.Patch, secretMarker) {
			t.Fatalf("LocalDiff leaked secret file: path=%q patch=%q", f.Path, f.Patch)
		}
	}
}

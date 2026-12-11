package workspace

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestValidateCloneURL(t *testing.T) {
	t.Parallel()

	valid := []struct {
		raw        string
		wantFolder string
	}{
		{"https://github.com/org/zavod-next.git", "zavod-next"},
		{"https://github.com/org/zavod-next/", "zavod-next"},
		{"https://gitlab.company.ru/team/sub/service.git", "service"},
		{"http://127.0.0.1:8080/demo.git", "demo"},
		{"ssh://git@github.com:22/org/repo.git", "repo"},
		{"git@github.com:org/repo.git", "repo"},
		{"git@gitlab.company.ru:group/sub/my-app", "my-app"},
	}
	for _, tc := range valid {
		gotURL, gotFolder, err := ValidateCloneURL(tc.raw)
		if err != nil {
			t.Fatalf("ValidateCloneURL(%q) unexpected err: %v", tc.raw, err)
		}
		if gotURL != tc.raw {
			t.Fatalf("ValidateCloneURL(%q) url = %q", tc.raw, gotURL)
		}
		if gotFolder != tc.wantFolder {
			t.Fatalf("ValidateCloneURL(%q) folder = %q, want %q", tc.raw, gotFolder, tc.wantFolder)
		}
	}

	invalid := []string{
		"",
		"   ",
		"--upload-pack=sh",
		"file:///etc/passwd",
		"ext::sh -c whoami",
		"fd::1",
		"git://github.com/org/repo.git",
		"/local/path/repo",
		"https://github.com/org/repo.git --depth 1",
		"https://github.com/org/repo.git\n--config=a=b",
		"https://github.com/",
		"git@github.com:../escape.git",
		"git@-host:org/repo.git",
		"git@github.com:org/-bad.git",
	}
	for _, raw := range invalid {
		if _, _, err := ValidateCloneURL(raw); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("ValidateCloneURL(%q) err = %v, want ErrBadRequest", raw, err)
		}
	}
}

func TestValidateCloneFolderNameAndRedaction(t *testing.T) {
	t.Parallel()

	if got, err := ValidateCloneFolderName("  my-repo  "); err != nil || got != "my-repo" {
		t.Fatalf("ValidateCloneFolderName valid got (%q, %v)", got, err)
	}
	for _, bad := range []string{"", ".", "..", "-flag", "a/b", `a\b`, "a\x00b"} {
		if _, err := ValidateCloneFolderName(bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("ValidateCloneFolderName(%q) err = %v, want ErrBadRequest", bad, err)
		}
	}

	msg := summarizeCloneFailure("fatal: repository 'https://oauth2:ghp_secret123@github.com/org/private.git/' not found")
	if strings.Contains(msg, "ghp_secret123") {
		t.Fatalf("credentials leaked in error summary: %q", msg)
	}
	if !strings.Contains(msg, "not found") {
		t.Fatalf("expected actionable not-found summary, got %q", msg)
	}
}

func runTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(
		os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
}

func TestCloneProject_EndToEndHTTPConflictAndSecurity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	dataDir := filepath.Join(base, "data")
	secretDir := filepath.Join(home, "secret-files")
	mustMkdir(t, home)
	mustMkdir(t, dataDir)
	mustMkdir(t, secretDir)

	// Build a real bare repository and serve it over dumb HTTP (no network required).
	workSrc := filepath.Join(base, "work-src")
	mustMkdir(t, workSrc)
	runTestGit(t, workSrc, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(workSrc, "README.md"), []byte("# Demo\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runTestGit(t, workSrc, "add", "README.md")
	runTestGit(t, workSrc, "commit", "-m", "initial")

	httpRoot := filepath.Join(base, "http-root")
	bareDir := filepath.Join(httpRoot, "demo-repo.git")
	mustMkdir(t, httpRoot)
	runTestGit(t, httpRoot, "clone", "--bare", workSrc, bareDir)
	runTestGit(t, bareDir, "update-server-info")

	srv := httptest.NewServer(http.FileServer(http.Dir(httpRoot)))
	t.Cleanup(srv.Close)

	ins := New(dataDir, WithHomeDir(home), WithSecretFilesDir(secretDir))
	repoURL := srv.URL + "/demo-repo.git"

	// 1. Default targetDir creates ~/repos automatically and clones into ~/repos/demo-repo.
	entry, err := ins.CloneProject(ctx, domain.CloneProjectRequest{URL: repoURL})
	if err != nil {
		t.Fatalf("CloneProject default target: %v", err)
	}
	wantDest := mustCanon(t, filepath.Join(home, "repos", "demo-repo"))
	if entry.Path != wantDest || entry.Name != "demo-repo" || entry.Kind != domain.ProjectKindRepo || !entry.Exists {
		t.Fatalf("unexpected cloned entry: %+v (want path %s)", entry, wantDest)
	}
	if _, err := os.Stat(filepath.Join(entry.Path, "README.md")); err != nil {
		t.Fatalf("expected cloned README.md: %v", err)
	}

	// 2. Cloning again into the same destination must fail with ErrConflict and preserve existing files.
	if _, err := ins.CloneProject(ctx, domain.CloneProjectRequest{URL: repoURL}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate clone, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(entry.Path, "README.md")); err != nil {
		t.Fatalf("conflict must not remove existing directory: %v", err)
	}

	// 3. Explicit targetDir with ~ expansion and custom folderName.
	entry2, err := ins.CloneProject(ctx, domain.CloneProjectRequest{
		URL:        repoURL,
		TargetDir:  "~/repos",
		FolderName: "custom-copy",
	})
	if err != nil {
		t.Fatalf("CloneProject custom folder: %v", err)
	}
	if entry2.Name != "custom-copy" || entry2.Kind != domain.ProjectKindRepo {
		t.Fatalf("unexpected custom entry: %+v", entry2)
	}

	// 4. Protected secret directory is forbidden.
	if _, err := ins.CloneProject(ctx, domain.CloneProjectRequest{
		URL:       repoURL,
		TargetDir: secretDir,
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for secretDir, got %v", err)
	}

	// 5. Failed clone cleans up the reserved empty destination directory.
	missingURL := srv.URL + "/does-not-exist.git"
	if _, err := ins.CloneProject(ctx, domain.CloneProjectRequest{
		URL:       missingURL,
		TargetDir: "~/repos",
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for missing remote repo, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(home, "repos", "does-not-exist")); !os.IsNotExist(statErr) {
		t.Fatalf("expected failed clone destination to be cleaned up, stat err=%v", statErr)
	}
}

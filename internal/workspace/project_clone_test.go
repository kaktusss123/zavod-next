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
	"sync"
	"testing"
	"time"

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
		"-user@github.com:org/repo.git",
		"ssh://-oProxyCommand=id@github.com/org/repo.git",
		"ssh://git@-oProxyCommand=id/org/repo.git",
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

	msg := summarizeCloneFailure("fatal: repository 'https://oauth2:ghp_s@ecret123@github.com/org/private.git/' not found")
	if strings.Contains(msg, "ghp_s") || strings.Contains(msg, "ecret123") {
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

	// 5. Failed clone cleans up staging directory and never leaves destination behind.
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

	// 6. Existing regular file at destPath returns ErrConflict with "not a directory" and preserves file.
	regularFile := filepath.Join(home, "repos", "file-conflict")
	if err := os.WriteFile(regularFile, []byte("keep-me\n"), 0o644); err != nil {
		t.Fatalf("write regular file: %v", err)
	}
	if _, err := ins.CloneProject(ctx, domain.CloneProjectRequest{
		URL:        repoURL,
		TargetDir:  "~/repos",
		FolderName: "file-conflict",
	}); !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("expected non-directory ErrConflict, got %v", err)
	}
	if data, err := os.ReadFile(regularFile); err != nil || string(data) != "keep-me\n" {
		t.Fatalf("existing regular file must stay intact: %q (%v)", string(data), err)
	}

	// 7. Explicit targetDir "~/repos" on a brand-new empty home directory auto-creates ~/repos instead of 404.
	freshHome := filepath.Join(base, "fresh-home")
	mustMkdir(t, freshHome)
	freshIns := New(dataDir, WithHomeDir(freshHome), WithSecretFilesDir(secretDir))
	freshEntry, err := freshIns.CloneProject(ctx, domain.CloneProjectRequest{
		URL:       repoURL,
		TargetDir: "~/repos",
	})
	if err != nil {
		t.Fatalf("CloneProject explicit ~/repos on fresh home: %v", err)
	}
	if freshEntry.Name != "demo-repo" || freshEntry.Kind != domain.ProjectKindRepo {
		t.Fatalf("unexpected freshEntry: %+v", freshEntry)
	}
}

func TestCloneProject_ConcurrentConflictAndCancellationKillsChildTree(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	dataDir := filepath.Join(base, "data")
	mustMkdir(t, filepath.Join(home, "repos"))
	mustMkdir(t, dataDir)

	reqArrived := make(chan struct{}, 1)
	releaseSrv := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseSrv) })
	}
	stalledSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reqArrived <- struct{}{}:
		default:
		}
		<-releaseSrv
		http.NotFound(w, r)
	}))

	ins := New(dataDir, WithHomeDir(home))
	cloneCtx, cancel := context.WithCancel(context.Background())

	firstErrCh := make(chan error, 1)
	drained := false
	t.Cleanup(func() {
		cancel()
		release()
		stalledSrv.Close()
		if !drained {
			select {
			case cleanupErr := <-firstErrCh:
				_ = cleanupErr
			case <-time.After(5 * time.Second):
			}
		}
	})

	go func() {
		_, err := ins.CloneProject(cloneCtx, domain.CloneProjectRequest{
			URL:       stalledSrv.URL + "/slow.git",
			TargetDir: "~/repos",
		})
		firstErrCh <- err
	}()

	const waitTimeout = 10 * time.Second
	select {
	case <-reqArrived:
	case err := <-firstErrCh:
		drained = true
		t.Fatalf("clone exited before reaching server: %v", err)
	case <-time.After(waitTimeout):
		t.Fatalf("timed out waiting for clone request to reach test server")
	}

	// Destination must NOT exist while clone is in progress, and concurrent clone must return "in progress" 409.
	destPath := filepath.Join(home, "repos", "slow")
	if _, err := os.Lstat(destPath); !os.IsNotExist(err) {
		t.Fatalf("destination must not be exposed before clone completes, lstat err=%v", err)
	}
	if _, err := ins.CloneProject(context.Background(), domain.CloneProjectRequest{
		URL:       stalledSrv.URL + "/slow.git",
		TargetDir: "~/repos",
	}); !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("expected in-progress ErrConflict, got %v", err)
	}

	// Cancelling context must terminate git + remote-http child tree promptly without waiting on stalledSrv.
	cancel()
	var err error
	select {
	case err = <-firstErrCh:
		drained = true
	case <-time.After(waitTimeout):
		t.Fatalf("timed out waiting for canceled clone to exit")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled after abort, got %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(home, "repos"))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected staging dir cleaned up after cancel, found %v", entries)
	}
}

func TestCloneProject_EarlyGitFailureReportsErrorPromptly(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	dataDir := filepath.Join(base, "data")
	mustMkdir(t, filepath.Join(home, "repos"))
	mustMkdir(t, dataDir)

	fakeGit := filepath.Join(base, "fake-git")
	script := "#!/bin/sh\necho 'fatal: simulated early git exit' >&2\nexit 128\n"
	if err := os.WriteFile(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}

	reqArrived := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reqArrived <- struct{}{}:
		default:
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	ins := New(dataDir, WithHomeDir(home), WithGitBin(fakeGit))
	errCh := make(chan error, 1)
	go func() {
		_, err := ins.CloneProject(context.Background(), domain.CloneProjectRequest{
			URL:       srv.URL + "/slow.git",
			TargetDir: "~/repos",
		})
		errCh <- err
	}()

	select {
	case <-reqArrived:
		t.Fatalf("expected fake git to fail before contacting server")
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "simulated early git exit") {
			t.Fatalf("expected simulated early git error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for early git failure")
	}
}

func TestResolveCloneTargetDirConfiguredDefaultAndOverride(t *testing.T) {
	t.Parallel()

	base := mustCanon(t, t.TempDir())
	home := filepath.Join(base, "home")
	dataDir := filepath.Join(base, "data")
	defaultRepos := filepath.Join(home, "repos")
	customClones := filepath.Join(home, "my-clones")
	explicitDir := filepath.Join(home, "explicit-dir")
	secretDir := filepath.Join(dataDir, "secret-files")

	mustMkdir(t, defaultRepos)
	mustMkdir(t, customClones)
	mustMkdir(t, explicitDir)
	mustMkdir(t, secretDir)

	ins := New(dataDir, WithHomeDir(home))
	ins.SetProjectSettings(nil, "~/my-clones")

	got, err := ins.resolveCloneTargetDir("")
	if err != nil {
		t.Fatalf("resolveCloneTargetDir(default): %v", err)
	}
	if got != customClones {
		t.Fatalf("resolveCloneTargetDir(default) = %q, want %q", got, customClones)
	}

	override, err := ins.resolveCloneTargetDir("~/explicit-dir")
	if err != nil {
		t.Fatalf("resolveCloneTargetDir(explicit): %v", err)
	}
	if override != explicitDir {
		t.Fatalf("resolveCloneTargetDir(explicit) = %q, want %q", override, explicitDir)
	}

	ins.SetProjectSettings(nil, secretDir)
	if _, err := ins.resolveCloneTargetDir(""); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("secret configured cloneTargetDir err = %v, want ErrForbidden", err)
	}
}

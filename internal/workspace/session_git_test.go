package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestProjectBranches(t *testing.T) {
	dir := t.TempDir()
	initTestRepo(t, dir)
	runGitCmd(t, dir, "remote", "add", "origin", "git@example.invalid:repo.git")
	runGitCmd(t, dir, "update-ref", "refs/remotes/origin/develop", "HEAD")
	runGitCmd(t, dir, "remote", "set-head", "origin", "develop")
	runGitCmd(t, dir, "branch", "--set-upstream-to=origin/develop")
	ins := workspace.New(t.TempDir())
	got, err := ins.ProjectBranches(t.Context(), dir)
	if err != nil || got.Current != "main" || got.Upstream != "refs/remotes/origin/develop" ||
		got.Kind != domain.ProjectKindRepo || got.Truncated ||
		!slices.Equal(got.Branches, []string{"refs/heads/main", "refs/remotes/origin/develop"}) {
		t.Fatalf("branches = %+v, %v", got, err)
	}
	got, err = ins.ProjectBranches(t.Context(), t.TempDir())
	if err != nil || got.Kind != domain.ProjectKindDir || got.Branches == nil || len(got.Branches) != 0 {
		t.Fatalf("plain directory = %+v, %v", got, err)
	}
	if _, err := ins.ProjectBranches(t.Context(), ""); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("missing path = %v", err)
	}
	runGitCmd(t, dir, "checkout", "--detach")
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte("dirty"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = ins.ProjectBranches(t.Context(), dir)
	if err != nil || got.Current != "" || got.Upstream != "" {
		t.Fatalf("detached = %+v, %v", got, err)
	}
}

// The SSH stand-in talks to a real local git-upload-pack. No production
// transport exception, credentials or live network are needed in tests.
func sessionRepo(t *testing.T, ins *workspace.Inspector) (domain.ProjectRef, string) {
	t.Helper()
	root := t.TempDir()
	remote := filepath.Join(root, "server")
	local := filepath.Join(root, "client")
	initTestRepo(t, remote)
	runGitCmd(t, root, "clone", remote, local)
	runGitCmd(t, local, "remote", "set-url", "origin", "git@example.invalid:repo.git")
	ssh := "#!/bin/sh\nunset GIT_OBJECT_DIRECTORY\nexec git upload-pack '" + remote + "'\n"
	if err := os.WriteFile(filepath.Join(root, "ssh"), []byte(ssh), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", root)
	runGitCmd(t, remote, "commit", "--allow-empty", "-m", "upstream change")
	p, err := ins.CanonicalizeProject(local)
	if err != nil {
		t.Fatal(err)
	}
	return p, remote
}

func TestSessionGitSync(t *testing.T) {
	ins := workspace.New(t.TempDir())
	p, remote := sessionRepo(t, ins)
	want := runGitCmd(t, remote, "rev-parse", "HEAD")
	before := runGitCmd(t, p.CanonicalPath, "rev-parse", "HEAD")
	if before == want {
		t.Fatal("expected a pending update")
	}
	sync := domain.SessionGitOptions{SyncRepos: true}
	projects := []domain.ProjectRef{p}
	worktrees, rollback, err := ins.PrepareSessionProjects(t.Context(), t.TempDir(), projects, "feat/task", sync)
	if err != nil {
		t.Fatal(err)
	}
	if got := runGitCmd(t, worktrees[0].CanonicalPath, "rev-parse", "HEAD"); got != want {
		t.Fatalf("worktree HEAD = %s want %s", got, want)
	}
	if got := runGitCmd(t, p.CanonicalPath, "rev-parse", "HEAD"); got != before {
		t.Fatalf("primary moved to %s", got)
	}
	rollback()
	if branch := runGitCmd(t, p.CanonicalPath, "branch", "--list", "feat/task"); strings.Contains(branch, "feat/task") {
		t.Fatalf("rollback left %s", branch)
	}
	_, _, err = ins.PrepareSessionProjects(t.Context(), t.TempDir(), projects, "", sync)
	if err != nil {
		t.Fatal(err)
	}
	if got := runGitCmd(t, p.CanonicalPath, "rev-parse", "HEAD"); got != want {
		t.Fatalf("primary HEAD = %s want %s", got, want)
	}
}

func assertSessionError(t *testing.T, err error, path, reason string) string {
	t.Helper()
	var got *domain.ProjectPreparationError
	if !errors.As(err, &got) || got.Path != path || got.Reason != reason || !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("want %s for %s, got %#v", reason, path, err)
	}
	return got.Ref
}

func TestSessionGitRemoteTask(t *testing.T) {
	ins := workspace.New(t.TempDir())
	p, remote := sessionRepo(t, ins)
	runGitCmd(t, remote, "checkout", "-b", "main-fix")
	runGitCmd(t, remote, "commit", "--allow-empty", "-m", "existing task")
	want := runGitCmd(t, remote, "rev-parse", "HEAD")
	const ref = "refs/remotes/origin/main-fix"
	opts := domain.SessionGitOptions{SyncRepos: true}
	prepare := func() ([]domain.ProjectRef, func(), error) {
		return ins.PrepareSessionProjects(t.Context(), t.TempDir(), []domain.ProjectRef{p}, "main-fix", opts)
	}
	_, _, err := prepare()
	if got := assertSessionError(t, err, p.CanonicalPath, "remote_exists"); got != ref {
		t.Fatalf("offered %q", got)
	}
	opts.BaseByProject = map[string]string{p.CanonicalPath: ref}
	wt, rollback, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	if got := runGitCmd(t, wt[0].CanonicalPath, "rev-parse", "HEAD"); got != want {
		t.Fatalf("wrong commit %s", got)
	}
	got, err := ins.ProjectBranches(t.Context(), wt[0].CanonicalPath)
	if err != nil || got.Current != "main-fix" || got.Upstream != ref {
		t.Fatalf("tracking = %+v, %v", got, err)
	}
	_, _, err = prepare()
	if domain.ConflictReasonOf(err) != domain.ConflictReasonWorktreeBranchBusy {
		t.Fatalf("expected busy task, got %v", err)
	}
	rollback()
	runGitCmd(t, remote, "checkout", "main")
	runGitCmd(t, remote, "branch", "-D", "main-fix")
	_, _, err = prepare()
	assertSessionError(t, err, p.CanonicalPath, "base_missing")
}

func TestSessionGitLocalState(t *testing.T) {
	ins := workspace.New(t.TempDir())
	p, remote := sessionRepo(t, ins)
	dir := p.CanonicalPath
	opts := domain.SessionGitOptions{SyncRepos: true}
	prepare := func(task string) ([]domain.ProjectRef, func(), error) {
		return ins.PrepareSessionProjects(t.Context(), t.TempDir(), []domain.ProjectRef{p}, task, opts)
	}
	if err := os.WriteFile(filepath.Join(dir, "pending"), []byte("leave me alone"), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, err := prepare("")
	assertSessionError(t, err, dir, "dirty")
	_, rollback, err := prepare("feat/work")
	if err != nil {
		t.Fatal(err)
	}
	rollback()
	if data, err := os.ReadFile(filepath.Join(dir, "pending")); err != nil || string(data) != "leave me alone" {
		t.Fatalf("pending file = %q, %v", data, err)
	}
	if err := os.Remove(filepath.Join(dir, "pending")); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, dir, "commit", "--allow-empty", "-m", "local")
	local := runGitCmd(t, dir, "rev-parse", "HEAD")
	for _, task := range []string{"", "feat/work"} {
		_, _, err := prepare(task)
		assertSessionError(t, err, dir, "diverged")
	}
	opts.BaseByProject = map[string]string{dir: "refs/remotes/origin/main"}
	worktrees, rollback, err := prepare("feat/work")
	if err != nil {
		t.Fatal(err)
	}
	if got := runGitCmd(t, worktrees[0].CanonicalPath, "rev-parse", "HEAD"); got != runGitCmd(t, remote, "rev-parse", "HEAD") {
		t.Fatalf("wrong remote base %s", got)
	}
	rollback()
	if got := runGitCmd(t, dir, "rev-parse", "HEAD"); got != local {
		t.Fatalf("moved local commit %s", got)
	}

	runGitCmd(t, dir, "remote", "set-url", "origin", "file:///not-allowed")
	opts.BaseByProject = nil
	_, _, err = prepare("feat/work")
	assertSessionError(t, err, dir, "fetch_failed")
	opts.BaseByProject = map[string]string{dir: "refs/heads/main"}
	worktrees, rollback, err = prepare("feat/work")
	if err != nil {
		t.Fatal(err)
	}
	if got := runGitCmd(t, worktrees[0].CanonicalPath, "rev-parse", "HEAD"); got != local {
		t.Fatalf("wrong local base %s", got)
	}
	rollback()
	opts.BaseByProject = map[string]string{dir: "refs/remotes/origin/main"}
	opts.SyncRepos = false
	worktrees, rollback, err = prepare("feat/work")
	if err != nil {
		t.Fatal(err)
	}
	if got := runGitCmd(t, worktrees[0].CanonicalPath, "rev-parse", "HEAD"); got != runGitCmd(t, remote, "rev-parse", "HEAD") {
		t.Fatalf("wrong offline base %s", got)
	}
	rollback()
}

func TestSessionGitMixedProjects(t *testing.T) {
	ins := workspace.New(t.TempDir())
	p, remote := sessionRepo(t, ins)
	second := filepath.Join(t.TempDir(), "other")
	initTestRepo(t, second)
	other, err := ins.CanonicalizeProject(second)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := ins.CanonicalizeProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := domain.SessionGitOptions{SyncRepos: true}
	prepare := func(task string) ([]domain.ProjectRef, func(), error) {
		return ins.PrepareSessionProjects(t.Context(), t.TempDir(), []domain.ProjectRef{p, other, notes}, task, opts)
	}
	before := runGitCmd(t, p.CanonicalPath, "rev-parse", "HEAD")
	for _, task := range []string{"feat/work", ""} {
		_, _, err := prepare(task)
		assertSessionError(t, err, other.CanonicalPath, "no_upstream")
		if got := runGitCmd(t, p.CanonicalPath, "rev-parse", "HEAD"); got != before {
			t.Fatalf("partial update %s", got)
		}
		branches, err := ins.ProjectBranches(t.Context(), p.CanonicalPath)
		if err != nil || slices.Contains(branches.Branches, "refs/heads/feat/work") {
			t.Fatalf("partial branches = %+v, %v", branches, err)
		}
	}
	runGitCmd(t, second, "branch", "feat/work")
	worktrees, rollback, err := prepare("feat/work")
	if err != nil {
		t.Fatal(err)
	}
	if len(worktrees) != 3 || worktrees[2] != notes {
		t.Fatalf("unexpected projects %+v", worktrees)
	}
	if got := runGitCmd(t, worktrees[0].CanonicalPath, "rev-parse", "HEAD"); got != runGitCmd(t, remote, "rev-parse", "HEAD") {
		t.Fatalf("wrong remote base %s", got)
	}
	rollback()
	if !strings.Contains(runGitCmd(t, second, "branch", "--list", "feat/work"), "feat/work") {
		t.Fatal("preexisting branch removed")
	}
	opts.BaseByProject = map[string]string{other.CanonicalPath: "skip"}
	if _, _, err := prepare(""); err != nil {
		t.Fatal(err)
	}
	if got := runGitCmd(t, p.CanonicalPath, "rev-parse", "HEAD"); got != runGitCmd(t, remote, "rev-parse", "HEAD") {
		t.Fatalf("skip prevented update %s", got)
	}
}

func TestSessionGitRejectsUnsafeConfigAndRefs(t *testing.T) {
	ins := workspace.New(t.TempDir())
	p, _ := sessionRepo(t, ins)
	dir := p.CanonicalPath
	opts := domain.SessionGitOptions{SyncRepos: true}
	prepare := func() error {
		_, _, err := ins.PrepareSessionProjects(t.Context(), t.TempDir(), []domain.ProjectRef{p}, "feat/safe", opts)
		return err
	}
	for _, ref := range []string{"HEAD", "refs/tags/foo", "refs/heads/main^", "refs/remotes/origin/main:refs/heads/main", "-u", "skip"} {
		opts.BaseByProject = map[string]string{dir: ref}
		if err := prepare(); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("base %q accepted: %v", ref, err)
		}
	}
	opts.BaseByProject = nil
	marker := filepath.Join(t.TempDir(), "marker")
	runGitCmd(t, dir, "config", "core.sshCommand", "touch "+marker)
	runGitCmd(t, dir, "config", "remote.origin.uploadpack", "touch "+marker)
	runGitCmd(t, dir, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	runGitCmd(t, dir, "config", "core.hooksPath", filepath.Dir(marker))
	if err := os.WriteFile(filepath.Join(filepath.Dir(marker), "post-checkout"), []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := prepare(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local config executed or stat failed: %v", err)
	}
}

func TestSessionGitAheadAndInterrupted(t *testing.T) {
	ins := workspace.New(t.TempDir())
	p, _ := sessionRepo(t, ins)
	opts := domain.SessionGitOptions{SyncRepos: true}
	prepare := func(task string) error {
		_, _, err := ins.PrepareSessionProjects(t.Context(), t.TempDir(), []domain.ProjectRef{p}, task, opts)
		return err
	}
	if err := prepare(""); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, p.CanonicalPath, "commit", "--allow-empty", "-m", "unpushed")
	sha := runGitCmd(t, p.CanonicalPath, "rev-parse", "HEAD")
	assertSessionError(t, prepare("feat/work"), p.CanonicalPath, "ahead")
	if err := prepare(""); err != nil {
		t.Fatal(err)
	}
	if got := runGitCmd(t, p.CanonicalPath, "rev-parse", "HEAD"); got != sha {
		t.Fatalf("rewrote unpushed commit %s", got)
	}
	if err := os.Mkdir(filepath.Join(p.CanonicalPath, ".git", "rebase-merge"), 0700); err != nil {
		t.Fatal(err)
	}
	assertSessionError(t, prepare(""), p.CanonicalPath, "dirty")
}

func TestSessionGitPartialFastForward(t *testing.T) {
	ins := workspace.New(t.TempDir())
	first, remote := sessionRepo(t, ins)
	secondPath := filepath.Join(t.TempDir(), "copy")
	runGitCmd(t, first.CanonicalPath, "clone", first.CanonicalPath, secondPath)
	runGitCmd(t, secondPath, "remote", "set-url", "origin", "git@example.invalid:repo.git")
	second, err := ins.CanonicalizeProject(secondPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remote, "settings"), []byte("server"), 0600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, remote, "add", "settings")
	runGitCmd(t, remote, "commit", "-m", "publish settings")
	if err := os.WriteFile(filepath.Join(secondPath, "settings"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secondPath, ".git", "info", "exclude"), []byte("settings\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, err = ins.PrepareSessionProjects(t.Context(), t.TempDir(), []domain.ProjectRef{first, second}, "", domain.SessionGitOptions{SyncRepos: true})
	var fail *domain.ProjectPreparationError
	if !errors.As(err, &fail) || fail.Path != second.CanonicalPath || fail.Reason != "update_failed" || !slices.Equal(fail.Updated, []string{first.CanonicalPath}) {
		t.Fatalf("unexpected partial result %#v", err)
	}
	for path, want := range map[string]string{first.CanonicalPath: "server", second.CanonicalPath: "private"} {
		data, err := os.ReadFile(filepath.Join(path, "settings"))
		if err != nil || string(data) != want {
			t.Fatalf("settings in %s = %q, %v", path, data, err)
		}
	}
}

func TestSessionGitMovedProjectAfterFastForward(t *testing.T) {
	secondPath := filepath.Join(t.TempDir(), "second")
	wrapper := filepath.Join(t.TempDir(), "git-wrapper")
	// Move the next checkout at the first merge, after both plans are ready.
	script := `#!/bin/sh
case " $* " in
  *' merge '*) mv '` + secondPath + `' '` + secondPath + `-moved' || exit 1 ;;
esac
exec git "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ins := workspace.New(t.TempDir(), workspace.WithGitBin(wrapper))
	first, remote := sessionRepo(t, ins)
	runGitCmd(t, first.CanonicalPath, "clone", first.CanonicalPath, secondPath)
	runGitCmd(t, secondPath, "remote", "set-url", "origin", "git@example.invalid:repo.git")
	second, err := ins.CanonicalizeProject(secondPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ins.PrepareSessionProjects(t.Context(), "", []domain.ProjectRef{first, second}, "", domain.SessionGitOptions{SyncRepos: true})
	var failure *domain.ProjectPreparationError
	if !errors.As(err, &failure) || failure.Path != second.CanonicalPath || failure.Reason != "changed" || !slices.Equal(failure.Updated, []string{first.CanonicalPath}) {
		t.Fatalf("missing partial update after move: %#v", err)
	}
	if runGitCmd(t, first.CanonicalPath, "rev-parse", "HEAD") != runGitCmd(t, remote, "rev-parse", "HEAD") {
		t.Fatal("first project was not updated")
	}
}

// Expire the request on its first context check after the real merge,
// independently of how long the machine takes to run the Git commands.
type mergeDeadline struct {
	context.Context
	marker string
	stop   context.CancelFunc
}

func (c mergeDeadline) Err() error {
	if _, err := os.Stat(c.marker); err == nil {
		c.stop()
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

func TestSessionGitDeadlineAfterMerge(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "git-wrapper")
	marker := filepath.Join(dir, "merged")
	script := `#!/bin/sh
git "$@" || exit $?
case " $* " in
  *' merge '*) touch '` + marker + `' ;;
esac
`
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ins := workspace.New(t.TempDir(), workspace.WithGitBin(wrapper))
	first, remote := sessionRepo(t, ins)
	secondPath := filepath.Join(dir, "second")
	runGitCmd(t, dir, "clone", first.CanonicalPath, secondPath)
	runGitCmd(t, secondPath, "remote", "set-url", "origin", "git@example.invalid:repo.git")
	second, err := ins.CanonicalizeProject(secondPath)
	if err != nil {
		t.Fatal(err)
	}
	before := runGitCmd(t, secondPath, "rev-parse", "HEAD")
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := mergeDeadline{parent, marker, cancel}
	_, _, err = ins.PrepareSessionProjects(ctx, "", []domain.ProjectRef{first, second}, "", domain.SessionGitOptions{SyncRepos: true})
	var failure *domain.ProjectPreparationError
	if !errors.As(err, &failure) || failure.Path != first.CanonicalPath || failure.Reason != "update_failed" || !slices.Equal(failure.Updated, []string{first.CanonicalPath}) {
		t.Fatalf("missing completed fast-forward at deadline: %#v", err)
	}
	if runGitCmd(t, first.CanonicalPath, "rev-parse", "HEAD") != runGitCmd(t, remote, "rev-parse", "HEAD") ||
		runGitCmd(t, secondPath, "rev-parse", "HEAD") != before {
		t.Fatal("only the first project should have advanced")
	}
}

func TestSessionGitPlanningDeadline(t *testing.T) {
	ins := workspace.New(t.TempDir())
	p, _ := sessionRepo(t, ins)
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	for _, task := range []string{"", "feat/task"} {
		_, _, err := ins.PrepareSessionProjects(ctx, t.TempDir(), []domain.ProjectRef{p}, task, domain.SessionGitOptions{SyncRepos: true})
		assertSessionError(t, err, p.CanonicalPath, "update_failed")
	}
}

func TestSessionGitConcurrentAndCanceled(t *testing.T) {
	ins := workspace.New(t.TempDir())
	p, _ := sessionRepo(t, ins)
	sshDir := t.TempDir()
	t.Setenv("PATH", sshDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	started := filepath.Join(sshDir, "started")
	if err := os.WriteFile(filepath.Join(sshDir, "ssh"), []byte("#!/bin/sh\ntouch '"+started+"'\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	prepare := func(ctx context.Context) error {
		_, _, err := ins.PrepareSessionProjects(ctx, "", []domain.ProjectRef{p}, "", domain.SessionGitOptions{SyncRepos: true})
		return err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- prepare(ctx) }()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-finished:
			t.Fatalf("unexpected preparation result %v", err)
		case <-ctx.Done():
			t.Fatal("SSH did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	assertSessionError(t, prepare(ctx), p.CanonicalPath, "changed")
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled fetch returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled fetch did not terminate")
	}
	if err := os.Remove(filepath.Join(sshDir, "ssh")); err != nil {
		t.Fatal(err)
	}
	if err := prepare(t.Context()); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
}

func TestDefaultWorktreeAndReadOnlyGitBlockHooksCoreWorktreeFiltersAndGPG(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)

	// 1. Default CreateSessionWorktrees (syncRepos=false) must neutralize hooks and reject unsafe config.
	t.Run("worktree create syncRepos=false blocks post-checkout hook and unsafe filter", func(t *testing.T) {
		p, _ := sessionRepo(t, ins)
		dir := p.CanonicalPath
		marker := filepath.Join(t.TempDir(), "hook-ran")
		hooksDir := filepath.Join(t.TempDir(), "hooks")
		if err := os.MkdirAll(hooksDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(hooksDir, "post-checkout"), []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		runGitCmd(t, dir, "config", "core.hooksPath", hooksDir)

		wts, rollback, err := ins.CreateSessionWorktrees(ctx, t.TempDir(), []domain.ProjectRef{p}, "feat/no-hooks")
		if err != nil {
			t.Fatalf("CreateSessionWorktrees with hooksPath: %v", err)
		}
		defer rollback()
		if len(wts) != 1 {
			t.Fatalf("worktrees = %+v, want 1", wts)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("post-checkout hook executed in default CreateSessionWorktrees: %v", err)
		}

		// Unsafe filter.* config must be rejected even with syncRepos=false.
		runGitCmd(t, dir, "config", "filter.evil.smudge", "touch '"+marker+"'")
		if _, _, err := ins.CreateSessionWorktrees(ctx, t.TempDir(), []domain.ProjectRef{p}, "feat/evil-filter"); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("expected ErrForbidden for filter.* config, got %v", err)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("filter command executed: %v", err)
		}
	})

	// 2. InspectWorkspace and LocalDiff reject core.worktree pointing at secret-files or foreign dirs.
	t.Run("core.worktree redirect to secret-files rejected in inspect and diff", func(t *testing.T) {
		p, _ := sessionRepo(t, ins)
		dir := p.CanonicalPath
		if err := ins.WriteSecretFile(ctx, "topsecret.secret", []byte("SUPER_SECRET_VALUE\n")); err != nil {
			t.Fatal(err)
		}
		secretDir, err := ins.SecretFilesDir()
		if err != nil {
			t.Fatal(err)
		}
		// Track a file with the same name as the secret file so git diff would expose its bytes if core.worktree were honored.
		if err := os.WriteFile(filepath.Join(dir, "topsecret.secret"), []byte("placeholder\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGitCmd(t, dir, "add", "topsecret.secret")
		runGitCmd(t, dir, "commit", "-m", "add placeholder")
		runGitCmd(t, dir, "config", "core.worktree", secretDir)

		view, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{p})
		if err != nil {
			t.Fatalf("InspectWorkspace: %v", err)
		}
		if len(view.Projects) != 1 || view.Projects[0].Error == "" {
			t.Fatalf("expected InspectWorkspace project error for core.worktree, got %+v", view.Projects)
		}
		diff, err := ins.LocalDiff(ctx, []domain.ProjectRef{p}, domain.DiffOpts{Mode: domain.DiffModeWorking})
		if err != nil && !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("unexpected LocalDiff error: %v", err)
		}
		for _, f := range diff.Files {
			if strings.Contains(f.Patch, "SUPER_SECRET_VALUE") {
				t.Fatalf("core.worktree leaked secret file contents via LocalDiff: %+v", f)
			}
		}
		if err == nil && len(diff.Files) != 0 {
			t.Fatalf("expected no diff files when core.worktree is configured, got %+v", diff.Files)
		}
	})

	// 3. Read-only LocalDiff must reject filter.* and include.path, and must not run gpg.program on git log.
	t.Run("read-only diff blocks filter, include.path, and log.showSignature gpg.program", func(t *testing.T) {
		p, _ := sessionRepo(t, ins)
		dir := p.CanonicalPath
		marker := filepath.Join(t.TempDir(), "gpg-ran")
		fakeGPG := filepath.Join(t.TempDir(), "fake-gpg.sh")
		if err := os.WriteFile(fakeGPG, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		runGitCmd(t, dir, "checkout", "-b", "feat/signed")
		if err := os.WriteFile(filepath.Join(dir, "signed.txt"), []byte("hello\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGitCmd(t, dir, "add", "signed.txt")
		runGitCmd(t, dir, "commit", "-m", "branch commit")
		runGitCmd(t, dir, "config", "log.showSignature", "true")
		runGitCmd(t, dir, "config", "gpg.program", fakeGPG)

		if _, err := ins.LocalDiff(ctx, []domain.ProjectRef{p}, domain.DiffOpts{Mode: domain.DiffModeCommits}); err != nil {
			t.Fatalf("LocalDiff commits mode with gpg.program config: %v", err)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("gpg.program was executed during LocalDiff: %v", err)
		}

		// Adding include.path must be rejected fail-closed.
		runGitCmd(t, dir, "config", "include.path", "/dev/null")
		view, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{p})
		if err != nil {
			t.Fatalf("InspectWorkspace: %v", err)
		}
		if len(view.Projects) != 1 || view.Projects[0].Error == "" {
			t.Fatalf("expected InspectWorkspace error for include.path, got %+v", view.Projects)
		}
	})
}

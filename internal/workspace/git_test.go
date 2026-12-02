package workspace_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"LC_ALL=C",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGitCmd(t, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("line1\nline2\n"), 0o600); err != nil {
		t.Fatalf("write base.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "remove-me.txt"), []byte("bye\n"), 0o600); err != nil {
		t.Fatalf("write remove-me.txt: %v", err)
	}
	runGitCmd(t, dir, "add", ".")
	runGitCmd(t, dir, "commit", "-m", "initial commit")
}

func TestWorkspaceUsesOnlyLocalGitSettings(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "repo")
	initTestRepo(t, repoDir)
	runGitCmd(t, repoDir, "config", "core.filemode", "true")
	settings := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(settings, []byte("[core]\n\tfilemode = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, "config", "include.path", settings)
	if err := os.Chmod(filepath.Join(repoDir, "base.txt"), 0o700); err != nil {
		t.Fatal(err)
	}

	i := workspace.New(t.TempDir())
	ref, err := i.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	projects := []domain.ProjectRef{ref}
	view, err := i.InspectWorkspace(context.Background(), projects)
	if err != nil {
		t.Fatal(err)
	}
	if status := view.Projects[0]; status.Error != "" || status.Branch != "main" || status.HeadSHA == "" || status.UnstagedCount != 1 {
		t.Fatalf("want repository status with the executable-bit change, got %+v", status)
	}

	diff, err := i.LocalDiff(context.Background(), projects, domain.DiffOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Files) != 1 || diff.Files[0].Path != "base.txt" || !strings.Contains(diff.Files[0].Patch, "new mode 100755") {
		t.Fatalf("want executable-bit patch, got %+v", diff.Files)
	}
}

func TestCanonicalizeAndInspectRepoAndLinkedWorktree(t *testing.T) {
	ctx := context.Background()
	ins := workspace.New(t.TempDir())

	// 1. Regular repo.
	repoDir := filepath.Join(t.TempDir(), "main-repo")
	initTestRepo(t, repoDir)

	// Stage one file, modify one file unstaged, add one untracked file.
	if err := os.WriteFile(filepath.Join(repoDir, "staged.txt"), []byte("staged\n"), 0o600); err != nil {
		t.Fatalf("write staged.txt: %v", err)
	}
	runGitCmd(t, repoDir, "add", "staged.txt")
	if err := os.WriteFile(filepath.Join(repoDir, "base.txt"), []byte("line1\nline2-edited\n"), 0o600); err != nil {
		t.Fatalf("edit base.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "untracked.txt"), []byte("new-untracked\n"), 0o600); err != nil {
		t.Fatalf("write untracked.txt: %v", err)
	}

	// Canonicalize through a symlink to verify symlink resolution.
	repoSymlink := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(repoDir, repoSymlink); err != nil {
		t.Fatalf("symlink repo: %v", err)
	}
	repoRef, err := ins.CanonicalizeProject(repoSymlink)
	if err != nil {
		t.Fatalf("CanonicalizeProject(repo): %v", err)
	}
	if repoRef.Kind != domain.ProjectKindRepo {
		t.Fatalf("repoRef.Kind = %q, want %q", repoRef.Kind, domain.ProjectKindRepo)
	}
	if repoRef.Name != "main-repo" {
		t.Fatalf("repoRef.Name = %q, want main-repo", repoRef.Name)
	}

	// 2. Linked worktree created via `git worktree add`.
	wtDir := filepath.Join(t.TempDir(), "wt-task")
	runGitCmd(t, repoDir, "worktree", "add", "-b", "agent-kit/PROJ-77", wtDir)

	if err := os.WriteFile(filepath.Join(wtDir, "wt-staged.txt"), []byte("wt-s\n"), 0o600); err != nil {
		t.Fatalf("write wt-staged.txt: %v", err)
	}
	runGitCmd(t, wtDir, "add", "wt-staged.txt")
	if err := os.WriteFile(filepath.Join(wtDir, "base.txt"), []byte("line1\nwt-edit\n"), 0o600); err != nil {
		t.Fatalf("edit wt base.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "wt-untracked.txt"), []byte("wt-u\n"), 0o600); err != nil {
		t.Fatalf("write wt-untracked.txt: %v", err)
	}

	wtRef, err := ins.CanonicalizeProject(wtDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(worktree): %v", err)
	}
	if wtRef.Kind != domain.ProjectKindWorktree {
		t.Fatalf("wtRef.Kind = %q, want %q", wtRef.Kind, domain.ProjectKindWorktree)
	}
	if wtRef.AgentKitTaskRef != "PROJ-77" {
		t.Fatalf("wtRef.AgentKitTaskRef = %q, want PROJ-77", wtRef.AgentKitTaskRef)
	}

	// 3. Plain directory with .agent-kit/task.json marker.
	plainDir := filepath.Join(t.TempDir(), "notes-dir")
	if err := os.MkdirAll(filepath.Join(plainDir, ".agent-kit"), 0o755); err != nil {
		t.Fatalf("mkdir plainDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(plainDir, ".agent-kit", "task.json"), []byte(`{"taskRef":"KIT-9"}`), 0o600); err != nil {
		t.Fatalf("write task.json: %v", err)
	}
	plainRef, err := ins.CanonicalizeProject(plainDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(plain): %v", err)
	}
	if plainRef.Kind != domain.ProjectKindDir || plainRef.AgentKitTaskRef != "KIT-9" {
		t.Fatalf("plainRef = %+v, want kind=dir taskRef=KIT-9", plainRef)
	}

	// 4. Broken/missing project to verify per-project error isolation.
	brokenRef := domain.ProjectRef{
		Name:          "missing-proj",
		CanonicalPath: filepath.Join(t.TempDir(), "does-not-exist"),
		Kind:          domain.ProjectKindRepo,
	}

	view, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{repoRef, wtRef, plainRef, brokenRef})
	if err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	if len(view.Projects) != 4 {
		t.Fatalf("InspectWorkspace returned %d projects, want 4", len(view.Projects))
	}

	// Check regular repo status.
	stRepo := view.Projects[0]
	if stRepo.Error != "" {
		t.Fatalf("repo status error: %s", stRepo.Error)
	}
	if stRepo.Branch != "main" || len(stRepo.HeadSHA) != 40 || !stRepo.Dirty ||
		stRepo.StagedCount != 1 || stRepo.UnstagedCount != 1 || stRepo.UntrackedCount != 1 {
		t.Fatalf("unexpected repo status: %+v", stRepo)
	}

	// Check linked worktree status.
	stWT := view.Projects[1]
	if stWT.Error != "" {
		t.Fatalf("worktree status error: %s", stWT.Error)
	}
	if stWT.Project.Kind != domain.ProjectKindWorktree || stWT.Branch != "agent-kit/PROJ-77" ||
		len(stWT.HeadSHA) != 40 || !stWT.Dirty ||
		stWT.StagedCount != 1 || stWT.UnstagedCount != 1 || stWT.UntrackedCount != 1 ||
		stWT.AgentKitTaskRef != "PROJ-77" {
		t.Fatalf("unexpected worktree status: %+v", stWT)
	}

	// Check plain dir status.
	stPlain := view.Projects[2]
	if stPlain.Error != "" || stPlain.Dirty || stPlain.Project.Kind != domain.ProjectKindDir || stPlain.AgentKitTaskRef != "KIT-9" {
		t.Fatalf("unexpected plain status: %+v", stPlain)
	}

	// Check broken project recorded an error without failing the batch.
	stBroken := view.Projects[3]
	if stBroken.Error == "" {
		t.Fatalf("expected error on missing project, got empty")
	}
}

func TestLocalDiffRegularRepoAndLinkedWorktree(t *testing.T) {
	ctx := context.Background()
	ins := workspace.New(t.TempDir())

	// Regular repo with staged, unstaged, deleted, and untracked files + outside symlink.
	repoDir := filepath.Join(t.TempDir(), "repo-main")
	initTestRepo(t, repoDir)

	// Staged new file.
	if err := os.WriteFile(filepath.Join(repoDir, "staged-new.txt"), []byte("hello staged\n"), 0o600); err != nil {
		t.Fatalf("write staged-new.txt: %v", err)
	}
	runGitCmd(t, repoDir, "add", "staged-new.txt")

	// Staged deletion.
	runGitCmd(t, repoDir, "rm", "remove-me.txt")

	// Unstaged modification.
	if err := os.WriteFile(filepath.Join(repoDir, "base.txt"), []byte("line1\nline2-changed\nline3\n"), 0o600); err != nil {
		t.Fatalf("edit base.txt: %v", err)
	}

	// Untracked nested text file.
	if err := os.MkdirAll(filepath.Join(repoDir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "sub", "fresh.txt"), []byte("fresh1\nfresh2\n"), 0o600); err != nil {
		t.Fatalf("write fresh.txt: %v", err)
	}

	// Untracked symlink pointing outside root -> MUST NOT leak secret content in LocalDiff.
	outsideSecret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("DO_NOT_LEAK_IN_DIFF\n"), 0o600); err != nil {
		t.Fatalf("write outsideSecret: %v", err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(repoDir, "escape-link.txt")); err != nil {
		t.Fatalf("symlink escape-link: %v", err)
	}

	// Linked worktree with its own staged, unstaged, and untracked changes.
	wtDir := filepath.Join(t.TempDir(), "repo-wt")
	runGitCmd(t, repoDir, "worktree", "add", "-b", "feat/worktree-diff", wtDir)

	if err := os.WriteFile(filepath.Join(wtDir, "wt-staged.go"), []byte("package wt\n"), 0o600); err != nil {
		t.Fatalf("write wt-staged.go: %v", err)
	}
	runGitCmd(t, wtDir, "add", "wt-staged.go")
	if err := os.WriteFile(filepath.Join(wtDir, "base.txt"), []byte("line1\nwt-line2\n"), 0o600); err != nil {
		t.Fatalf("edit wt base.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "wt-untracked.md"), []byte("# note\n"), 0o600); err != nil {
		t.Fatalf("write wt-untracked.md: %v", err)
	}

	repoRef, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(repo): %v", err)
	}
	wtRef, err := ins.CanonicalizeProject(wtDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(wt): %v", err)
	}

	projects := []domain.ProjectRef{repoRef, wtRef}

	// Full diff across both repo and linked worktree.
	diff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{})
	if err != nil {
		t.Fatalf("LocalDiff: %v", err)
	}

	findFile := func(files []domain.DiffFile, proj, p string, staged bool) *domain.DiffFile {
		for idx := range files {
			f := &files[idx]
			if f.ProjectName == proj && f.Path == p && f.Staged == staged {
				return f
			}
		}
		return nil
	}

	// Verify no leaked content from outside symlink.
	for _, f := range diff.Files {
		if strings.Contains(f.Patch, "DO_NOT_LEAK_IN_DIFF") {
			t.Fatalf("LocalDiff leaked outside symlink content in %+v", f)
		}
	}

	// Regular repo assertions.
	if f := findFile(diff.Files, "repo-main", "staged-new.txt", true); f == nil || f.Status != domain.DiffFileStatusAdded || f.Additions != 1 {
		t.Fatalf("missing/wrong staged-new.txt: %+v", f)
	}
	if f := findFile(diff.Files, "repo-main", "remove-me.txt", true); f == nil || f.Status != domain.DiffFileStatusDeleted || f.Deletions != 1 {
		t.Fatalf("missing/wrong remove-me.txt: %+v", f)
	}
	if f := findFile(diff.Files, "repo-main", "base.txt", false); f == nil || f.Status != domain.DiffFileStatusModified || f.Additions != 2 || f.Deletions != 1 {
		t.Fatalf("missing/wrong unstaged base.txt: %+v", f)
	}
	if f := findFile(diff.Files, "repo-main", "sub/fresh.txt", false); f == nil || f.Status != domain.DiffFileStatusUntracked || f.Additions != 2 || !strings.Contains(f.Patch, "+fresh1") {
		t.Fatalf("missing/wrong untracked sub/fresh.txt: %+v", f)
	}

	// Linked worktree assertions.
	if f := findFile(diff.Files, "repo-wt", "wt-staged.go", true); f == nil || f.Status != domain.DiffFileStatusAdded || f.Additions != 1 {
		t.Fatalf("missing/wrong worktree staged file: %+v", f)
	}
	if f := findFile(diff.Files, "repo-wt", "base.txt", false); f == nil || f.Status != domain.DiffFileStatusModified || f.Additions != 1 || f.Deletions != 1 {
		t.Fatalf("missing/wrong worktree unstaged file: %+v", f)
	}
	if f := findFile(diff.Files, "repo-wt", "wt-untracked.md", false); f == nil || f.Status != domain.DiffFileStatusUntracked || !strings.Contains(f.Patch, "+# note") {
		t.Fatalf("missing/wrong worktree untracked file: %+v", f)
	}

	// Project filter returns only worktree files.
	wtOnly, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: "repo-wt"})
	if err != nil {
		t.Fatalf("LocalDiff(project=repo-wt): %v", err)
	}
	if len(wtOnly.Files) != 3 {
		t.Fatalf("wtOnly files = %d, want 3: %+v", len(wtOnly.Files), wtOnly.Files)
	}
	for _, f := range wtOnly.Files {
		if f.ProjectName != "repo-wt" {
			t.Fatalf("unexpected project in filtered diff: %q", f.ProjectName)
		}
	}

	// Pagination with limit=2 traverses every item identically.
	var paged []domain.DiffFile
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 20 {
			t.Fatalf("pagination did not terminate")
		}
		res, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Cursor: cursor, Limit: 2})
		if err != nil {
			t.Fatalf("LocalDiff page %d: %v", pages, err)
		}
		if len(res.Files) > 2 {
			t.Fatalf("page %d exceeded limit 2: got %d", pages, len(res.Files))
		}
		paged = append(paged, res.Files...)
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	if len(paged) != len(diff.Files) {
		t.Fatalf("paginated total = %d, full total = %d", len(paged), len(diff.Files))
	}
	for idx := range diff.Files {
		if paged[idx].ProjectName != diff.Files[idx].ProjectName ||
			paged[idx].Path != diff.Files[idx].Path ||
			paged[idx].Staged != diff.Files[idx].Staged {
			t.Fatalf("pagination mismatch at %d: got %+v, want %+v", idx, paged[idx], diff.Files[idx])
		}
	}

	// Invalid cursor returns ErrBadRequest.
	if _, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Cursor: "not-a-number"}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("invalid cursor error = %v, want ErrBadRequest", err)
	}
}

func TestLocalDiffWorkspaceJSONTamperAndTruncation(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(
		dataDir,
		workspace.WithMaxFilePatchBytes(120),
		workspace.WithMaxDiffBytes(256),
	)

	sessionDir, err := ins.EnsureSessionDir("sess-diff-trust")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	repoA := filepath.Join(t.TempDir(), "repo-a")
	initTestRepo(t, repoA)
	if err := os.WriteFile(filepath.Join(repoA, "big.txt"), []byte(strings.Repeat("0123456789\n", 50)), 0o600); err != nil {
		t.Fatalf("write big.txt: %v", err)
	}

	evilRepo := filepath.Join(t.TempDir(), "evil-repo")
	initTestRepo(t, evilRepo)
	if err := os.WriteFile(filepath.Join(evilRepo, "secret.txt"), []byte("evil-secret\n"), 0o600); err != nil {
		t.Fatalf("write evil secret.txt: %v", err)
	}

	refA, err := ins.CanonicalizeProject(repoA)
	if err != nil {
		t.Fatalf("CanonicalizeProject(repoA): %v", err)
	}
	projects := []domain.ProjectRef{refA}

	if err := ins.SyncAgentManifest(sessionDir, projects); err != nil {
		t.Fatalf("SyncAgentManifest: %v", err)
	}

	// Tamper workspace.json to add evil-repo.
	tampered := map[string]any{
		"version": 1,
		"projects": []map[string]any{
			{"name": refA.Name, "canonicalPath": refA.CanonicalPath, "kind": "repo"},
			{"name": "evil-repo", "canonicalPath": evilRepo, "kind": "repo"},
		},
	}
	raw, _ := json.Marshal(tampered)
	if err := os.WriteFile(filepath.Join(sessionDir, "workspace.json"), raw, 0o600); err != nil {
		t.Fatalf("tamper workspace.json: %v", err)
	}

	// Filtering for tampered project name MUST fail with ErrForbidden.
	if _, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: "evil-repo"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("LocalDiff(project=evil-repo) error = %v, want ErrForbidden", err)
	}

	// Unfiltered LocalDiff ONLY inspects authorized projects and enforces truncation bounds.
	diff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{})
	if err != nil {
		t.Fatalf("LocalDiff: %v", err)
	}
	if len(diff.Files) != 1 || diff.Files[0].ProjectName != "repo-a" {
		t.Fatalf("expected only repo-a in diff, got %+v", diff.Files)
	}
	if !diff.Truncated || !diff.Files[0].Truncated {
		t.Fatalf("expected truncated diff for big.txt, got diff.Truncated=%v file.Truncated=%v", diff.Truncated, diff.Files[0].Truncated)
	}
	if len(diff.Files[0].Patch) > 120 {
		t.Fatalf("patch exceeded per-file cap 120: got %d", len(diff.Files[0].Patch))
	}
}

func TestLocalDiffRenamesBinarySpacesAndUnbornRepo(t *testing.T) {
	ctx := context.Background()
	ins := workspace.New(t.TempDir())

	// 1. Repo with rename, binary staged & untracked files, and filename containing spaces.
	repoDir := filepath.Join(t.TempDir(), "edge-repo")
	initTestRepo(t, repoDir)
	if err := os.WriteFile(filepath.Join(repoDir, "my file.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatalf("write spaced file: %v", err)
	}
	runGitCmd(t, repoDir, "add", "my file.txt")
	runGitCmd(t, repoDir, "commit", "-m", "add spaced file")

	// Staged rename.
	runGitCmd(t, repoDir, "mv", "base.txt", "renamed-base.txt")
	// Staged binary file.
	if err := os.WriteFile(filepath.Join(repoDir, "logo.bin"), []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}, 0o600); err != nil {
		t.Fatalf("write logo.bin: %v", err)
	}
	runGitCmd(t, repoDir, "add", "logo.bin")
	// Unstaged edit on file with spaces.
	if err := os.WriteFile(filepath.Join(repoDir, "my file.txt"), []byte("hello\nworld\n"), 0o600); err != nil {
		t.Fatalf("edit spaced file: %v", err)
	}
	// Untracked binary file.
	if err := os.WriteFile(filepath.Join(repoDir, "raw.dat"), []byte{0x00, 0xff, 0xfe, 0x01}, 0o600); err != nil {
		t.Fatalf("write raw.dat: %v", err)
	}

	ref, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}

	diff, err := ins.LocalDiff(ctx, []domain.ProjectRef{ref}, domain.DiffOpts{})
	if err != nil {
		t.Fatalf("LocalDiff(edge-repo): %v", err)
	}

	var sawRename, sawStagedBin, sawSpaced, sawUntrackedBin bool
	for _, f := range diff.Files {
		switch {
		case f.Path == "renamed-base.txt" && f.OldPath == "base.txt" && f.Status == domain.DiffFileStatusRenamed && f.Staged:
			sawRename = true
		case f.Path == "logo.bin" && f.Binary && f.Staged && f.Status == domain.DiffFileStatusAdded:
			sawStagedBin = true
		case f.Path == "my file.txt" && !f.Staged && f.Status == domain.DiffFileStatusModified && f.Additions == 1:
			sawSpaced = true
		case f.Path == "raw.dat" && f.Binary && !f.Staged && f.Status == domain.DiffFileStatusUntracked:
			sawUntrackedBin = true
		}
	}
	if !sawRename || !sawStagedBin || !sawSpaced || !sawUntrackedBin {
		t.Fatalf("missing edge cases: rename=%v stagedBin=%v spaced=%v untrackedBin=%v; files=%+v",
			sawRename, sawStagedBin, sawSpaced, sawUntrackedBin, diff.Files)
	}

	// 2. Unborn repo (no commits yet) with staged file.
	unbornDir := filepath.Join(t.TempDir(), "unborn-repo")
	if err := os.MkdirAll(unbornDir, 0o755); err != nil {
		t.Fatalf("mkdir unborn: %v", err)
	}
	runGitCmd(t, unbornDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(unbornDir, "first.txt"), []byte("init\n"), 0o600); err != nil {
		t.Fatalf("write first.txt: %v", err)
	}
	runGitCmd(t, unbornDir, "add", "first.txt")

	unbornRef, err := ins.CanonicalizeProject(unbornDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(unborn): %v", err)
	}
	view, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{unbornRef})
	if err != nil {
		t.Fatalf("InspectWorkspace(unborn): %v", err)
	}
	if view.Projects[0].Error != "" || view.Projects[0].Branch != "main" || view.Projects[0].HeadSHA != "" || view.Projects[0].StagedCount != 1 {
		t.Fatalf("unexpected unborn status: %+v", view.Projects[0])
	}
	unbornDiff, err := ins.LocalDiff(ctx, []domain.ProjectRef{unbornRef}, domain.DiffOpts{})
	if err != nil {
		t.Fatalf("LocalDiff(unborn): %v", err)
	}
	if len(unbornDiff.Files) != 1 || unbornDiff.Files[0].Path != "first.txt" || !unbornDiff.Files[0].Staged || unbornDiff.Files[0].Status != domain.DiffFileStatusAdded {
		t.Fatalf("unexpected unborn diff: %+v", unbornDiff.Files)
	}
}

func TestForgedGitDirAndSymlinkRootSwapRejected(t *testing.T) {
	ctx := context.Background()
	ins := workspace.New(t.TempDir())

	// Foreign repository containing sensitive data that must never leak.
	foreignRepo := filepath.Join(t.TempDir(), "foreign-repo")
	initTestRepo(t, foreignRepo)
	if err := os.WriteFile(filepath.Join(foreignRepo, "secret.txt"), []byte("FOREIGN_SECRET\n"), 0o600); err != nil {
		t.Fatalf("write foreign secret: %v", err)
	}

	// Legitimate linked worktree of foreignRepo (to test both real worktree pass AND forging another worktree's gitdir).
	realWT := filepath.Join(t.TempDir(), "real-wt")
	runGitCmd(t, foreignRepo, "worktree", "add", "-b", "feat/real-wt", realWT)
	if err := os.WriteFile(filepath.Join(realWT, "wt-change.txt"), []byte("legit worktree change\n"), 0o600); err != nil {
		t.Fatalf("write wt-change.txt: %v", err)
	}

	// 1. Real git worktree passes CanonicalizeProject, InspectWorkspace, and LocalDiff cleanly.
	realWTRef, err := ins.CanonicalizeProject(realWT)
	if err != nil {
		t.Fatalf("CanonicalizeProject(real worktree): %v", err)
	}
	if realWTRef.Kind != domain.ProjectKindWorktree {
		t.Fatalf("realWTRef.Kind = %q, want worktree", realWTRef.Kind)
	}
	wtView, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{realWTRef})
	if err != nil {
		t.Fatalf("InspectWorkspace(real worktree): %v", err)
	}
	if len(wtView.Projects) != 1 || wtView.Projects[0].Error != "" || wtView.Projects[0].Branch != "feat/real-wt" || wtView.Projects[0].UntrackedCount != 1 {
		t.Fatalf("unexpected real worktree status: %+v", wtView.Projects)
	}
	wtDiff, err := ins.LocalDiff(ctx, []domain.ProjectRef{realWTRef}, domain.DiffOpts{})
	if err != nil {
		t.Fatalf("LocalDiff(real worktree): %v", err)
	}
	if len(wtDiff.Files) != 1 || wtDiff.Files[0].Path != "wt-change.txt" {
		t.Fatalf("unexpected real worktree diff: %+v", wtDiff.Files)
	}

	// 2. Forged .git file pointing directly at foreignRepo/.git (no reverse link / no commondir).
	forgedDir := filepath.Join(t.TempDir(), "forged-direct")
	if err := os.MkdirAll(forgedDir, 0o755); err != nil {
		t.Fatalf("mkdir forgedDir: %v", err)
	}
	// First attach cleanly as a plain dir, then forge .git afterward.
	forgedRef, err := ins.CanonicalizeProject(forgedDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(forgedDir before tamper): %v", err)
	}
	foreignGitDir := filepath.Join(foreignRepo, ".git")
	if err := os.WriteFile(filepath.Join(forgedDir, ".git"), []byte("gitdir: "+foreignGitDir+"\n"), 0o600); err != nil {
		t.Fatalf("write forged .git: %v", err)
	}

	if _, err := ins.CanonicalizeProject(forgedDir); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("CanonicalizeProject(forged .git) error = %v, want ErrForbidden", err)
	}
	if _, err := ins.LocalDiff(ctx, []domain.ProjectRef{forgedRef}, domain.DiffOpts{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("LocalDiff(forged .git) error = %v, want ErrForbidden", err)
	}
	forgedView, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{forgedRef})
	if err != nil {
		t.Fatalf("InspectWorkspace(forged .git): %v", err)
	}
	if forgedView.Projects[0].Error == "" || !strings.Contains(strings.ToLower(forgedView.Projects[0].Error), "forbidden") {
		t.Fatalf("expected forbidden status error for forged .git, got: %+v", forgedView.Projects[0])
	}
	if forgedView.Projects[0].Branch != "" || forgedView.Projects[0].HeadSHA != "" || forgedView.Projects[0].UntrackedCount != 0 {
		t.Fatalf("forged .git leaked foreign repo metadata: %+v", forgedView.Projects[0])
	}

	// 3. Forged .git pointing at another real worktree's admin dir (reverse gitdir points elsewhere).
	forgedOtherWT := filepath.Join(t.TempDir(), "forged-other-wt")
	if err := os.MkdirAll(forgedOtherWT, 0o755); err != nil {
		t.Fatalf("mkdir forgedOtherWT: %v", err)
	}
	realWTGitFile, err := os.ReadFile(filepath.Join(realWT, ".git"))
	if err != nil {
		t.Fatalf("read realWT .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(forgedOtherWT, ".git"), realWTGitFile, 0o600); err != nil {
		t.Fatalf("write forgedOtherWT .git: %v", err)
	}
	if _, err := ins.CanonicalizeProject(forgedOtherWT); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("CanonicalizeProject(forged other worktree) error = %v, want ErrForbidden", err)
	}

	// 4. Forged .git pointing at an attacker-controlled admin dir with fake commondir -> foreignRepo/.git.
	forgedFakeAdmin := filepath.Join(t.TempDir(), "forged-fake-admin")
	fakeGitAdminDir := filepath.Join(t.TempDir(), "fake-admin")
	if err := os.MkdirAll(forgedFakeAdmin, 0o755); err != nil {
		t.Fatalf("mkdir forgedFakeAdmin: %v", err)
	}
	if err := os.MkdirAll(fakeGitAdminDir, 0o755); err != nil {
		t.Fatalf("mkdir fakeGitAdminDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(forgedFakeAdmin, ".git"), []byte("gitdir: "+fakeGitAdminDir+"\n"), 0o600); err != nil {
		t.Fatalf("write forgedFakeAdmin .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fakeGitAdminDir, "commondir"), []byte(foreignGitDir+"\n"), 0o600); err != nil {
		t.Fatalf("write fake commondir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fakeGitAdminDir, "gitdir"), []byte(filepath.Join(forgedFakeAdmin, ".git")+"\n"), 0o600); err != nil {
		t.Fatalf("write fake gitdir: %v", err)
	}
	if _, err := ins.CanonicalizeProject(forgedFakeAdmin); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("CanonicalizeProject(forged fake admin) error = %v, want ErrForbidden", err)
	}

	// 5. Swapping a previously verified project root directory with a symlink is rejected with ErrForbidden.
	swapRepo := filepath.Join(t.TempDir(), "swap-repo")
	initTestRepo(t, swapRepo)
	swapRef, err := ins.CanonicalizeProject(swapRepo)
	if err != nil {
		t.Fatalf("CanonicalizeProject(swapRepo): %v", err)
	}
	if err := os.RemoveAll(swapRepo); err != nil {
		t.Fatalf("remove swapRepo: %v", err)
	}
	if err := os.Symlink(foreignRepo, swapRepo); err != nil {
		t.Fatalf("symlink swapRepo -> foreignRepo: %v", err)
	}

	if _, err := ins.LocalDiff(ctx, []domain.ProjectRef{swapRef}, domain.DiffOpts{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("LocalDiff(symlink-swapped root) error = %v, want ErrForbidden", err)
	}
	swapView, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{swapRef})
	if err != nil {
		t.Fatalf("InspectWorkspace(symlink-swapped root): %v", err)
	}
	if swapView.Projects[0].Error == "" || !strings.Contains(strings.ToLower(swapView.Projects[0].Error), "forbidden") {
		t.Fatalf("expected forbidden status error for symlink-swapped root, got: %+v", swapView.Projects[0])
	}
	if swapView.Projects[0].Branch != "" || swapView.Projects[0].HeadSHA != "" {
		t.Fatalf("symlink-swapped root leaked repo status: %+v", swapView.Projects[0])
	}
}

func TestGitUsesPrivateSnapshotDirectories(t *testing.T) {
	ctx := context.Background()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}

	repoDir := filepath.Join(t.TempDir(), "pinned-repo")
	initTestRepo(t, repoDir)
	if err := os.WriteFile(filepath.Join(repoDir, "base.txt"), []byte("line1\npinned-edit\n"), 0o600); err != nil {
		t.Fatalf("edit repo base.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "untracked.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatalf("write repo untracked.txt: %v", err)
	}

	wtDir := filepath.Join(t.TempDir(), "pinned-wt")
	runGitCmd(t, repoDir, "worktree", "add", "-b", "feat/pinned-wt", wtDir)
	if err := os.WriteFile(filepath.Join(wtDir, "wt-staged.txt"), []byte("staged\n"), 0o600); err != nil {
		t.Fatalf("write wt-staged.txt: %v", err)
	}
	runGitCmd(t, wtDir, "add", "wt-staged.txt")

	logFile := filepath.Join(t.TempDir(), "git-invocations.log")
	wrapperPath := filepath.Join(t.TempDir(), "git-wrapper.sh")
	wrapperScript := fmt.Sprintf(`#!/bin/sh
for arg; do
  case "$arg" in
    --git-dir=*) git_dir=${arg#--git-dir=} ;;
    --work-tree=*) work_tree=${arg#--work-tree=} ;;
  esac
done
if [ -n "$git_dir" ]; then
  commondir=
  if [ -f "$git_dir/commondir" ]; then commondir=$(cat "$git_dir/commondir"); fi
  printf '%%s|%%s|%%s|%%s\n' "$git_dir" "$work_tree" "$GIT_COMMON_DIR" "$commondir" >> %q
fi
exec %q "$@"
`, logFile, realGit)
	if err := os.WriteFile(wrapperPath, []byte(wrapperScript), 0o700); err != nil {
		t.Fatalf("write git wrapper: %v", err)
	}

	dataDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ins := workspace.New(dataDir, workspace.WithGitBin(wrapperPath))
	repoRef, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(repo): %v", err)
	}
	wtRef, err := ins.CanonicalizeProject(wtDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(wt): %v", err)
	}

	view, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{repoRef, wtRef})
	if err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	if len(view.Projects) != 2 || view.Projects[0].Error != "" || view.Projects[1].Error != "" {
		t.Fatalf("unexpected InspectWorkspace result: %+v", view.Projects)
	}
	if view.Projects[0].Branch != "main" || view.Projects[0].UnstagedCount != 1 || view.Projects[0].UntrackedCount != 1 {
		t.Fatalf("unexpected repo status: %+v", view.Projects[0])
	}
	if view.Projects[1].Branch != "feat/pinned-wt" || view.Projects[1].StagedCount != 1 {
		t.Fatalf("unexpected worktree status: %+v", view.Projects[1])
	}

	diff, err := ins.LocalDiff(ctx, []domain.ProjectRef{repoRef, wtRef}, domain.DiffOpts{})
	if err != nil {
		t.Fatalf("LocalDiff: %v", err)
	}
	if len(diff.Files) != 3 {
		t.Fatalf("LocalDiff files = %d, want 3: %+v", len(diff.Files), diff.Files)
	}

	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read invocation log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) < 6 {
		t.Fatalf("expected >= 6 git invocations, got %d:\n%s", len(lines), string(rawLog))
	}

	var sawRepo, sawWT bool
	for _, line := range lines {
		fields := strings.Split(line, "|")
		if len(fields) != 4 {
			t.Fatalf("invalid Git invocation record: %q", line)
		}
		gitDir, workTree, commonDir, commondir := fields[0], fields[1], fields[2], fields[3]
		snapshot := filepath.Dir(gitDir)
		if filepath.Dir(snapshot) != dataDir || gitDir != filepath.Join(snapshot, "git") || workTree != filepath.Join(snapshot, "work") {
			t.Fatalf("Git did not use private snapshot paths: %q", line)
		}
		switch {
		case commonDir == "" && commondir == "":
			sawRepo = true
		case commonDir == filepath.Join(snapshot, "common") && commondir == "../common":
			sawWT = true
		default:
			t.Fatalf("Git did not use the private common directory: %q", line)
		}
	}
	if !sawRepo || !sawWT {
		t.Fatalf("expected private snapshots for both repo (%v) and worktree (%v):\n%s", sawRepo, sawWT, string(rawLog))
	}
}

func TestMidExecutionSwapDiscardsStdoutAndReturnsForbidden(t *testing.T) {
	ctx := context.Background()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}

	t.Run("root swapped during git execution", func(t *testing.T) {
		foreignRepo := filepath.Join(t.TempDir(), "foreign-repo")
		initTestRepo(t, foreignRepo)
		runGitCmd(t, foreignRepo, "checkout", "-b", "evil-branch")
		if err := os.WriteFile(filepath.Join(foreignRepo, "secret.txt"), []byte("FOREIGN_SECRET\n"), 0o600); err != nil {
			t.Fatalf("write foreign secret: %v", err)
		}

		repoDir := filepath.Join(t.TempDir(), "target-repo")
		initTestRepo(t, repoDir)
		if err := os.WriteFile(filepath.Join(repoDir, "base.txt"), []byte("line1\nlocal-change\n"), 0o600); err != nil {
			t.Fatalf("edit base.txt: %v", err)
		}

		movedDir := filepath.Join(t.TempDir(), "moved-repo")
		markerFile := filepath.Join(t.TempDir(), "swapped.marker")
		branchOutFile := filepath.Join(t.TempDir(), "observed-branch.txt")

		// Swap after the snapshot is prepared. Git must see the original branch
		// in the snapshot and the inspector must discard the result.
		wrapperPath := filepath.Join(t.TempDir(), "swap-root-git.sh")
		wrapperScript := fmt.Sprintf(`#!/bin/sh
case "$*" in *--git-dir=*) ;; *) exec %q "$@" ;; esac
if [ ! -f %q ]; then
  touch %q
  mv %q %q
  ln -s %q %q
fi
out=$(%q "$@")
rc=$?
if [ "$*" != "${*#*symbolic-ref*}" ]; then
  printf '%%s' "$out" > %q
fi
printf '%%s\n' "$out"
exit $rc
`, realGit, markerFile, markerFile, repoDir, movedDir, foreignRepo, repoDir, realGit, branchOutFile)
		if err := os.WriteFile(wrapperPath, []byte(wrapperScript), 0o700); err != nil {
			t.Fatalf("write wrapper: %v", err)
		}

		ins := workspace.New(t.TempDir(), workspace.WithGitBin(wrapperPath))
		ref, err := ins.CanonicalizeProject(repoDir)
		if err != nil {
			t.Fatalf("CanonicalizeProject: %v", err)
		}

		view, err := ins.InspectWorkspace(ctx, []domain.ProjectRef{ref})
		if err != nil {
			t.Fatalf("InspectWorkspace: %v", err)
		}
		if len(view.Projects) != 1 || !strings.Contains(strings.ToLower(view.Projects[0].Error), "forbidden") {
			t.Fatalf("expected forbidden error on mid-exec root swap, got: %+v", view.Projects)
		}
		if view.Projects[0].Branch != "" || view.Projects[0].HeadSHA != "" || view.Projects[0].Dirty {
			t.Fatalf("mid-exec root swap leaked status: %+v", view.Projects[0])
		}
		observed, err := os.ReadFile(branchOutFile)
		if err != nil {
			t.Fatalf("read observed branch: %v", err)
		}
		if strings.TrimSpace(string(observed)) != "main" {
			t.Fatalf("Git should have read original branch 'main' even after path swap, got %q", string(observed))
		}

		// Restore and test LocalDiff mid-execution swap as well.
		if err := os.Remove(repoDir); err != nil {
			t.Fatalf("remove symlink: %v", err)
		}
		if err := os.Rename(movedDir, repoDir); err != nil {
			t.Fatalf("restore repoDir: %v", err)
		}
		if err := os.Remove(markerFile); err != nil {
			t.Fatalf("remove marker: %v", err)
		}

		diff, err := ins.LocalDiff(ctx, []domain.ProjectRef{ref}, domain.DiffOpts{})
		if !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("LocalDiff mid-exec root swap error = %v, want ErrForbidden", err)
		}
		if len(diff.Files) != 0 {
			t.Fatalf("LocalDiff mid-exec root swap must discard files, got: %+v", diff.Files)
		}
	})

	t.Run("gitdir swapped during git execution", func(t *testing.T) {
		foreignRepo := filepath.Join(t.TempDir(), "foreign-gitdir-repo")
		initTestRepo(t, foreignRepo)

		repoDir := filepath.Join(t.TempDir(), "target-gitdir-repo")
		initTestRepo(t, repoDir)
		if err := os.WriteFile(filepath.Join(repoDir, "base.txt"), []byte("line1\nchanged\n"), 0o600); err != nil {
			t.Fatalf("edit base.txt: %v", err)
		}

		targetGitDir := filepath.Join(repoDir, ".git")
		movedGitDir := filepath.Join(t.TempDir(), "moved-gitdir")
		foreignGitDir := filepath.Join(foreignRepo, ".git")
		markerFile := filepath.Join(t.TempDir(), "gitdir-swapped.marker")

		wrapperPath := filepath.Join(t.TempDir(), "swap-gitdir-git.sh")
		wrapperScript := fmt.Sprintf(`#!/bin/sh
case "$*" in *--git-dir=*) ;; *) exec %q "$@" ;; esac
if [ ! -f %q ]; then
  touch %q
  mv %q %q
  ln -s %q %q
fi
exec %q "$@"
`, realGit, markerFile, markerFile, targetGitDir, movedGitDir, foreignGitDir, targetGitDir, realGit)
		if err := os.WriteFile(wrapperPath, []byte(wrapperScript), 0o700); err != nil {
			t.Fatalf("write wrapper: %v", err)
		}

		ins := workspace.New(t.TempDir(), workspace.WithGitBin(wrapperPath))
		ref, err := ins.CanonicalizeProject(repoDir)
		if err != nil {
			t.Fatalf("CanonicalizeProject: %v", err)
		}

		diff, err := ins.LocalDiff(ctx, []domain.ProjectRef{ref}, domain.DiffOpts{})
		if !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("LocalDiff mid-exec gitdir swap error = %v, want ErrForbidden", err)
		}
		if len(diff.Files) != 0 {
			t.Fatalf("LocalDiff mid-exec gitdir swap must discard files, got: %+v", diff.Files)
		}
	})
}

func TestStreamingLocalDiffPaginationAndBudget(t *testing.T) {
	ctx := context.Background()
	repoDir := filepath.Join(t.TempDir(), "large-repo")
	initTestRepo(t, repoDir)

	// Prepare 5 tracked files (~200 KiB each) and commit them, then modify all 5 (unstaged).
	const (
		numTracked   = 5
		numUntracked = 50
		fileSize     = 200 << 10 // 200 KiB per file -> > 10 MiB total across 55 files
	)
	line200 := strings.Repeat("a", 199) + "\n"
	basePayload := strings.Repeat(line200, fileSize/len(line200))
	modPayload := "MODIFIED-HEADER\n" + basePayload[len(line200):]

	for idx := 0; idx < numTracked; idx++ {
		name := fmt.Sprintf("tracked-%02d.txt", idx)
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(basePayload), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-m", "add tracked large files")

	// Modify tracked files (unstaged) and create 50 large untracked files (~200 KiB each).
	for idx := 0; idx < numTracked; idx++ {
		name := fmt.Sprintf("tracked-%02d.txt", idx)
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(modPayload), 0o600); err != nil {
			t.Fatalf("modify %s: %v", name, err)
		}
	}
	for idx := 0; idx < numUntracked; idx++ {
		name := fmt.Sprintf("untracked-%02d.txt", idx)
		content := fmt.Sprintf("untracked-file-%02d\n", idx) + basePayload
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	const maxBudget = 512 << 10 // 512 KiB budget across >10 MiB of files
	ins := workspace.New(
		t.TempDir(),
		workspace.WithMaxFilePatchBytes(256<<10),
		workspace.WithMaxDiffBytes(maxBudget),
	)
	ref, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{ref}

	// 1. Page 1 with limit=3 hits the 512 KiB budget (or limit=3 for small tracked deltas) and returns quickly.
	start := time.Now()
	page1, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Limit: 3})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("LocalDiff page 1: %v", err)
	}
	if len(page1.Files) != 3 {
		t.Fatalf("page1 len = %d, want 3 (small tracked diffs fit within budget)", len(page1.Files))
	}
	if page1.NextCursor != "3" {
		t.Fatalf("page1 NextCursor = %q, want \"3\"", page1.NextCursor)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("page1 took too long (%s); expected streaming skip without reading all 50 untracked files", elapsed)
	}

	// 2. Jumping into the large untracked files (cursor="5", limit=3) hits maxDiffBytes (512 KiB)
	// because each untracked file's patch is ~200 KiB: 2 fit (~400 KiB), 3rd exceeds 512 KiB -> Truncated=true, NextCursor="7".
	start = time.Now()
	uPage, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Cursor: "5", Limit: 3})
	elapsed = time.Since(start)
	if err != nil {
		t.Fatalf("LocalDiff untracked page: %v", err)
	}
	if len(uPage.Files) != 2 {
		t.Fatalf("uPage len = %d, want 2 within 512 KiB budget", len(uPage.Files))
	}
	if !uPage.Truncated {
		t.Fatalf("expected uPage.Truncated=true when 3rd file exceeds 512 KiB budget")
	}
	if uPage.NextCursor != "7" {
		t.Fatalf("uPage.NextCursor = %q, want \"7\"", uPage.NextCursor)
	}
	totalPatchBytes := 0
	for _, f := range uPage.Files {
		totalPatchBytes += len(f.Patch)
	}
	if totalPatchBytes > maxBudget {
		t.Fatalf("uPage patch bytes = %d, exceeded budget %d", totalPatchBytes, maxBudget)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("uPage took too long (%s); expected streaming skip", elapsed)
	}

	// 3. Full cursor traversal covers every single file (5 tracked + 50 untracked = 55) with no duplicates or gaps.
	seen := make(map[string]bool, numTracked+numUntracked)
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 100 {
			t.Fatalf("streaming pagination did not terminate")
		}
		res, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Cursor: cursor, Limit: 3})
		if err != nil {
			t.Fatalf("LocalDiff cursor=%q: %v", cursor, err)
		}
		if len(res.Files) == 0 || len(res.Files) > 3 {
			t.Fatalf("page %d (cursor=%q) unexpected len %d", pages, cursor, len(res.Files))
		}
		pageBytes := 0
		for _, f := range res.Files {
			pageBytes += len(f.Patch)
			if seen[f.Path] {
				t.Fatalf("duplicate file %q returned across cursor pagination (cursor=%q)", f.Path, cursor)
			}
			seen[f.Path] = true
		}
		if pageBytes > maxBudget {
			t.Fatalf("page %d (cursor=%q) exceeded byte budget: %d > %d", pages, cursor, pageBytes, maxBudget)
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	if len(seen) != numTracked+numUntracked {
		t.Fatalf("covered %d files across %d pages, want %d", len(seen), pages, numTracked+numUntracked)
	}
}

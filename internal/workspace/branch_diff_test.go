package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestValidateGitRef(t *testing.T) {
	valid := []string{
		"HEAD",
		"main",
		"origin/main",
		"release/1.2.3",
		"feat/daily-driver_v2",
		"0123456789abcdef0123456789abcdef01234567",
	}
	for _, ref := range valid {
		if err := ValidateGitRef(ref); err != nil {
			t.Errorf("ValidateGitRef(%q) unexpected error: %v", ref, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		" main",
		"-c",
		"--exec=sh",
		"main..HEAD",
		"HEAD@{1}",
		"HEAD:file.txt",
		"HEAD~1",
		"HEAD^1",
		"foo bar",
		"foo\nbar",
		".hidden",
		"trailing.",
		"trailing/",
		"a//b",
		"a/.b",
		"refs/heads/main.lock",
		"a*b",
		"a?b",
		"a[0]",
		"a\\b",
		strings.Repeat("a", maxGitRefLength+1),
	}
	for _, ref := range invalid {
		err := ValidateGitRef(ref)
		if !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("ValidateGitRef(%q) = %v, want ErrBadRequest", ref, err)
		}
	}
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test Author",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test Author",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestBranchDiffModesAndReadFileAtRef(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "demo-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "keep.txt"), []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "to-delete.txt"), []byte("old-line-1\nold-line-2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "revert-me.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "img.bin"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("keep.txt", filepath.Join(repoDir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "initial root commit")
	rootSHA := runGitTest(t, repoDir, "rev-parse", "HEAD")

	// Branch off main and make two commits.
	runGitTest(t, repoDir, "checkout", "-b", "feat/branch-diff")

	if err := os.WriteFile(filepath.Join(repoDir, "keep.txt"), []byte("line1\nline2-edited\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "revert-me.txt"), []byte("changed-in-commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "sub", "added.go"), []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "feat: edit keep and add sub/added.go")
	commit1SHA := runGitTest(t, repoDir, "rev-parse", "HEAD")

	if err := os.Remove(filepath.Join(repoDir, "to-delete.txt")); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "-A")
	runGitTest(t, repoDir, "commit", "-m", "chore: remove to-delete.txt")
	headSHA := runGitTest(t, repoDir, "rev-parse", "HEAD")

	// Working tree modifications:
	// 1. Revert revert-me.txt back to "original\n" so net branch diff has NO change on revert-me.txt!
	if err := os.WriteFile(filepath.Join(repoDir, "revert-me.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 2. Add an untracked file.
	if err := os.WriteFile(filepath.Join(repoDir, "scratch.txt"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ins := New(tmp)
	proj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{proj}

	// 1. Working mode: shows revert-me.txt + scratch.txt, and reports branch metadata.
	workingDiff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name})
	if err != nil {
		t.Fatalf("LocalDiff(working): %v", err)
	}
	if workingDiff.Mode != domain.DiffModeWorking {
		t.Fatalf("workingDiff.Mode = %q, want working", workingDiff.Mode)
	}
	if workingDiff.BaseRef != "main" || workingDiff.MergeBaseSHA != rootSHA || workingDiff.HeadSHA != headSHA {
		t.Fatalf("workingDiff meta = (base=%q mb=%q head=%q), want (main, %q, %q)", workingDiff.BaseRef, workingDiff.MergeBaseSHA, workingDiff.HeadSHA, rootSHA, headSHA)
	}
	if workingDiff.AheadCount != 2 || len(workingDiff.Commits) != 2 {
		t.Fatalf("workingDiff ahead=%d commits=%d, want 2/2", workingDiff.AheadCount, len(workingDiff.Commits))
	}
	if workingDiff.Commits[0].SHA != headSHA || workingDiff.Commits[1].SHA != commit1SHA {
		t.Fatalf("unexpected commit order: %+v", workingDiff.Commits)
	}

	// 2. Commits mode (main..HEAD): contains keep.txt, revert-me.txt, sub/added.go, to-delete.txt; excludes scratch.txt.
	commitsDiff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommits,
	})
	if err != nil {
		t.Fatalf("LocalDiff(commits): %v", err)
	}
	if commitsDiff.Mode != domain.DiffModeCommits || commitsDiff.LeftRef != rootSHA || commitsDiff.RightRef != headSHA {
		t.Fatalf("commitsDiff refs = (mode=%q left=%q right=%q)", commitsDiff.Mode, commitsDiff.LeftRef, commitsDiff.RightRef)
	}
	byPath := make(map[string]domain.DiffFile, len(commitsDiff.Files))
	for _, f := range commitsDiff.Files {
		byPath[f.Path] = f
	}
	if _, ok := byPath["scratch.txt"]; ok {
		t.Fatalf("commits mode must not include untracked scratch.txt")
	}
	delFile, ok := byPath["to-delete.txt"]
	if !ok || delFile.Status != domain.DiffFileStatusDeleted || delFile.LeftRef != rootSHA || delFile.RightRef != "" {
		t.Fatalf("unexpected deleted file in commits mode: %+v", delFile)
	}
	addFile, ok := byPath["sub/added.go"]
	if !ok || addFile.Status != domain.DiffFileStatusAdded || addFile.LeftRef != "" || addFile.RightRef != headSHA {
		t.Fatalf("unexpected added file in commits mode: %+v", addFile)
	}

	// 3. Branch mode (net diff merge-base -> working tree + untracked):
	// revert-me.txt was changed in commit1 and reverted in working tree -> MUST disappear!
	branchDiff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeBranch,
	})
	if err != nil {
		t.Fatalf("LocalDiff(branch): %v", err)
	}
	if branchDiff.LeftRef != rootSHA || branchDiff.RightRef != "" {
		t.Fatalf("branchDiff refs = (left=%q right=%q), want (%q, \"\")", branchDiff.LeftRef, branchDiff.RightRef, rootSHA)
	}
	branchByPath := make(map[string]domain.DiffFile, len(branchDiff.Files))
	for _, f := range branchDiff.Files {
		branchByPath[f.Path] = f
	}
	if _, exists := branchByPath["revert-me.txt"]; exists {
		t.Fatalf("branch net diff should cancel reverted file revert-me.txt")
	}
	if _, exists := branchByPath["scratch.txt"]; !exists {
		t.Fatalf("branch net diff should include untracked scratch.txt")
	}
	if _, exists := branchByPath["keep.txt"]; !exists {
		t.Fatalf("branch net diff should include keep.txt")
	}

	// 4. Single commit mode (regular commit and root commit).
	singleDiff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommit,
		Commit:  headSHA,
	})
	if err != nil {
		t.Fatalf("LocalDiff(commit head): %v", err)
	}
	if singleDiff.LeftRef != commit1SHA || singleDiff.RightRef != headSHA {
		t.Fatalf("singleDiff refs = (%q, %q), want (%q, %q)", singleDiff.LeftRef, singleDiff.RightRef, commit1SHA, headSHA)
	}
	if len(singleDiff.Files) != 1 || singleDiff.Files[0].Path != "to-delete.txt" || singleDiff.Files[0].Status != domain.DiffFileStatusDeleted {
		t.Fatalf("unexpected files for head commit: %+v", singleDiff.Files)
	}

	rootDiff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommit,
		Commit:  rootSHA,
	})
	if err != nil {
		t.Fatalf("LocalDiff(commit root): %v", err)
	}
	if rootDiff.LeftRef != "" || rootDiff.RightRef != rootSHA {
		t.Fatalf("rootDiff refs = (%q, %q), want (\"\", %q)", rootDiff.LeftRef, rootDiff.RightRef, rootSHA)
	}
	if len(rootDiff.Files) < 4 {
		t.Fatalf("expected root commit to list initial files, got %d", len(rootDiff.Files))
	}

	// Missing / invalid commit handling.
	if _, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name, Mode: domain.DiffModeCommit}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("missing commit err = %v, want ErrBadRequest", err)
	}
	if _, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name, Mode: domain.DiffModeCommit, Commit: "--all"}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("flag-injected commit err = %v, want ErrBadRequest", err)
	}
	if _, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name, Mode: domain.DiffModeCommit, Commit: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown commit err = %v, want ErrNotFound", err)
	}

	// 5. ReadAuthorizedFileAtRef: read deleted file via relative and absolute path.
	fcRel, err := ins.ReadAuthorizedFileAtRef(ctx, projects, proj.Name+"/to-delete.txt", rootSHA)
	if err != nil {
		t.Fatalf("ReadAuthorizedFileAtRef(rel deleted): %v", err)
	}
	if fcRel.Ref != rootSHA || fcRel.Content != "old-line-1\nold-line-2\n" || fcRel.Binary {
		t.Fatalf("unexpected deleted file content: %+v", fcRel)
	}

	fcAbs, err := ins.ReadAuthorizedFileAtRef(ctx, projects, filepath.Join(proj.CanonicalPath, "sub", "added.go"), headSHA)
	if err != nil {
		t.Fatalf("ReadAuthorizedFileAtRef(abs nested): %v", err)
	}
	if fcAbs.Content != "package sub\n" {
		t.Fatalf("unexpected nested file content: %+v", fcAbs)
	}

	// Deleted file does not exist at HEAD.
	if _, err := ins.ReadAuthorizedFileAtRef(ctx, projects, proj.Name+"/to-delete.txt", headSHA); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("deleted file at HEAD err = %v, want ErrNotFound", err)
	}

	// Binary file at ref.
	fcBin, err := ins.ReadAuthorizedFileAtRef(ctx, projects, proj.Name+"/img.bin", rootSHA)
	if err != nil || !fcBin.Binary || fcBin.Content != "" {
		t.Fatalf("binary file at ref = (%+v, %v), want binary", fcBin, err)
	}

	// Symlink in git tree must be rejected with ErrForbidden.
	if _, err := ins.ReadAuthorizedFileAtRef(ctx, projects, proj.Name+"/link.txt", rootSHA); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("git symlink err = %v, want ErrForbidden", err)
	}

	// Directory in git tree must be rejected with ErrBadRequest.
	if _, err := ins.ReadAuthorizedFileAtRef(ctx, projects, proj.Name+"/sub", headSHA); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("git dir err = %v, want ErrBadRequest", err)
	}

	// Outside authorized project must be rejected with ErrForbidden.
	if _, err := ins.ReadAuthorizedFileAtRef(ctx, projects, "/etc/passwd", headSHA); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("outside abs path err = %v, want ErrForbidden", err)
	}
	if _, err := ins.ReadAuthorizedFileAtRef(ctx, projects, proj.Name+"/keep.txt", "--help"); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("flag ref err = %v, want ErrBadRequest", err)
	}

	// 6. Working diff: newly staged file deleted on disk must NOT mislabel HEAD as LeftRef on unstaged entry.
	stagedThenRemoved := filepath.Join(repoDir, "staged-only.txt")
	if err := os.WriteFile(stagedThenRemoved, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "staged-only.txt")
	if err := os.Remove(stagedThenRemoved); err != nil {
		t.Fatal(err)
	}
	stagedRemovedDiff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name})
	if err != nil {
		t.Fatalf("LocalDiff(staged-then-removed): %v", err)
	}
	for _, f := range stagedRemovedDiff.Files {
		if f.Path == "staged-only.txt" && !f.Staged && f.LeftRef != "" {
			t.Fatalf("unstaged entry for staged-only file must have empty LeftRef, got %q", f.LeftRef)
		}
	}
	runGitTest(t, repoDir, "reset", "HEAD", "--", "staged-only.txt")

	// 7. Multi-target (clean repo + 1 active linked worktree) still exposes branch commits and aheadCount!
	wtDir := filepath.Join(tmp, "demo-wt")
	runGitTest(t, repoDir, "checkout", "--", "revert-me.txt")
	runGitTest(t, repoDir, "checkout", "main")
	runGitTest(t, repoDir, "worktree", "add", wtDir, "feat/branch-diff")
	wtProj, err := ins.CanonicalizeProject(wtDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(wt): %v", err)
	}
	combinedDiff, err := ins.LocalDiff(ctx, []domain.ProjectRef{proj, wtProj}, domain.DiffOpts{Mode: domain.DiffModeWorking})
	if err != nil {
		t.Fatalf("LocalDiff(repo+wt): %v", err)
	}
	if combinedDiff.AheadCount != 2 || len(combinedDiff.Commits) != 2 || combinedDiff.BaseRef != "main" {
		t.Fatalf("expected repo+wt view to expose sole ahead worktree metadata, got ahead=%d commits=%d base=%q", combinedDiff.AheadCount, len(combinedDiff.Commits), combinedDiff.BaseRef)
	}

	// 8. Clean git repo ahead of base + plain non-git directory must preserve branch metadata
	// even when probeCleanDiffTargets skips working-tree diffing for clean targets.
	plainDir := filepath.Join(tmp, "notes")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plainProj, err := ins.CanonicalizeProject(plainDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(plain): %v", err)
	}
	gitPlusDirDiff, err := ins.LocalDiff(ctx, []domain.ProjectRef{wtProj, plainProj}, domain.DiffOpts{Mode: domain.DiffModeWorking})
	if err != nil {
		t.Fatalf("LocalDiff(clean-git+plain-dir): %v", err)
	}
	if gitPlusDirDiff.AheadCount != 2 || len(gitPlusDirDiff.Commits) != 2 || gitPlusDirDiff.BaseRef != "main" || gitPlusDirDiff.HeadSHA == "" || gitPlusDirDiff.MergeBaseSHA == "" {
		t.Fatalf("expected clean-git+plain-dir to preserve branch metadata, got ahead=%d commits=%d base=%q head=%q mergeBase=%q",
			gitPlusDirDiff.AheadCount, len(gitPlusDirDiff.Commits), gitPlusDirDiff.BaseRef, gitPlusDirDiff.HeadSHA, gitPlusDirDiff.MergeBaseSHA)
	}

	// 9. F4: Orphan/unrelated branch where git merge-base fails must return ErrBadRequest
	// in commits/branch modes rather than pretending 0 commits, while working mode still works.
	orphanDir := filepath.Join(tmp, "orphan-repo")
	if err := os.MkdirAll(orphanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, orphanDir, "init", "-b", "main")
	runGitTest(t, orphanDir, "config", "user.email", "test@example.com")
	runGitTest(t, orphanDir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(orphanDir, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, orphanDir, "add", "base.txt")
	runGitTest(t, orphanDir, "commit", "-m", "init main")
	runGitTest(t, orphanDir, "checkout", "--orphan", "feat/unrelated")
	runGitTest(t, orphanDir, "rm", "-rf", ".")
	if err := os.WriteFile(filepath.Join(orphanDir, "orphan.txt"), []byte("orphan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, orphanDir, "add", "orphan.txt")
	runGitTest(t, orphanDir, "commit", "-m", "orphan commit")
	if err := os.WriteFile(filepath.Join(orphanDir, "orphan.txt"), []byte("orphan dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orphanProj, err := ins.CanonicalizeProject(orphanDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(orphan): %v", err)
	}
	workingOrphan, err := ins.LocalDiff(ctx, []domain.ProjectRef{orphanProj}, domain.DiffOpts{Mode: domain.DiffModeWorking})
	if err != nil || len(workingOrphan.Files) != 1 {
		t.Fatalf("LocalDiff(orphan working) = (%d files, %v), want 1 dirty file", len(workingOrphan.Files), err)
	}
	if _, err := ins.LocalDiff(ctx, []domain.ProjectRef{orphanProj}, domain.DiffOpts{Mode: domain.DiffModeCommits}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("LocalDiff(orphan commits) err = %v, want ErrBadRequest", err)
	}
	if _, err := ins.LocalDiff(ctx, []domain.ProjectRef{orphanProj}, domain.DiffOpts{Mode: domain.DiffModeBranch}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("LocalDiff(orphan branch) err = %v, want ErrBadRequest", err)
	}
}

func TestLocalDiffMultiRepoCursorFingerprintDetectsBoundaryShift(t *testing.T) {
	ctx := context.Background()
	initBranchRepo := func(name string, numFiles int) (string, domain.ProjectRef) {
		t.Helper()
		dir := t.TempDir()
		runGitTest(t, dir, "init", "-b", "main")
		runGitTest(t, dir, "config", "user.email", "test@example.com")
		runGitTest(t, dir, "config", "user.name", "Test")
		if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitTest(t, dir, "add", ".")
		runGitTest(t, dir, "commit", "-m", "init")
		runGitTest(t, dir, "checkout", "-b", "feat/boundary")
		for idx := 1; idx <= numFiles; idx++ {
			fn := fmt.Sprintf("f_%02d.txt", idx)
			if err := os.WriteFile(filepath.Join(dir, fn), []byte("v1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		runGitTest(t, dir, "add", ".")
		runGitTest(t, dir, "commit", "-m", "add files")
		canon, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		return canon, domain.ProjectRef{Name: name, CanonicalPath: canon, Kind: domain.ProjectKindRepo}
	}

	dirA, projA := initBranchRepo("repo-a", 3)
	_, projB := initBranchRepo("repo-b", 2)
	projects := []domain.ProjectRef{projA, projB}
	ins := New(t.TempDir())

	// Page 1 returns all 3 files from repo-a (boundary sits right between repo-a and repo-b).
	page1, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Mode: domain.DiffModeCommits, Limit: 3})
	if err != nil {
		t.Fatalf("page1 commits diff: %v", err)
	}
	if len(page1.Files) != 3 || page1.NextCursor == "" {
		t.Fatalf("page1 files=%d nextCursor=%q, want 3 + cursor", len(page1.Files), page1.NextCursor)
	}

	// Control run without revision changes loads both files from repo-b cleanly.
	page2OK, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Mode:   domain.DiffModeCommits,
		Limit:  3,
		Cursor: page1.NextCursor,
	})
	if err != nil {
		t.Fatalf("control page2 commits diff: %v", err)
	}
	if len(page2OK.Files) != 2 || page2OK.Files[0].ProjectName != "repo-b" || page2OK.Files[0].Path != "f_01.txt" || page2OK.NextCursor != "" {
		t.Fatalf("control page2 unexpected result: %+v", page2OK.Files)
	}

	// Now a new commit in repo-a reduces repo-a's changed files from 3 to 2 (removing f_03.txt).
	// Without a fingerprinted cursor, cursor=3 would skip repo-b/f_01.txt silently.
	runGitTest(t, dirA, "rm", "f_03.txt")
	runGitTest(t, dirA, "commit", "-m", "drop f_03")

	if _, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Mode:   domain.DiffModeCommits,
		Limit:  3,
		Cursor: page1.NextCursor,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("page2 after repo-a shift err = %v, want ErrConflict", err)
	}

	// Working-tree shift without any new commit must also invalidate the cursor.
	for _, fn := range []string{"w1.txt", "w2.txt"} {
		if err := os.WriteFile(filepath.Join(dirA, fn), []byte("dirty\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wPage1, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Mode: domain.DiffModeWorking, Limit: 1})
	if err != nil || wPage1.NextCursor == "" {
		t.Fatalf("working page1 err=%v nextCursor=%q", err, wPage1.NextCursor)
	}
	if err := os.Remove(filepath.Join(dirA, "w2.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Mode:   domain.DiffModeWorking,
		Limit:  1,
		Cursor: wPage1.NextCursor,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("working page2 after unstaged shift err = %v, want ErrConflict", err)
	}
}

func TestGitBlobStreamReaderSurfacesEOFWaitErrorAndEarlyClose(t *testing.T) {
	t.Run("surfaces non-zero exit error directly on EOF Read", func(t *testing.T) {
		wantErr := errors.New("corrupt git object")
		cleaned := false
		r := &gitBlobStreamReader{
			r:       bytes.NewReader([]byte("partial")),
			stdout:  io.NopCloser(bytes.NewReader(nil)),
			waitFn:  func() error { return wantErr },
			abortFn: func() {},
			cleanup: func() { cleaned = true },
		}
		_, err := io.ReadAll(r)
		if !errors.Is(err, wantErr) {
			t.Fatalf("ReadAll err = %v, want %v", err, wantErr)
		}
		if !cleaned {
			t.Fatal("expected cleanup on EOF wait")
		}
		if closeErr := r.Close(); !errors.Is(closeErr, wantErr) {
			t.Fatalf("Close after EOF err = %v, want %v", closeErr, wantErr)
		}
	})

	t.Run("early Close aborts cleanly without surfacing kill error", func(t *testing.T) {
		aborted := false
		cleaned := false
		r := &gitBlobStreamReader{
			r:       bytes.NewReader([]byte("0123456789")),
			stdout:  io.NopCloser(bytes.NewReader(nil)),
			waitFn:  func() error { return errors.New("signal: killed") },
			abortFn: func() { aborted = true },
			cleanup: func() { cleaned = true },
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(r, buf); err != nil {
			t.Fatalf("ReadFull: %v", err)
		}
		if err := r.Close(); err != nil {
			t.Fatalf("early Close err = %v, want nil", err)
		}
		if !aborted || !cleaned {
			t.Fatalf("expected abort (%v) and cleanup (%v) on early Close", aborted, cleaned)
		}
	})
}

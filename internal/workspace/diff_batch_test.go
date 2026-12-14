package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func createLoggingGitWrapper(t *testing.T) (wrapperPath string, readLog func() []string, resetLog func()) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	dir := t.TempDir()
	logFile := filepath.Join(dir, "git.log")
	wrapperPath = filepath.Join(dir, "git-log-wrapper.sh")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec %q \"$@\"\n", logFile, realGit)
	if err := os.WriteFile(wrapperPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write git wrapper: %v", err)
	}
	readLog = func() []string {
		raw, err := os.ReadFile(logFile)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			t.Fatalf("read git log: %v", err)
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" {
			return nil
		}
		return strings.Split(trimmed, "\n")
	}
	resetLog = func() {
		if err := os.Remove(logFile); err != nil && !os.IsNotExist(err) {
			t.Fatalf("reset git log: %v", err)
		}
	}
	return wrapperPath, readLog, resetLog
}

func countLogMatching(lines []string, match func(string) bool) int {
	n := 0
	for _, line := range lines {
		if match(line) {
			n++
		}
	}
	return n
}

func isPatchDiffInvocation(line string) bool {
	return strings.Contains(line, " diff ") &&
		strings.Contains(line, "--unified=3") &&
		!strings.Contains(line, "--name-status")
}

func TestBatchedDiffParityAndReducedSpawns(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "batch-parity")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repoDir, "init", "-b", "main")
	initialFiles := map[string][]byte{
		"01_modify.txt":       []byte("a1\na2\na3\n"),
		"02_delete.txt":       []byte("gone1\ngone2\n"),
		"03_rename_src.txt":   []byte("move me 1\nmove me 2\n"),
		"04_spaced file.txt":  []byte("hello space\n"),
		"05_utf8_файл.txt":    []byte("привет\n"),
		"06_binary.bin":       {0x00, 0x01, 0x02, 0x03},
		"07_staged_mod.txt":   []byte("staged-old\n"),
		"08_unstaged_mod.txt": []byte("unstaged-old\n"),
	}
	for name, data := range initialFiles {
		if err := os.WriteFile(filepath.Join(repoDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "initial")

	runGitTest(t, repoDir, "checkout", "-b", "feat/batched")

	if err := os.WriteFile(filepath.Join(repoDir, "01_modify.txt"), []byte("a1\na2-edited\na3\na4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repoDir, "02_delete.txt")); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "mv", "03_rename_src.txt", "03_rename_dst.txt")
	if err := os.WriteFile(filepath.Join(repoDir, "04_spaced file.txt"), []byte("hello space\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "05_utf8_файл.txt"), []byte("привет\nмир\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "06_binary.bin"), []byte{0x00, 0xff, 0xfe, 0x10}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "09_added.txt"), []byte("brand new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "10_literal_diff_line.txt"), []byte("diff --git a/fake b/fake\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "-A")
	runGitTest(t, repoDir, "commit", "-m", "branch changes")

	// Also add staged + unstaged working tree changes to verify working-mode batching.
	for idx := 1; idx <= 4; idx++ {
		name := fmt.Sprintf("w_staged_%02d.txt", idx)
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(fmt.Sprintf("staged-%d\n", idx)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repoDir, "07_staged_mod.txt"), []byte("staged-new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "w_staged_01.txt", "w_staged_02.txt", "w_staged_03.txt", "w_staged_04.txt", "07_staged_mod.txt")

	if err := os.WriteFile(filepath.Join(repoDir, "08_unstaged_mod.txt"), []byte("unstaged-new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "01_modify.txt"), []byte("a1\na2-working\na3\na4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "04_spaced file.txt"), []byte("hello space\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wrapperPath, readLog, resetLog := createLoggingGitWrapper(t)
	ins := New(tmp, WithGitBin(wrapperPath))
	proj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{proj}

	for _, mode := range []domain.DiffMode{domain.DiffModeCommits, domain.DiffModeWorking} {
		t.Run(string(mode), func(t *testing.T) {
			resetLog()
			batched, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
				Project: proj.Name,
				Mode:    mode,
				Limit:   50,
			})
			if err != nil {
				t.Fatalf("LocalDiff(%s) batched: %v", mode, err)
			}
			logs := readLog()
			patchCalls := countLogMatching(logs, isPatchDiffInvocation)
			maxExpectedCalls := 1
			if mode == domain.DiffModeWorking {
				maxExpectedCalls = 2 // 1 batched staged + 1 batched unstaged
			}
			if patchCalls > maxExpectedCalls {
				t.Fatalf("mode=%s expected <= %d batched patch git diff calls, got %d:\n%s",
					mode, maxExpectedCalls, patchCalls, strings.Join(logs, "\n"))
			}

			// Paginate with Limit: 1 (forces single-file fetch on every entry) and compare field-for-field.
			var singleFiles []domain.DiffFile
			cursor := ""
			for page := 0; page < 50; page++ {
				res, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
					Project: proj.Name,
					Mode:    mode,
					Limit:   1,
					Cursor:  cursor,
				})
				if err != nil {
					t.Fatalf("LocalDiff(%s) single page %d: %v", mode, page, err)
				}
				singleFiles = append(singleFiles, res.Files...)
				if res.NextCursor == "" {
					break
				}
				cursor = res.NextCursor
			}

			if len(batched.Files) != len(singleFiles) {
				t.Fatalf("mode=%s file count mismatch: batched=%d single=%d", mode, len(batched.Files), len(singleFiles))
			}
			for idx := range batched.Files {
				if !reflect.DeepEqual(batched.Files[idx], singleFiles[idx]) {
					t.Fatalf("mode=%s file[%d] mismatch:\nbatched: %+v\nsingle:  %+v",
						mode, idx, batched.Files[idx], singleFiles[idx])
				}
			}
		})
	}

	// Verify chunking across > maxBatchPathspecs (90 files -> 2 batched git diff invocations).
	chunkRepo := filepath.Join(tmp, "chunk-repo")
	if err := os.MkdirAll(chunkRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, chunkRepo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(chunkRepo, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, chunkRepo, "add", ".")
	runGitTest(t, chunkRepo, "commit", "-m", "init")
	runGitTest(t, chunkRepo, "checkout", "-b", "feat/chunk")
	const numChunkFiles = 90
	for idx := 0; idx < numChunkFiles; idx++ {
		name := fmt.Sprintf("f_%03d.txt", idx)
		if err := os.WriteFile(filepath.Join(chunkRepo, name), []byte(fmt.Sprintf("val-%d\n", idx)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitTest(t, chunkRepo, "add", ".")
	runGitTest(t, chunkRepo, "commit", "-m", "add 90 files")

	chunkProj, err := ins.CanonicalizeProject(chunkRepo)
	if err != nil {
		t.Fatalf("CanonicalizeProject(chunk): %v", err)
	}
	resetLog()
	chunkDiff, err := ins.LocalDiff(ctx, []domain.ProjectRef{chunkProj}, domain.DiffOpts{
		Project: chunkProj.Name,
		Mode:    domain.DiffModeCommits,
		Limit:   MaxDiffLimit,
	})
	if err != nil {
		t.Fatalf("LocalDiff(chunk): %v", err)
	}
	if len(chunkDiff.Files) != numChunkFiles {
		t.Fatalf("chunkDiff len = %d, want %d", len(chunkDiff.Files), numChunkFiles)
	}
	for idx := 0; idx < numChunkFiles; idx++ {
		wantPath := fmt.Sprintf("f_%03d.txt", idx)
		if chunkDiff.Files[idx].Path != wantPath || chunkDiff.Files[idx].Additions != 1 {
			t.Fatalf("chunkDiff[%d] = %+v, want path=%s additions=1", idx, chunkDiff.Files[idx], wantPath)
		}
	}
	chunkPatchCalls := countLogMatching(readLog(), isPatchDiffInvocation)
	if chunkPatchCalls != 2 {
		t.Fatalf("expected 2 chunked git diff invocations for 90 files, got %d", chunkPatchCalls)
	}
}

func TestBatchedDiffHugeFileTruncationDoesNotStarveSubsequentFiles(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "huge-in-batch")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repoDir, "init", "-b", "main")
	for _, name := range []string{"01_small.txt", "02_huge.txt", "03_after_huge.txt"} {
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte("base\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "init")
	runGitTest(t, repoDir, "checkout", "-b", "feat/huge")

	const hugeAddedLines = 600
	var hugeBuilder strings.Builder
	hugeBuilder.WriteString("base\n")
	// Include multi-byte UTF-8 runes to exercise UTF-8 safe truncation boundary.
	row := "строка-" + strings.Repeat("x", 240) + "\n"
	for idx := 0; idx < hugeAddedLines; idx++ {
		hugeBuilder.WriteString(row)
	}

	if err := os.WriteFile(filepath.Join(repoDir, "01_small.txt"), []byte("base\nsmall-added\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "02_huge.txt"), []byte(hugeBuilder.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "03_after_huge.txt"), []byte("base\nafter-huge-ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const fileCap = 2048
	ins := New(tmp, WithMaxFilePatchBytes(fileCap), WithMaxDiffBytes(4<<20))
	proj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{proj}

	check := func(t *testing.T, diff domain.WorkspaceDiff) {
		t.Helper()
		if len(diff.Files) != 3 {
			t.Fatalf("expected 3 files, got %d: %+v", len(diff.Files), diff.Files)
		}
		if !diff.Truncated {
			t.Fatalf("expected diff.Truncated=true when huge file exceeds per-file cap")
		}

		f0, f1, f2 := diff.Files[0], diff.Files[1], diff.Files[2]
		if f0.Path != "01_small.txt" || f0.Truncated || f0.Additions != 1 || !strings.Contains(f0.Patch, "+small-added") {
			t.Fatalf("unexpected 01_small.txt: %+v", f0)
		}
		if f1.Path != "02_huge.txt" || !f1.Truncated {
			t.Fatalf("expected 02_huge.txt to be truncated, got %+v", f1)
		}
		if len(f1.Patch) == 0 || len(f1.Patch) > fileCap {
			t.Fatalf("02_huge.txt patch len = %d, want in (0, %d]", len(f1.Patch), fileCap)
		}
		if !utf8.ValidString(f1.Patch) {
			t.Fatalf("02_huge.txt truncated patch is not valid UTF-8")
		}
		if f1.Additions != hugeAddedLines {
			t.Fatalf("02_huge.txt Additions = %d, want %d (must count drained lines)", f1.Additions, hugeAddedLines)
		}
		if f2.Path != "03_after_huge.txt" || f2.Truncated || f2.Additions != 1 || !strings.Contains(f2.Patch, "+after-huge-ok") {
			t.Fatalf("03_after_huge.txt was starved or corrupted: %+v", f2)
		}
	}

	t.Run("working", func(t *testing.T) {
		diff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name, Mode: domain.DiffModeWorking})
		if err != nil {
			t.Fatalf("LocalDiff(working): %v", err)
		}
		check(t, diff)
	})

	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "commit huge batch")

	t.Run("commits", func(t *testing.T) {
		diff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name, Mode: domain.DiffModeCommits})
		if err != nil {
			t.Fatalf("LocalDiff(commits): %v", err)
		}
		check(t, diff)
	})
}

func TestBatchedDiffMixedTypeChangeSpecialCharsAndProtectedSecrets(t *testing.T) {
	ctx := context.Background()
	outer := t.TempDir()
	repoDir := filepath.Join(outer, "mixed-repo")
	dataDir := filepath.Join(outer, "zavod-data")
	secretDir := filepath.Join(repoDir, "vault", "secret-files")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repoDir, "init", "-b", "main")
	quoteName := "03_quote\"name.txt"
	backslashName := "04_back\\slash.txt"
	tabName := "05_tab\tname.txt"
	for name, content := range map[string]string{
		"01_before.txt":     "before-1\n",
		"02_typechange.txt": "regular-file\n",
		quoteName:           "quote-v1\n",
		backslashName:       "slash-v1\n",
		tabName:             "tab-v1\n",
		"06_after_one.txt":  "after-1\n",
		"07_after_two.txt":  "after-2\n",
	} {
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "init")
	runGitTest(t, repoDir, "checkout", "-b", "feat/mixed")

	// Modify normal files, perform typechange on 02_typechange.txt, and modify special-char paths.
	if err := os.WriteFile(filepath.Join(repoDir, "01_before.txt"), []byte("before-2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repoDir, "02_typechange.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("01_before.txt", filepath.Join(repoDir, "02_typechange.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, quoteName), []byte("quote-v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, backslashName), []byte("slash-v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, tabName), []byte("tab-v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "06_after_one.txt"), []byte("after-1-edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "07_after_two.txt"), []byte("after-2-edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ins := New(dataDir, WithSecretFilesDir(secretDir))
	storageName, err := NewSecretStorageName()
	if err != nil {
		t.Fatalf("NewSecretStorageName: %v", err)
	}
	const secretMarker = "BATCH_SECRET_MUST_NEVER_LEAK"
	if err := ins.WriteSecretFile(ctx, storageName, []byte(secretMarker)); err != nil {
		t.Fatalf("WriteSecretFile: %v", err)
	}

	proj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{proj}

	verifyMixed := func(t *testing.T, diff domain.WorkspaceDiff) {
		t.Helper()
		wantPaths := []string{
			"01_before.txt",
			"02_typechange.txt",
			quoteName,
			backslashName,
			tabName,
			"06_after_one.txt",
			"07_after_two.txt",
		}
		if len(diff.Files) != len(wantPaths) {
			t.Fatalf("got %d files (%+v), want %d", len(diff.Files), diff.Files, len(wantPaths))
		}
		for idx, want := range wantPaths {
			got := diff.Files[idx]
			if got.Path != want {
				t.Fatalf("file[%d].Path = %q, want %q", idx, got.Path, want)
			}
			if strings.Contains(got.Patch, secretMarker) || strings.Contains(got.Path, "secret-files") {
				t.Fatalf("leaked secret in file %+v", got)
			}
			if got.Additions != 1 || got.Deletions != 1 {
				t.Fatalf("file %q counts = (+%d/-%d), want (+1/-1)", got.Path, got.Additions, got.Deletions)
			}
		}
		tc := diff.Files[1]
		if !strings.Contains(tc.Patch, "deleted file mode 100644") || !strings.Contains(tc.Patch, "new file mode 120000") {
			t.Fatalf("typechange patch missing combined sections: %q", tc.Patch)
		}
	}

	t.Run("working", func(t *testing.T) {
		diff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name, Mode: domain.DiffModeWorking})
		if err != nil {
			t.Fatalf("LocalDiff(working): %v", err)
		}
		verifyMixed(t, diff)
	})

	runGitTest(t, repoDir, "add", "01_before.txt", "02_typechange.txt", quoteName, backslashName, tabName, "06_after_one.txt", "07_after_two.txt")
	runGitTest(t, repoDir, "commit", "-m", "commit mixed changes")

	t.Run("commits", func(t *testing.T) {
		diff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{Project: proj.Name, Mode: domain.DiffModeCommits})
		if err != nil {
			t.Fatalf("LocalDiff(commits): %v", err)
		}
		verifyMixed(t, diff)
	})
}

func TestResolveBranchMetaAheadCountUnderAndOverLimitAndMemo(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "ahead-count-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "seed.txt"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "root")
	runGitTest(t, repoDir, "checkout", "-b", "feat/many-commits")

	addCommit := func(n int) {
		t.Helper()
		name := fmt.Sprintf("c_%03d.txt", n)
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(fmt.Sprintf("commit %d\n", n)), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitTest(t, repoDir, "add", name)
		runGitTest(t, repoDir, "commit", "-m", fmt.Sprintf("commit %d", n))
	}

	for n := 1; n <= 5; n++ {
		addCommit(n)
	}

	wrapperPath, readLog, resetLog := createLoggingGitWrapper(t)
	ins := New(tmp, WithGitBin(wrapperPath))
	proj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{proj}

	// 1. Under maxDiffCommitsList (5 < 50): skips rev-list --count, uses for-each-ref, memoizes branch meta across fingerprint.
	resetLog()
	underDiff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommits,
		Limit:   2,
	})
	if err != nil {
		t.Fatalf("LocalDiff(<50): %v", err)
	}
	if underDiff.BaseRef != "main" || underDiff.AheadCount != 5 || len(underDiff.Commits) != 5 {
		t.Fatalf("underDiff meta = (base=%q ahead=%d commits=%d), want (main, 5, 5)",
			underDiff.BaseRef, underDiff.AheadCount, len(underDiff.Commits))
	}
	if underDiff.NextCursor == "" {
		t.Fatalf("expected NextCursor for Limit=2 with 5 changed files")
	}
	logs := readLog()
	if revListCalls := countLogMatching(logs, func(s string) bool { return strings.Contains(s, " rev-list ") }); revListCalls != 0 {
		t.Fatalf("expected 0 rev-list --count calls when commits < 50, got %d:\n%s", revListCalls, strings.Join(logs, "\n"))
	}
	if forEachRefCalls := countLogMatching(logs, func(s string) bool { return strings.Contains(s, " for-each-ref ") }); forEachRefCalls != 1 {
		t.Fatalf("expected exactly 1 for-each-ref call (memoized across fingerprint), got %d:\n%s", forEachRefCalls, strings.Join(logs, "\n"))
	}
	if mergeBaseCalls := countLogMatching(logs, func(s string) bool { return strings.Contains(s, " merge-base ") }); mergeBaseCalls != 1 {
		t.Fatalf("expected exactly 1 merge-base call (memoized across fingerprint), got %d:\n%s", mergeBaseCalls, strings.Join(logs, "\n"))
	}

	// Follow-up page with cursor also memoizes branch meta between expectedFP check and collection.
	resetLog()
	page2, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommits,
		Limit:   2,
		Cursor:  underDiff.NextCursor,
	})
	if err != nil {
		t.Fatalf("LocalDiff(<50 page2): %v", err)
	}
	if len(page2.Files) != 2 {
		t.Fatalf("page2 files = %d, want 2", len(page2.Files))
	}
	page2Logs := readLog()
	if mergeBaseCalls := countLogMatching(page2Logs, func(s string) bool { return strings.Contains(s, " merge-base ") }); mergeBaseCalls != 0 {
		t.Fatalf("page2 expected 0 merge-base calls (served from cross-request branch history cache), got %d:\n%s",
			mergeBaseCalls, strings.Join(page2Logs, "\n"))
	}
	if logCalls := countLogMatching(page2Logs, func(s string) bool { return strings.Contains(s, " log ") }); logCalls != 0 {
		t.Fatalf("page2 expected 0 git log calls (served from cross-request branch history cache), got %d:\n%s",
			logCalls, strings.Join(page2Logs, "\n"))
	}

	// 2. Over maxDiffCommitsList (53 >= 50): returns 50 commits and runs rev-list --count for exact aheadCount=53.
	for n := 6; n <= 53; n++ {
		addCommit(n)
	}

	resetLog()
	overDiff, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommits,
		Limit:   10,
	})
	if err != nil {
		t.Fatalf("LocalDiff(>=50): %v", err)
	}
	if overDiff.AheadCount != 53 || len(overDiff.Commits) != maxDiffCommitsList {
		t.Fatalf("overDiff meta = (ahead=%d commits=%d), want (53, %d)",
			overDiff.AheadCount, len(overDiff.Commits), maxDiffCommitsList)
	}
	overLogs := readLog()
	if revListCalls := countLogMatching(overLogs, func(s string) bool { return strings.Contains(s, " rev-list --count ") }); revListCalls != 1 {
		t.Fatalf("expected 1 rev-list --count call when commits >= 50, got %d:\n%s", revListCalls, strings.Join(overLogs, "\n"))
	}
}

func TestBatchedDiffIgnoresLocalDiffNoPrefixAndMatchesSinglePageCounts(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "noprefix-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repoDir, "init", "-b", "main")
	runGitTest(t, repoDir, "config", "diff.noprefix", "true")
	runGitTest(t, repoDir, "config", "diff.mnemonicPrefix", "true")
	if err := os.WriteFile(filepath.Join(repoDir, "a_huge.txt"), []byte("header\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "b_small.txt"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "init")
	runGitTest(t, repoDir, "checkout", "-b", "feat/noprefix")

	var huge strings.Builder
	huge.WriteString("header\n")
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&huge, "added line %04d padding padding padding\n", i)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "a_huge.txt"), []byte(huge.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "b_small.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "update both files")

	gitWrapper, readLog, resetLog := createLoggingGitWrapper(t)
	ins := New(tmp, WithGitBin(gitWrapper), WithMaxFilePatchBytes(2048))
	proj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	projects := []domain.ProjectRef{proj}

	resetLog()
	batched, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommits,
		Limit:   10,
	})
	if err != nil {
		t.Fatalf("LocalDiff(batched): %v", err)
	}
	if len(batched.Files) != 2 {
		t.Fatalf("batched files = %d, want 2", len(batched.Files))
	}
	if batched.Files[0].Additions != 400 || !batched.Files[0].Truncated {
		t.Fatalf("batched huge file = (add=%d trunc=%v), want (400, true)",
			batched.Files[0].Additions, batched.Files[0].Truncated)
	}
	// With diff.noprefix=true overridden in prepareGitCommand, only 1 patch git diff call runs (no N+1 fallback).
	patchCalls := countLogMatching(readLog(), func(s string) bool {
		return strings.Contains(s, " --unified=3 ")
	})
	if patchCalls != 1 {
		t.Fatalf("expected 1 batched diff call despite local diff.noprefix=true, got %d", patchCalls)
	}

	// Single-item page (Limit: 1) must compute identical Additions for the truncated huge file.
	single, err := ins.LocalDiff(ctx, projects, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommits,
		Limit:   1,
	})
	if err != nil {
		t.Fatalf("LocalDiff(limit=1): %v", err)
	}
	if len(single.Files) != 1 || single.Files[0].Additions != batched.Files[0].Additions || !single.Files[0].Truncated {
		t.Fatalf("limit=1 huge file = %+v, want Additions=%d Truncated=true",
			single.Files, batched.Files[0].Additions)
	}
}

func TestDetectDefaultBaseRefHandlesDevelopSubtreeRefs(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "many-develop-refs")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "init")
	headSHA := runGitTest(t, repoDir, "rev-parse", "HEAD")

	// Create enough refs/heads/develop/* branches to exceed the 64 KiB for-each-ref
	// buffer (~75 KiB) so truncation genuinely triggers detectDefaultBaseRefExact.
	var batchRefs strings.Builder
	for i := 0; i < 1150; i++ {
		fmt.Fprintf(&batchRefs, "create refs/heads/develop/feature-branch-with-long-name-%04d %s\n", i, headSHA)
	}
	cmd := exec.Command("git", "update-ref", "--stdin")
	cmd.Dir = repoDir
	cmd.Stdin = strings.NewReader(batchRefs.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref --stdin: %v\n%s", err, string(out))
	}

	runGitTest(t, repoDir, "checkout", "-b", "feat/work")
	if err := os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "edit")

	ins := New(tmp)
	proj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	diff, err := ins.LocalDiff(ctx, []domain.ProjectRef{proj}, domain.DiffOpts{
		Project: proj.Name,
		Mode:    domain.DiffModeCommits,
	})
	if err != nil {
		t.Fatalf("LocalDiff: %v", err)
	}
	if diff.BaseRef != "main" || diff.AheadCount != 1 {
		t.Fatalf("got BaseRef=%q AheadCount=%d, want BaseRef=\"main\" AheadCount=1", diff.BaseRef, diff.AheadCount)
	}
}

func TestLocalDiffCachesImmutableRangesAndSkipsCleanWorkingDiffs(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "fast-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "base.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "init")

	wtDir := filepath.Join(tmp, "wt-feat")
	runGitTest(t, repoDir, "worktree", "add", "-b", "feat/fast", wtDir)
	if err := os.WriteFile(filepath.Join(wtDir, "feature.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, wtDir, "add", ".")
	runGitTest(t, wtDir, "commit", "-m", "feat: add feature")

	wrapperPath, readLog, resetLog := createLoggingGitWrapper(t)
	ins := New(tmp, WithGitBin(wrapperPath))

	repoProj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject repo: %v", err)
	}
	wtProj, err := ins.CanonicalizeProject(wtDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject wt: %v", err)
	}

	// 1. Direct .git/worktrees enumeration must NOT spawn `git worktree list`.
	resetLog()
	candidates, err := ins.ListLinkedWorktreeCandidates(ctx, repoProj)
	if err != nil {
		t.Fatalf("ListLinkedWorktreeCandidates: %v", err)
	}
	if len(candidates) != 1 || candidates[0].Branch != "feat/fast" || candidates[0].Path != wtProj.CanonicalPath {
		t.Fatalf("unexpected candidates: %+v", candidates)
	}
	verified, ok, err := ins.VerifyLinkedWorktree(ctx, repoProj, candidates[0])
	if err != nil || !ok || verified.Path != wtProj.CanonicalPath || verified.DotGitModTime.IsZero() {
		t.Fatalf("VerifyLinkedWorktree = (%+v, %v, %v)", verified, ok, err)
	}
	if wtListCalls := countLogMatching(readLog(), func(s string) bool { return strings.Contains(s, " worktree list ") }); wtListCalls != 0 {
		t.Fatalf("expected 0 `git worktree list` calls, got %d", wtListCalls)
	}

	// 2. Single-target clean working diff probes status in parallel and skips `git diff --cached` and `git diff`.
	resetLog()
	workingDiff, err := ins.LocalDiff(ctx, []domain.ProjectRef{wtProj}, domain.DiffOpts{
		Project: wtProj.Name,
		Mode:    domain.DiffModeWorking,
	})
	if err != nil {
		t.Fatalf("LocalDiff working: %v", err)
	}
	if len(workingDiff.Files) != 0 || workingDiff.AheadCount != 1 {
		t.Fatalf("unexpected workingDiff: files=%d ahead=%d", len(workingDiff.Files), workingDiff.AheadCount)
	}
	workingLogs := readLog()
	if diffCalls := countLogMatching(workingLogs, func(s string) bool { return strings.Contains(s, " diff ") }); diffCalls != 0 {
		t.Fatalf("clean single-target working diff expected 0 `git diff` calls, got %d:\n%s", diffCalls, strings.Join(workingLogs, "\n"))
	}

	// 3. First commits diff warms rangeDiffCache; second call reuses branchHistCache + rangeDiffCache with 0 diff/log/merge-base calls.
	firstCommits, err := ins.LocalDiff(ctx, []domain.ProjectRef{wtProj}, domain.DiffOpts{
		Project: wtProj.Name,
		Mode:    domain.DiffModeCommits,
	})
	if err != nil {
		t.Fatalf("LocalDiff commits #1: %v", err)
	}
	if len(firstCommits.Files) != 1 || firstCommits.Files[0].Path != "feature.txt" {
		t.Fatalf("unexpected firstCommits: %+v", firstCommits.Files)
	}

	resetLog()
	secondCommits, err := ins.LocalDiff(ctx, []domain.ProjectRef{wtProj}, domain.DiffOpts{
		Project: wtProj.Name,
		Mode:    domain.DiffModeCommits,
	})
	if err != nil {
		t.Fatalf("LocalDiff commits #2: %v", err)
	}
	if !reflect.DeepEqual(firstCommits, secondCommits) {
		t.Fatalf("cached commits diff mismatch:\nfirst:  %+v\nsecond: %+v", firstCommits, secondCommits)
	}
	cachedLogs := readLog()
	for _, forbidden := range []string{" merge-base ", " log ", " diff "} {
		if n := countLogMatching(cachedLogs, func(s string) bool { return strings.Contains(s, forbidden) }); n != 0 {
			t.Fatalf("cached commits diff expected 0 %q calls, got %d:\n%s", forbidden, n, strings.Join(cachedLogs, "\n"))
		}
	}

	// 4. Adding a new commit advances HEAD SHA and invalidates both caches automatically.
	if err := os.WriteFile(filepath.Join(wtDir, "second.txt"), []byte("world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, wtDir, "add", ".")
	runGitTest(t, wtDir, "commit", "-m", "feat: add second")

	thirdCommits, err := ins.LocalDiff(ctx, []domain.ProjectRef{wtProj}, domain.DiffOpts{
		Project: wtProj.Name,
		Mode:    domain.DiffModeCommits,
	})
	if err != nil {
		t.Fatalf("LocalDiff commits #3: %v", err)
	}
	if thirdCommits.AheadCount != 2 || len(thirdCommits.Files) != 2 {
		t.Fatalf("expected 2 commits and 2 files after new commit, got ahead=%d files=%d", thirdCommits.AheadCount, len(thirdCommits.Files))
	}

	// 5. Verify merge-base receives resolved commit SHAs (not mutable HEAD/ref names) and
	// merge-base errors are never negatively cached in branchHistCache.
	runGitTest(t, wtDir, "checkout", "--orphan", "orphan/no-base")
	runGitTest(t, wtDir, "rm", "-rf", ".")
	if err := os.WriteFile(filepath.Join(wtDir, "orphan.txt"), []byte("isolated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, wtDir, "add", ".")
	runGitTest(t, wtDir, "commit", "-m", "orphan commit")

	resetLog()
	if _, err := ins.LocalDiff(ctx, []domain.ProjectRef{wtProj}, domain.DiffOpts{
		Project: wtProj.Name,
		Mode:    domain.DiffModeCommits,
	}); err == nil {
		t.Fatalf("expected merge-base error on orphan branch")
	}
	firstOrphanLogs := readLog()
	if n := countLogMatching(firstOrphanLogs, func(s string) bool { return strings.Contains(s, " merge-base ") }); n != 1 {
		t.Fatalf("expected 1 merge-base call on first orphan attempt, got %d:\n%s", n, strings.Join(firstOrphanLogs, "\n"))
	}
	if n := countLogMatching(firstOrphanLogs, func(s string) bool {
		return strings.Contains(s, " merge-base ") && strings.HasSuffix(strings.TrimSpace(s), " HEAD")
	}); n != 0 {
		t.Fatalf("merge-base must receive resolved commit SHA instead of mutable HEAD:\n%s", strings.Join(firstOrphanLogs, "\n"))
	}

	resetLog()
	if _, err := ins.LocalDiff(ctx, []domain.ProjectRef{wtProj}, domain.DiffOpts{
		Project: wtProj.Name,
		Mode:    domain.DiffModeCommits,
	}); err == nil {
		t.Fatalf("expected merge-base error on second orphan attempt")
	}
	secondOrphanLogs := readLog()
	if n := countLogMatching(secondOrphanLogs, func(s string) bool { return strings.Contains(s, " merge-base ") }); n != 1 {
		t.Fatalf("merge-base failures must not be negatively cached; expected 1 retry call, got %d:\n%s", n, strings.Join(secondOrphanLogs, "\n"))
	}
}

package workspace_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestTrackedDiffUsesNULDelimitedPaths(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "project")
	initTestRepo(t, repo)
	oldName := "review \"draft\".md"
	newName := "facts\tweek.md"
	modifiedName := "notes\nweek.md"
	writeGitFixture(t, repo, oldName, "Draft\n")
	writeGitFixture(t, repo, modifiedName, "Notes\n")
	runGitCmd(t, repo, "add", ".")
	runGitCmd(t, repo, "commit", "-m", "add names with special characters")

	runGitCmd(t, repo, "mv", oldName, newName)
	writeGitFixture(t, repo, modifiedName, "New notes\n")
	inspector, projects := inspectGitFixture(t, repo)

	first, err := inspector.LocalDiff(t.Context(), projects, domain.DiffOpts{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Files) != 1 || first.NextCursor == "" {
		t.Fatalf("want staged rename and a cursor, got %+v", first)
	}
	if file := first.Files[0]; file.Path != newName || file.OldPath != oldName ||
		!file.Staged || file.Status != domain.DiffFileStatusRenamed || file.Patch == "" {
		t.Fatalf("want staged rename with exact paths, got %+v", file)
	}

	last, err := inspector.LocalDiff(t.Context(), projects, domain.DiffOpts{Limit: 1, Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Files) != 1 || last.NextCursor != "" {
		t.Fatalf("want last page with one modification, got %+v", last)
	}
	if file := last.Files[0]; file.Path != modifiedName || file.OldPath != "" || file.Staged ||
		file.Status != domain.DiffFileStatusModified || !strings.Contains(file.Patch, "+New notes") {
		t.Fatalf("want unstaged modification with exact path, got %+v", file)
	}
}

func TestTrackedDiffCombinesTypeChangeSections(t *testing.T) {
	for _, binary := range []bool{false, true} {
		name := "text"
		if binary {
			name = "binary"
		}
		t.Run(name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "project")
			initTestRepo(t, repo)
			const fileName = "changed.txt"
			initial := "Old line\n"
			if binary {
				initial = "Binary\x00content"
			}
			writeGitFixture(t, repo, fileName, initial)
			runGitCmd(t, repo, "add", fileName)
			runGitCmd(t, repo, "commit", "-m", "add file before type change")
			if err := os.Remove(filepath.Join(repo, fileName)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("base.txt", filepath.Join(repo, fileName)); err != nil {
				t.Fatal(err)
			}
			inspector, projects := inspectGitFixture(t, repo)
			for _, staged := range []bool{false, true} {
				if staged {
					runGitCmd(t, repo, "add", fileName)
				}
				diff, err := inspector.LocalDiff(t.Context(), projects, domain.DiffOpts{Limit: 1})
				if err != nil {
					t.Fatal(err)
				}
				if len(diff.Files) != 1 || diff.NextCursor != "" {
					t.Fatalf("want one item for both sections, got %+v", diff)
				}
				file := diff.Files[0]
				if file.Path != fileName || file.Status != domain.DiffFileStatusModified || file.Staged != staged || file.Binary != binary {
					t.Fatalf("want type change to be modified, got %+v", file)
				}
				if binary {
					if file.Patch != "" {
						t.Fatalf("want binary type change without a text patch, got %+v", file)
					}
				} else if !strings.Contains(file.Patch, "deleted file mode 100644") ||
					!strings.Contains(file.Patch, "new file mode 120000") || file.Additions != 1 || file.Deletions != 1 {
					t.Fatalf("want patch and line counts for both sections, got %+v", file)
				}
			}
			if !binary {
				budgetInspector := workspace.New(t.TempDir(), workspace.WithMaxFilePatchBytes(110))
				diff, err := budgetInspector.LocalDiff(t.Context(), projects, domain.DiffOpts{Limit: 1})
				if err != nil {
					t.Fatal(err)
				}
				if len(diff.Files) != 1 || !diff.Truncated || !diff.Files[0].Truncated || len(diff.Files[0].Patch) > 110 {
					t.Fatalf("want the byte budget to cover the combined patch, got %+v", diff)
				}
			}
		})
	}
}

func TestWorkspaceTreatsEmbeddedRepositoryAsSingleUntrackedDirectory(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "project")
	initTestRepo(t, repo)
	inside := filepath.Join(repo, "inside")
	initTestRepo(t, inside)
	writeGitFixture(t, inside, "changes.txt", "Nested untracked file\n")
	writeGitFixture(t, repo, "outer.txt", "Outer untracked file\n")
	inspector, projects := inspectGitFixture(t, repo)

	status := gitFixtureStatus(t, inspector, projects)
	if status.UntrackedCount != 2 || !status.Dirty {
		t.Fatalf("want one untracked directory and one untracked file, got %+v", status)
	}
	diff, err := inspector.LocalDiff(t.Context(), projects, domain.DiffOpts{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Files) != 1 || diff.Files[0].Path != "outer.txt" || diff.NextCursor != "" {
		t.Fatalf("want no traversal into the embedded repository, got %+v", diff)
	}
}

func TestWorkspaceShowsCheckedOutGitlinkCommit(t *testing.T) {
	for _, layout := range []string{"directory", "gitfile"} {
		t.Run(layout, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), "project")
			initTestRepo(t, parent)
			source := filepath.Join(t.TempDir(), "source")
			initTestRepo(t, source)
			older := gitFixtureHead(t, source)
			writeGitFixture(t, source, "base.txt", "New submodule content\n")
			runGitCmd(t, source, "commit", "-am", "second submodule commit")
			newer := gitFixtureHead(t, source)
			module := filepath.Join(parent, "library")
			if layout == "gitfile" {
				runGitCmd(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", source, "library")
			} else {
				runGitCmd(t, parent, "clone", "--no-local", source, "library")
			}
			runGitCmd(t, module, "checkout", "--detach", older)
			runGitCmd(t, parent, "add", "library")
			runGitCmd(t, parent, "commit", "-m", "record older gitlink")
			writeGitFixture(t, module, "dirt.txt", "Untracked submodule content\n")
			inspector, projects := inspectGitFixture(t, parent)
			if status := gitFixtureStatus(t, inspector, projects); status.Dirty {
				t.Fatalf("want changes inside the same checkout ignored, got %+v", status)
			}
			runGitCmd(t, module, "pack-refs", "--all")
			runGitCmd(t, module, "checkout", "main")
			checkGitlinkDiff(t, inspector, projects, older, newer)
			runGitCmd(t, module, "checkout", "--detach", newer)
			checkGitlinkDiff(t, inspector, projects, older, newer)
		})
	}
}

func inspectGitFixture(t *testing.T, repo string) (*workspace.Inspector, []domain.ProjectRef) {
	t.Helper()
	inspector := workspace.New(t.TempDir())
	ref, err := inspector.CanonicalizeProject(repo)
	if err != nil {
		t.Fatal(err)
	}
	return inspector, []domain.ProjectRef{ref}
}

func gitFixtureStatus(t *testing.T, inspector *workspace.Inspector, projects []domain.ProjectRef) domain.WorkspaceProjectStatus {
	t.Helper()
	view, err := inspector.InspectWorkspace(t.Context(), projects)
	if err != nil {
		t.Fatal(err)
	}
	status := view.Projects[0]
	if status.Error != "" {
		t.Fatalf("workspace status failed: %s", status.Error)
	}
	return status
}

func checkGitlinkDiff(t *testing.T, inspector *workspace.Inspector, projects []domain.ProjectRef, older, newer string) {
	t.Helper()
	status := gitFixtureStatus(t, inspector, projects)
	if !status.Dirty || status.StagedCount != 0 || status.UnstagedCount != 1 || status.UntrackedCount != 0 {
		t.Fatalf("want only an unstaged gitlink change, got %+v", status)
	}
	diff, err := inspector.LocalDiff(t.Context(), projects, domain.DiffOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Files) != 1 || diff.Files[0].Path != "library" || diff.Files[0].Staged ||
		diff.Files[0].Status != domain.DiffFileStatusModified ||
		!strings.Contains(diff.Files[0].Patch, "-Subproject commit "+older) ||
		!strings.Contains(diff.Files[0].Patch, "+Subproject commit "+newer) {
		t.Fatalf("want a patch with both gitlink commits, got %+v", diff)
	}
}

func gitFixtureHead(t *testing.T, repo string) string {
	t.Helper()
	output := runGitCmd(t, repo, "rev-parse", "HEAD")
	// The Git wrapper may emit diagnostics on stderr alongside the SHA.
	return output[strings.LastIndexByte(output, '\n')+1:]
}

func writeGitFixture(t *testing.T, repo, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

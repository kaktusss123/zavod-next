package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q): %v", path, err)
	}
}

func mustCanon(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", path, err)
	}
	return filepath.Clean(resolved)
}

func TestBuildProjectCatalog_RecentsSiblingsStandardRootsAndSecretExclusion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	dataDir := filepath.Join(home, "repos", ".zavod-data")
	secretDir := filepath.Join(home, "repos", "secret-files")

	// Recent repo inside custom parent + sibling repo in same parent.
	customParent := filepath.Join(base, "custom-work")
	recentRepo := filepath.Join(customParent, "zavod-next")
	siblingRepo := filepath.Join(customParent, "agent-kit")
	siblingPlain := filepath.Join(customParent, "notes")
	mustMkdir(t, filepath.Join(recentRepo, ".git"))
	mustMkdir(t, filepath.Join(siblingRepo, ".git"))
	mustMkdir(t, siblingPlain)
	mustMkdir(t, filepath.Join(customParent, ".hidden-dir"))

	// Standard dev root ~/repos with a repo and a worktree.
	reposRoot := filepath.Join(home, "repos")
	stdRepo := filepath.Join(reposRoot, "fleet")
	stdWorktree := filepath.Join(reposRoot, "wt-task")
	mustMkdir(t, filepath.Join(stdRepo, ".git"))
	mustMkdir(t, stdWorktree)
	if err := os.WriteFile(filepath.Join(stdWorktree, ".git"), []byte("gitdir: /somewhere/.git/worktrees/wt-task\n"), 0o644); err != nil {
		t.Fatalf("write worktree .git: %v", err)
	}
	mustMkdir(t, dataDir)
	mustMkdir(t, secretDir)

	// Direct children of $HOME: git repo should be discovered, Library/Desktop must NOT be discovered.
	homeGitRepo := filepath.Join(home, "dotfiles")
	mustMkdir(t, filepath.Join(homeGitRepo, ".git"))
	mustMkdir(t, filepath.Join(home, "Library"))
	mustMkdir(t, filepath.Join(home, "Desktop"))

	missingRecent := filepath.Join(base, "deleted-repo")
	sessionWT := filepath.Join(dataDir, "sessions", "sess-1", "worktrees", "my-app")
	mustMkdir(t, sessionWT)

	ins := New(dataDir, WithHomeDir(home), WithSecretFilesDir(secretDir))
	ts1 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	ts2 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	catalog, err := ins.BuildProjectCatalog(ctx, []domain.RecentProjectRecord{
		{CanonicalPath: mustCanon(t, recentRepo), Kind: domain.ProjectKindDir, LastUsedAt: ts1},
		{CanonicalPath: missingRecent, Kind: domain.ProjectKindRepo, LastUsedAt: ts2},
		{CanonicalPath: mustCanon(t, secretDir), Kind: domain.ProjectKindDir, LastUsedAt: ts1},
		{CanonicalPath: mustCanon(t, sessionWT), Kind: domain.ProjectKindWorktree, LastUsedAt: ts1},
	})
	if err != nil {
		t.Fatalf("BuildProjectCatalog: %v", err)
	}

	canonHome := mustCanon(t, home)
	if catalog.HomeDir != canonHome {
		t.Fatalf("HomeDir = %q, want %q", catalog.HomeDir, canonHome)
	}

	// Secret dir excluded; existing recent gets live kind=repo, missing keeps DB kind=repo with Exists=false.
	if len(catalog.Recent) != 2 {
		t.Fatalf("Recent len = %d (%+v), want 2", len(catalog.Recent), catalog.Recent)
	}
	if catalog.Recent[0].Path != mustCanon(t, recentRepo) || catalog.Recent[0].Kind != domain.ProjectKindRepo || !catalog.Recent[0].Exists {
		t.Fatalf("Recent[0] = %+v", catalog.Recent[0])
	}
	if catalog.Recent[1].Path != missingRecent || catalog.Recent[1].Kind != domain.ProjectKindRepo || catalog.Recent[1].Exists {
		t.Fatalf("Recent[1] = %+v", catalog.Recent[1])
	}

	discoveredByPath := make(map[string]domain.ProjectCatalogEntry, len(catalog.Discovered))
	for _, entry := range catalog.Discovered {
		discoveredByPath[entry.Path] = entry
	}
	for _, want := range []struct {
		path string
		kind domain.ProjectKind
	}{
		{mustCanon(t, siblingRepo), domain.ProjectKindRepo},
		{mustCanon(t, siblingPlain), domain.ProjectKindDir},
		{mustCanon(t, stdRepo), domain.ProjectKindRepo},
		{mustCanon(t, stdWorktree), domain.ProjectKindWorktree},
		{mustCanon(t, homeGitRepo), domain.ProjectKindRepo},
	} {
		got, ok := discoveredByPath[want.path]
		if !ok {
			t.Fatalf("missing discovered path %q in %+v", want.path, catalog.Discovered)
		}
		if got.Kind != want.kind || !got.Exists {
			t.Fatalf("discovered[%q] = %+v, want kind=%q exists=true", want.path, got, want.kind)
		}
	}

	// Must NOT include recent duplicate, hidden dir, protected secret dir, or non-git $HOME folders.
	for _, forbidden := range []string{
		mustCanon(t, recentRepo),
		mustCanon(t, secretDir),
		mustCanon(t, filepath.Join(customParent, ".hidden-dir")),
		mustCanon(t, filepath.Join(home, "Library")),
		mustCanon(t, filepath.Join(home, "Desktop")),
	} {
		if _, found := discoveredByPath[forbidden]; found {
			t.Fatalf("discovered unexpectedly contained %q", forbidden)
		}
	}

	// Git entries sort before plain dirs.
	seenPlain := false
	for _, entry := range catalog.Discovered {
		isGit := entry.Kind == domain.ProjectKindRepo || entry.Kind == domain.ProjectKindWorktree
		if !isGit {
			seenPlain = true
		} else if seenPlain {
			t.Fatalf("git entry %q sorted after plain dir in %+v", entry.Path, catalog.Discovered)
		}
	}

	// Quick roots include ~, parent/dev roots, and /.
	if len(catalog.Roots) < 3 || catalog.Roots[0].Label != "~" || catalog.Roots[len(catalog.Roots)-1].Path != "/" {
		t.Fatalf("Roots = %+v, want ~ first and / last", catalog.Roots)
	}
}

func TestListDirectories_TildeTrailingSlashSymlinkHiddenSecurityAndCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	work := filepath.Join(home, "work")
	repoDir := filepath.Join(work, "alpha-repo")
	plainDir := filepath.Join(work, "beta-dir")
	hiddenDir := filepath.Join(work, ".config")
	targetDir := filepath.Join(base, "external-target")
	secretDir := filepath.Join(work, "secret-files")

	mustMkdir(t, filepath.Join(repoDir, ".git"))
	mustMkdir(t, plainDir)
	mustMkdir(t, hiddenDir)
	mustMkdir(t, targetDir)
	mustMkdir(t, secretDir)
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetDir, filepath.Join(work, "linked-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "does-not-exist"), filepath.Join(work, "broken-link")); err != nil {
		t.Fatal(err)
	}

	ins := New(base, WithHomeDir(home), WithSecretFilesDir(secretDir))

	// Leading ~ and trailing / work; hidden & files & broken symlinks & secret dir are excluded.
	listing, err := ins.ListDirectories(ctx, "~/work/", false)
	if err != nil {
		t.Fatalf("ListDirectories(~/work/): %v", err)
	}
	if listing.CurrentPath != mustCanon(t, work) || listing.ParentPath != mustCanon(t, home) {
		t.Fatalf("listing paths = %+v", listing)
	}
	if len(listing.Entries) != 3 {
		t.Fatalf("entries len = %d (%+v), want 3 (alpha-repo, beta-dir, linked-dir)", len(listing.Entries), listing.Entries)
	}
	if listing.Entries[0].Name != "alpha-repo" || listing.Entries[0].Kind != domain.ProjectKindRepo {
		t.Fatalf("entry[0] = %+v", listing.Entries[0])
	}
	if listing.Entries[2].Name != "linked-dir" || listing.Entries[2].Path != mustCanon(t, targetDir) {
		t.Fatalf("symlink entry = %+v, want canonical target %q", listing.Entries[2], mustCanon(t, targetDir))
	}

	// includeHidden=true appends hidden dirs after non-hidden dirs.
	withHidden, err := ins.ListDirectories(ctx, "~/work", true)
	if err != nil {
		t.Fatalf("ListDirectories(includeHidden=true): %v", err)
	}
	if len(withHidden.Entries) != 4 || !withHidden.Entries[3].Hidden || withHidden.Entries[3].Name != ".config" {
		t.Fatalf("withHidden entries = %+v", withHidden.Entries)
	}

	// Protected secret directory (and nonexistent paths inside it) return ErrForbidden.
	if _, err := ins.ListDirectories(ctx, secretDir, false); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ListDirectories(secretDir) err = %v, want ErrForbidden", err)
	}
	if _, err := ins.ListDirectories(ctx, filepath.Join(secretDir, "nonexistent-key"), false); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ListDirectories(secretDir/nonexistent) err = %v, want ErrForbidden", err)
	}

	// Invalid syntax returns ErrBadRequest; missing returns ErrNotFound; file returns ErrBadRequest.
	for _, bad := range []string{"/tmp/../etc", "relative/path", `C:\work`, "/a//b", "/a\x00b"} {
		if _, err := ins.ListDirectories(ctx, bad, false); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("ListDirectories(%q) err = %v, want ErrBadRequest", bad, err)
		}
	}
	if _, err := ins.ListDirectories(ctx, filepath.Join(work, "missing"), false); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ListDirectories(missing) err = %v, want ErrNotFound", err)
	}
	if _, err := ins.ListDirectories(ctx, filepath.Join(work, "README.md"), false); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("ListDirectories(file) err = %v, want ErrBadRequest", err)
	}

	// Truncation cap at 250 entries.
	bigDir := filepath.Join(base, "big")
	mustMkdir(t, bigDir)
	for idx := 0; idx < maxDirectoryListingResult+5; idx++ {
		mustMkdir(t, filepath.Join(bigDir, fmt.Sprintf("dir-%03d", idx)))
	}
	bigListing, err := ins.ListDirectories(ctx, bigDir, false)
	if err != nil {
		t.Fatalf("ListDirectories(bigDir): %v", err)
	}
	if len(bigListing.Entries) != maxDirectoryListingResult || !bigListing.Truncated {
		t.Fatalf("bigListing len=%d truncated=%v, want %d/true", len(bigListing.Entries), bigListing.Truncated, maxDirectoryListingResult)
	}
}

func TestBuildProjectCatalogDeduplicatesSameFileRoots(t *testing.T) {
	t.Parallel()

	base := mustCanon(t, t.TempDir())
	home := filepath.Join(base, "home")
	projectsDir := filepath.Join(home, "Projects")
	appDir := filepath.Join(projectsDir, "demo-app")
	mustMkdir(t, filepath.Join(appDir, ".git"))

	ins := New(filepath.Join(base, "data"), WithHomeDir(home))
	catalog, err := ins.BuildProjectCatalog(context.Background(), nil)
	if err != nil {
		t.Fatalf("BuildProjectCatalog: %v", err)
	}

	rootCount := 0
	for _, root := range catalog.Roots {
		if root.Label == "~/Projects" || root.Label == "~/projects" {
			rootCount++
			if root.Label != "~/Projects" {
				t.Fatalf("root label = %q, want ~/Projects", root.Label)
			}
		}
	}
	if rootCount != 1 {
		t.Fatalf("expected exactly 1 Projects root, got %d in %+v", rootCount, catalog.Roots)
	}

	appCount := 0
	for _, item := range catalog.Discovered {
		if item.Name == "demo-app" {
			appCount++
		}
	}
	if appCount != 1 {
		t.Fatalf("expected demo-app once in discovered, got %d in %+v", appCount, catalog.Discovered)
	}
}

func TestBuildProjectCatalogConfiguredProjectRootsPrecedenceAndGuards(t *testing.T) {
	t.Parallel()

	base := mustCanon(t, t.TempDir())
	home := filepath.Join(base, "home")
	dataDir := filepath.Join(base, "data")
	customRoot := filepath.Join(home, "custom-lab")
	stdRepos := filepath.Join(home, "repos")
	customRepo := filepath.Join(customRoot, "alpha-svc")
	stdRepo := filepath.Join(stdRepos, "beta-svc")
	secretDir := filepath.Join(dataDir, "secret-files")

	mustMkdir(t, filepath.Join(customRepo, ".git"))
	mustMkdir(t, filepath.Join(stdRepo, ".git"))
	mustMkdir(t, secretDir)

	ins := New(dataDir, WithHomeDir(home))
	ins.SetProjectSettings([]string{
		"~/custom-lab",
		"~/nonexistent-dir",
		secretDir,
		"~/repos",
		"~/custom-lab",
	}, "")

	catalog, err := ins.BuildProjectCatalog(context.Background(), nil)
	if err != nil {
		t.Fatalf("BuildProjectCatalog: %v", err)
	}

	// Quick roots order: ~ first, then configured ~/custom-lab BEFORE standard ~/repos, no secretDir.
	if len(catalog.Roots) < 3 {
		t.Fatalf("expected at least 3 quick roots, got %+v", catalog.Roots)
	}
	if catalog.Roots[0].Label != "~" || catalog.Roots[1].Label != "~/custom-lab" || catalog.Roots[2].Label != "~/repos" {
		t.Fatalf("unexpected quick root order: %+v", catalog.Roots)
	}
	for _, r := range catalog.Roots {
		if r.Path == secretDir {
			t.Fatalf("protected secret dir leaked into quick roots: %+v", catalog.Roots)
		}
	}

	foundCustom, foundStd := false, false
	for _, item := range catalog.Discovered {
		if item.Path == customRepo {
			foundCustom = true
		}
		if item.Path == stdRepo {
			foundStd = true
		}
	}
	if !foundCustom || !foundStd {
		t.Fatalf("discovered = %+v, want both %s and %s", catalog.Discovered, customRepo, stdRepo)
	}
}

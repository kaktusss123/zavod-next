package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestCreateSessionProjectsDisambiguationReplayReadAndDetach(t *testing.T) {
	ctx := context.Background()
	baseDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	st, err := store.Open(ctx, filepath.Join(baseDir, "zavod.sqlite"), store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	eng, err := engine.New(engine.Config{Store: st, Workspace: workspace.New(filepath.Join(baseDir, "data"))})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	assertProjects := func(sessionID string, want map[string]string) {
		t.Helper()
		got, err := st.ListProjects(ctx, sessionID)
		if err != nil {
			t.Fatalf("ListProjects(%q): %v", sessionID, err)
		}
		if len(got) != len(want) {
			t.Fatalf("ListProjects(%q) len = %d (%+v), want %d (%+v)", sessionID, len(got), got, len(want), want)
		}
		gotByName := make(map[string]string, len(got))
		for _, p := range got {
			if prev, dup := gotByName[p.Name]; dup {
				t.Fatalf("ListProjects(%q) duplicate project name %q: %q and %q", sessionID, p.Name, prev, p.CanonicalPath)
			}
			gotByName[p.Name] = p.CanonicalPath
		}
		for name, wantPath := range want {
			if gotPath, ok := gotByName[name]; !ok || gotPath != wantPath {
				t.Fatalf("ListProjects(%q)[%q] = (%q, present=%v), want %q (all=%+v)", sessionID, name, gotPath, ok, wantPath, gotByName)
			}
		}
	}

	dirA, dirB, dirC := filepath.Join(baseDir, "a", "repo"), filepath.Join(baseDir, "b", "repo"), filepath.Join(baseDir, "c", "repo-2")
	outsideDir := filepath.Join(baseDir, "outside", "repo")
	for _, f := range []struct{ dir, name, body string }{
		{dirA, "note.txt", "from-a"}, {dirB, "note.txt", "from-b"},
		{dirC, "note.txt", "from-c"}, {outsideDir, "secret.txt", "outside"},
	} {
		if err := os.MkdirAll(f.dir, 0o700); err != nil {
			t.Fatalf("MkdirAll(%q): %v", f.dir, err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, f.name), []byte(f.body), 0o600); err != nil {
			t.Fatalf("WriteFile(%q): %v", f.name, err)
		}
	}
	linkA := filepath.Join(baseDir, "link-a")
	if err := os.Symlink(dirA, linkA); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	// /a/repo + duplicate symlink + /b/repo + /c/repo-2 -> repo, repo-2 (/c/repo-2), repo-3 (/b/repo).
	cmd := domain.CreateSessionCmd{
		CommandID: "cmd-create-colliding", Title: "Colliding", Harness: "codex",
		ProjectPaths: []string{dirA, linkA, dirB, dirC},
	}
	created, err := eng.CreateSession(ctx, cmd)
	if err != nil || !created.Created {
		t.Fatalf("CreateSession = (%+v, %v), want Created=true", created, err)
	}
	assertProjects(created.Session.ID, map[string]string{
		"repo":   dirA,
		"repo-2": dirC,
		"repo-3": dirB,
	})

	// Replay with identical payload preserves session ID; altered order conflicts.
	if replay, err := eng.CreateSession(ctx, cmd); err != nil || replay.Created || replay.Session.ID != created.Session.ID {
		t.Fatalf("replay = (%+v, %v), want Created=false and ID %q", replay, err, created.Session.ID)
	}
	conflictCmd := cmd
	conflictCmd.ProjectPaths = []string{dirB, dirA, dirC}
	if _, err := eng.CreateSession(ctx, conflictCmd); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("conflicting replay err = %v, want ErrConflict", err)
	}

	// Targeted reads succeed for attached folders and fail for outside/traversal paths.
	for _, tc := range []struct{ path, want string }{
		{"repo/note.txt", "from-a"}, {"repo-3/note.txt", "from-b"},
		{filepath.Join(dirA, "note.txt"), "from-a"}, {filepath.Join(dirB, "note.txt"), "from-b"},
	} {
		if fc, err := eng.ReadFile(ctx, created.Session.ID, tc.path); err != nil || fc.Content != tc.want {
			t.Fatalf("ReadFile(%q) = (%q, %v), want %q", tc.path, fc.Content, err, tc.want)
		}
	}
	for _, denied := range []string{filepath.Join(outsideDir, "secret.txt"), "../outside/repo/secret.txt"} {
		if _, err := eng.ReadFile(ctx, created.Session.ID, denied); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("ReadFile(%q) err = %v, want ErrForbidden", denied, err)
		}
	}

	// Detaching repo-3 revokes dirB access while keeping repo readable.
	if err := eng.DetachProject(ctx, created.Session.ID, "repo-3"); err != nil {
		t.Fatalf("DetachProject(repo-3): %v", err)
	}
	if _, err := eng.ReadFile(ctx, created.Session.ID, filepath.Join(dirB, "note.txt")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ReadFile(detached dirB) err = %v, want ErrForbidden", err)
	}
	if _, err := eng.ReadFile(ctx, created.Session.ID, "repo-3/note.txt"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ReadFile(detached repo-3) err = %v, want ErrNotFound", err)
	}
	if fc, err := eng.ReadFile(ctx, created.Session.ID, "repo/note.txt"); err != nil || fc.Content != "from-a" {
		t.Fatalf("ReadFile(remaining repo) = (%q, %v), want from-a", fc.Content, err)
	}

	// Predefined project name and repeated path are preserved and deduplicated.
	pre, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-predefined", Title: "Predefined", Harness: "codex",
		Projects:     []domain.ProjectRef{{Name: "repo", CanonicalPath: dirC, Kind: domain.ProjectKindDir}},
		ProjectPaths: []string{dirC, dirA, dirB},
	})
	if err != nil {
		t.Fatalf("CreateSession(predefined): %v", err)
	}
	assertProjects(pre.Session.ID, map[string]string{
		"repo":   dirC,
		"repo-2": dirA,
		"repo-3": dirB,
	})
}

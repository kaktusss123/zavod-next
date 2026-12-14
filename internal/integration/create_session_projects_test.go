package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func openProjectIntegrationEnv(t *testing.T) (string, *store.Store, *engine.Engine) {
	t.Helper()
	ctx := context.Background()
	baseDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	st, err := store.OpenSeeded(ctx, filepath.Join(baseDir, "zavod.sqlite"), store.WithNodeID("node-1"), store.WithNodeEpoch("epoch-1"))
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
	return baseDir, st, eng
}

func assertSessionProjects(t *testing.T, ctx context.Context, st *store.Store, sessionID string, want map[string]string) {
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

func writeProjectFiles(t *testing.T, files ...struct{ dir, name, body string }) {
	t.Helper()
	for _, f := range files {
		if err := os.MkdirAll(f.dir, 0o700); err != nil {
			t.Fatalf("MkdirAll(%q): %v", f.dir, err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, f.name), []byte(f.body), 0o600); err != nil {
			t.Fatalf("WriteFile(%q): %v", f.name, err)
		}
	}
}

func readSessionEvent(t *testing.T, sub domain.SessionSubscription) domain.SessionEventPayload {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case ev := <-sub.Events():
		if ev.Kind != domain.StreamEventKindSession {
			t.Fatalf("event kind = %q, want %q", ev.Kind, domain.StreamEventKindSession)
		}
		var payload domain.SessionEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
			t.Fatalf("unmarshal session event: %v", err)
		}
		return payload
	case <-timer.C:
		t.Fatal("timed out waiting for session event")
		return domain.SessionEventPayload{}
	}
}

func TestCreateSessionProjectsDisambiguationReplayReadAndDetach(t *testing.T) {
	ctx := context.Background()
	baseDir, st, eng := openProjectIntegrationEnv(t)

	dirA, dirB, dirC := filepath.Join(baseDir, "a", "repo"), filepath.Join(baseDir, "b", "repo"), filepath.Join(baseDir, "c", "repo-2")
	outsideDir := filepath.Join(baseDir, "outside", "repo")
	writeProjectFiles(t,
		struct{ dir, name, body string }{dirA, "note.txt", "from-a"},
		struct{ dir, name, body string }{dirB, "note.txt", "from-b"},
		struct{ dir, name, body string }{dirC, "note.txt", "from-c"},
		struct{ dir, name, body string }{outsideDir, "secret.txt", "outside"},
	)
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
	assertSessionProjects(t, ctx, st, created.Session.ID, map[string]string{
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

	// Targeted reads succeed for attached folders and ordinary absolute paths; traversal fails.
	for _, tc := range []struct{ path, want string }{
		{"repo/note.txt", "from-a"}, {"repo-3/note.txt", "from-b"},
		{filepath.Join(dirA, "note.txt"), "from-a"}, {filepath.Join(dirB, "note.txt"), "from-b"},
		{filepath.Join(outsideDir, "secret.txt"), "outside"},
	} {
		if fc, err := eng.ReadFile(ctx, created.Session.ID, tc.path); err != nil || fc.Content != tc.want {
			t.Fatalf("ReadFile(%q) = (%q, %v), want %q", tc.path, fc.Content, err, tc.want)
		}
	}
	if _, err := eng.ReadFile(ctx, created.Session.ID, "../outside/repo/secret.txt"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ReadFile(traversal) err = %v, want ErrForbidden", err)
	}

	// Detaching repo-3 removes relative project lookup while absolute host reads and repo keep working.
	if err := eng.DetachProject(ctx, created.Session.ID, "repo-3"); err != nil {
		t.Fatalf("DetachProject(repo-3): %v", err)
	}
	if fc, err := eng.ReadFile(ctx, created.Session.ID, filepath.Join(dirB, "note.txt")); err != nil || fc.Content != "from-b" {
		t.Fatalf("ReadFile(detached abs dirB) = (%q, %v), want from-b", fc.Content, err)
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
	assertSessionProjects(t, ctx, st, pre.Session.ID, map[string]string{
		"repo":   dirC,
		"repo-2": dirA,
		"repo-3": dirB,
	})
}

func TestAttachProjectReattachDuplicateAndConcurrency(t *testing.T) {
	ctx := context.Background()
	baseDir, st, eng := openProjectIntegrationEnv(t)

	dirA := filepath.Join(baseDir, "a", "repo")
	dirB := filepath.Join(baseDir, "b", "repo")
	dirC := filepath.Join(baseDir, "c", "repo")
	dirD := filepath.Join(baseDir, "d", "repo")
	writeProjectFiles(t,
		struct{ dir, name, body string }{dirA, "note.txt", "from-a"},
		struct{ dir, name, body string }{dirB, "note.txt", "from-b"},
		struct{ dir, name, body string }{dirC, "note.txt", "from-c"},
		struct{ dir, name, body string }{dirD, "note.txt", "from-d"},
	)
	linkB := filepath.Join(baseDir, "link-b")
	linkC := filepath.Join(baseDir, "link-c")
	for _, s := range []struct{ target, link string }{{dirB, linkB}, {dirC, linkC}} {
		if err := os.Symlink(s.target, s.link); err != nil {
			t.Fatalf("Symlink(%q): %v", s.link, err)
		}
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-reattach", Title: "Reattach", Harness: "codex",
		ProjectPaths: []string{dirA, dirB},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessID := created.Session.ID
	assertSessionProjects(t, ctx, st, sessID, map[string]string{"repo": dirA, "repo-2": dirB})

	sub, err := eng.SubscribeSession(ctx, sessID, "", 0)
	if err != nil {
		t.Fatalf("SubscribeSession: %v", err)
	}
	defer sub.Close()

	// Detach repo-2, then re-attach /b/repo while /a/repo still owns "repo".
	if err := eng.DetachProject(ctx, sessID, "repo-2"); err != nil {
		t.Fatalf("DetachProject(repo-2): %v", err)
	}
	if ev := readSessionEvent(t, sub); ev.Action != domain.SessionMutationProjectDetached || ev.ProjectName != "repo-2" {
		t.Fatalf("detach event = %+v, want project_detached repo-2", ev)
	}

	attached, err := eng.AttachProject(ctx, sessID, dirB)
	if err != nil {
		t.Fatalf("AttachProject(dirB): %v", err)
	}
	if attached.Name != "repo-2" || attached.CanonicalPath != dirB {
		t.Fatalf("AttachProject(dirB) = %+v, want Name=repo-2 CanonicalPath=%q", attached, dirB)
	}
	assertSessionProjects(t, ctx, st, sessID, map[string]string{"repo": dirA, "repo-2": dirB})
	if ev := readSessionEvent(t, sub); ev.Action != domain.SessionMutationProjectAttached ||
		ev.ProjectName != "repo-2" || ev.Project == nil || ev.Project.Name != "repo-2" || ev.Project.CanonicalPath != dirB {
		t.Fatalf("reattach event = %+v, want project_attached repo-2 (%q)", ev, dirB)
	}

	// Real directories are untouched and both logical names read their target files.
	for _, dir := range []string{dirA, dirB} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("Stat(%q) = (%v, %v), want existing dir", dir, info, err)
		}
	}
	for _, tc := range []struct{ path, want string }{
		{"repo/note.txt", "from-a"},
		{"repo-2/note.txt", "from-b"},
		{filepath.Join(dirB, "note.txt"), "from-b"},
	} {
		if fc, err := eng.ReadFile(ctx, sessID, tc.path); err != nil || fc.Content != tc.want {
			t.Fatalf("ReadFile(%q) = (%q, %v), want %q", tc.path, fc.Content, err, tc.want)
		}
	}

	// Re-attaching the same canonical path (directly or via symlink) conflicts and keeps one link.
	for _, dupPath := range []string{dirB, linkB} {
		if _, err := eng.AttachProject(ctx, sessID, dupPath); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("AttachProject(duplicate %q) err = %v, want ErrConflict", dupPath, err)
		}
	}
	assertSessionProjects(t, ctx, st, sessID, map[string]string{"repo": dirA, "repo-2": dirB})

	// Detaching repo-2 removes relative project lookup while keeping dirA and absolute host reads intact.
	if err := eng.DetachProject(ctx, sessID, "repo-2"); err != nil {
		t.Fatalf("DetachProject(repo-2 #2): %v", err)
	}
	if ev := readSessionEvent(t, sub); ev.Action != domain.SessionMutationProjectDetached || ev.ProjectName != "repo-2" {
		t.Fatalf("second detach event = %+v, want project_detached repo-2", ev)
	}
	if fc, err := eng.ReadFile(ctx, sessID, filepath.Join(dirB, "note.txt")); err != nil || fc.Content != "from-b" {
		t.Fatalf("ReadFile(detached abs dirB) = (%q, %v), want from-b", fc.Content, err)
	}
	if _, err := eng.ReadFile(ctx, sessID, "repo-2/note.txt"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ReadFile(detached repo-2) err = %v, want ErrNotFound", err)
	}

	// Concurrent attach of three distinct same-named dirs plus one symlink duplicate of dirC.
	reqs := []struct {
		raw       string
		canonical string
	}{
		{dirB, dirB},
		{dirC, dirC},
		{linkC, dirC},
		{dirD, dirD},
	}
	type attachOutcome struct {
		canonical string
		ref       domain.ProjectRef
		err       error
	}
	outcomes := make([]attachOutcome, len(reqs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, req := range reqs {
		wg.Add(1)
		go func(idx int, raw, canonical string) {
			defer wg.Done()
			<-start
			ref, err := eng.AttachProject(ctx, sessID, raw)
			outcomes[idx] = attachOutcome{canonical: canonical, ref: ref, err: err}
		}(i, req.raw, req.canonical)
	}
	close(start)
	wg.Wait()

	wantProjects := map[string]string{"repo": dirA}
	nameByPath := map[string]string{dirA: "repo"}
	var cSuccess, cConflict int
	for _, out := range outcomes {
		if out.err != nil {
			if out.canonical == dirC && errors.Is(out.err, domain.ErrConflict) {
				cConflict++
				continue
			}
			t.Fatalf("concurrent AttachProject(%q) err = %v", out.canonical, out.err)
		}
		if out.canonical == dirC {
			cSuccess++
		}
		if out.ref.CanonicalPath != out.canonical {
			t.Fatalf("concurrent AttachProject(%q) CanonicalPath = %q", out.canonical, out.ref.CanonicalPath)
		}
		if prev, dup := wantProjects[out.ref.Name]; dup {
			t.Fatalf("duplicate concurrent name %q for %q and %q", out.ref.Name, prev, out.canonical)
		}
		wantProjects[out.ref.Name] = out.canonical
		nameByPath[out.canonical] = out.ref.Name
	}
	if cSuccess != 1 || cConflict != 1 {
		t.Fatalf("duplicate path race: cSuccess=%d cConflict=%d, want 1, 1", cSuccess, cConflict)
	}
	for _, expectedName := range []string{"repo", "repo-2", "repo-3", "repo-4"} {
		if _, ok := wantProjects[expectedName]; !ok {
			t.Fatalf("missing expected name %q in %+v", expectedName, wantProjects)
		}
	}
	assertSessionProjects(t, ctx, st, sessID, wantProjects)

	// Verify all three concurrent attach events match the committed assignments.
	seenEvents := make(map[string]string, 3)
	for range 3 {
		ev := readSessionEvent(t, sub)
		if ev.Action != domain.SessionMutationProjectAttached || ev.Project == nil || ev.Project.Name != ev.ProjectName {
			t.Fatalf("unexpected concurrent attach event: %+v", ev)
		}
		seenEvents[ev.ProjectName] = ev.Project.CanonicalPath
	}
	for _, path := range []string{dirB, dirC, dirD} {
		name := nameByPath[path]
		if seenEvents[name] != path {
			t.Fatalf("event for %q = %q, want %q", name, seenEvents[name], path)
		}
	}

	// Verify reads hit each directory by its assigned name and detaching one revokes only it.
	for path, wantBody := range map[string]string{dirA: "from-a", dirB: "from-b", dirC: "from-c", dirD: "from-d"} {
		if fc, err := eng.ReadFile(ctx, sessID, nameByPath[path]+"/note.txt"); err != nil || fc.Content != wantBody {
			t.Fatalf("ReadFile(%q/note.txt) = (%q, %v), want %q", nameByPath[path], fc.Content, err, wantBody)
		}
	}
	if err := eng.DetachProject(ctx, sessID, nameByPath[dirC]); err != nil {
		t.Fatalf("DetachProject(%q): %v", nameByPath[dirC], err)
	}
	if _, err := eng.ReadFile(ctx, sessID, nameByPath[dirC]+"/note.txt"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ReadFile(detached rel dirC) err = %v, want ErrNotFound", err)
	}
	if fc, err := eng.ReadFile(ctx, sessID, filepath.Join(dirC, "note.txt")); err != nil || fc.Content != "from-c" {
		t.Fatalf("ReadFile(detached abs dirC) = (%q, %v), want from-c", fc.Content, err)
	}
	if fc, err := eng.ReadFile(ctx, sessID, nameByPath[dirB]+"/note.txt"); err != nil || fc.Content != "from-b" {
		t.Fatalf("ReadFile(remaining dirB) = (%q, %v), want from-b", fc.Content, err)
	}
}

func TestCreateSessionMissingProjectPathAndReplayPriority(t *testing.T) {
	ctx := context.Background()
	baseDir, st, eng := openProjectIntegrationEnv(t)

	validDir := filepath.Join(baseDir, "valid-repo")
	missingDir := filepath.Join(baseDir, "missing-parent", "missing-repo")
	writeProjectFiles(t, struct{ dir, name, body string }{validDir, "note.txt", "ok"})

	cmdID := "cmd-create-missing-path"
	_, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:    cmdID,
		Title:        "Missing project",
		Harness:      "codex",
		ProjectPaths: []string{missingDir},
	})
	if !errors.Is(err, domain.ErrBadRequest) || errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("CreateSession(missing dir) err = %v, want ErrBadRequest (not ErrNotFound)", err)
	}
	if strings.Contains(err.Error(), missingDir) || strings.Contains(strings.ToLower(err.Error()), "no such file") {
		t.Fatalf("CreateSession(missing dir) err = %q, must not leak filesystem details", err.Error())
	}
	if _, rErr := eng.LookupCreateReceipt(ctx, cmdID); !errors.Is(rErr, domain.ErrNotFound) {
		t.Fatalf("LookupCreateReceipt after rejected create = %v, want ErrNotFound", rErr)
	}

	// Fixing the path allows creating the session cleanly.
	fixedCmd := domain.CreateSessionCmd{
		CommandID:    cmdID,
		Title:        "Fixed project",
		Harness:      "codex",
		ProjectPaths: []string{validDir},
	}
	created, err := eng.CreateSession(ctx, fixedCmd)
	if err != nil || !created.Created {
		t.Fatalf("CreateSession(fixed dir) = (%+v, %v), want Created=true", created, err)
	}
	assertSessionProjects(t, ctx, st, created.Session.ID, map[string]string{"valid-repo": validDir})

	// Replay lookup runs before directory validation even if the directory was later removed.
	if err := os.RemoveAll(validDir); err != nil {
		t.Fatalf("RemoveAll(%q): %v", validDir, err)
	}
	replay, err := eng.CreateSession(ctx, fixedCmd)
	if err != nil || replay.Created || replay.Session.ID != created.Session.ID {
		t.Fatalf("replay after dir removal = (%+v, %v), want Created=false and ID %q", replay, err, created.Session.ID)
	}
	conflictCmd := fixedCmd
	conflictCmd.ProjectPaths = []string{missingDir}
	if _, err := eng.CreateSession(ctx, conflictCmd); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("conflicting replay after dir removal err = %v, want ErrConflict", err)
	}

	// AttachProject keeps its existing ErrNotFound classification for missing paths.
	if _, err := eng.AttachProject(ctx, created.Session.ID, missingDir); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("AttachProject(missing dir) err = %v, want ErrNotFound", err)
	}
}

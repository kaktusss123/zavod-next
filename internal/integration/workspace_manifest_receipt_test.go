package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestProjectMutationsSurviveManifestWriteFailure(t *testing.T) {
	ctx := context.Background()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id, dir := created.Session.ID, created.Session.WorkspaceDir
	root := t.TempDir()
	name := filepath.Base(root)

	restore := blockManifestWrite(t, dir, "workspace.json")
	attached, err := eng.AttachProject(ctx, id, root)
	if err != nil || attached.Name != name {
		t.Fatalf("committed attach = %+v, %v", attached, err)
	}
	if _, err := eng.AttachProject(ctx, id, root); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate attach = %v, want conflict", err)
	}
	if err := eng.RestartSession(ctx, id); err != nil {
		t.Fatalf("launch with blocked manifest = %v", err)
	}
	first := drv.latestSession(id)
	if first == nil || len(first.projects) != 1 || first.projects[0].CanonicalPath != attached.CanonicalPath {
		t.Fatalf("launch did not see attached root: %+v", first)
	}
	restore()
	if err := eng.RestartSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	assertManifestProject(t, dir, attached.CanonicalPath, true)

	restore = blockManifestWrite(t, dir, "AGENTS.md")
	if err := eng.DetachProject(ctx, id, name); err != nil {
		t.Fatalf("committed detach = %v", err)
	}
	if err := eng.DetachProject(ctx, id, name); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("duplicate detach = %v, want not found", err)
	}
	restore()
	if err := eng.RestartSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	assertManifestProject(t, dir, attached.CanonicalPath, false)
	if last := drv.latestSession(id); last == nil || last == first || len(last.projects) != 0 {
		t.Fatalf("launch still had the detached root: %+v", last)
	}
}

func TestCreateAndReplaySurviveManifestWriteFailure(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, eng, _ := newRealNodeStack(t, dataDir, newScriptedDriver("codex"), nil)
	defer func() {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
	}()
	root := t.TempDir()
	cmd := domain.CreateSessionCmd{
		CommandID: "create-with-blocked-manifest", SessionID: "known-session",
		Harness: "codex", ProjectPaths: []string{root},
	}
	dir := filepath.Join(dataDir, "sessions", cmd.SessionID)
	blockedPath := filepath.Join(dir, "AGENTS.md")
	if err := os.MkdirAll(blockedPath, 0o700); err != nil {
		t.Fatal(err)
	}

	created, err := eng.CreateSession(ctx, cmd)
	if err != nil || !created.Created || created.CommandID != cmd.CommandID || created.Session.ID != cmd.SessionID || created.Event == nil {
		t.Fatalf("committed create = %+v, %v", created, err)
	}
	replayed, err := eng.CreateSession(ctx, cmd)
	if err != nil || replayed.Created || replayed.CommandID != created.CommandID || replayed.Session.ID != created.Session.ID {
		t.Fatalf("create replay while blocked = %+v, %v", replayed, err)
	}
	snapshot, err := st.ListShellSnapshot(ctx)
	if err != nil || len(snapshot.Items) != 1 || snapshot.Seq != created.Event.Seq {
		t.Fatalf("create replay added state: %+v, %v", snapshot, err)
	}

	if err := os.Remove(blockedPath); err != nil {
		t.Fatal(err)
	}
	replayed, err = eng.CreateSession(ctx, cmd)
	if err != nil || replayed.Created || replayed.Session.ID != created.Session.ID {
		t.Fatalf("create replay after recovery = %+v, %v", replayed, err)
	}
	projects, err := st.ListProjects(ctx, cmd.SessionID)
	if err != nil || len(projects) != 1 {
		t.Fatalf("created projects = %+v, %v", projects, err)
	}
	assertManifestProject(t, dir, projects[0].CanonicalPath, true)
}

func blockManifestWrite(t *testing.T, dir, name string) func() {
	t.Helper()
	path := filepath.Join(dir, name)
	saved := path + ".saved"
	if err := os.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(saved, path); err != nil {
			t.Fatal(err)
		}
	}
}

func assertManifestProject(t *testing.T, dir, project string, want bool) {
	t.Helper()
	for _, name := range []string{"workspace.json", "AGENTS.md"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || strings.Contains(string(raw), project) != want {
			t.Fatalf("%s contains project = %t, want %t; read error = %v", name, !want, want, err)
		}
	}
}

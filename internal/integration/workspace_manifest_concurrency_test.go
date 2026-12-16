package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

type blockedManifestInspector struct {
	domain.WorkspaceInspector
	firstDir chan string
	release  chan struct{}
	writes   atomic.Int32
}

func (i *blockedManifestInspector) SyncAgentManifest(dir string, projects []domain.ProjectRef, task *domain.SessionTask) error {
	if i.writes.Add(1) == 1 {
		i.firstDir <- dir
		<-i.release
	}
	return i.WorkspaceInspector.SyncAgentManifest(dir, projects, task)
}

func TestCreateReplayAndProjectChangesKeepLatestManifest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ws := &blockedManifestInspector{
		WorkspaceInspector: workspace.New(dataDir),
		firstDir:           make(chan string, 1),
		release:            make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(ws.release) })
	eng, err := engine.New(engine.Config{Store: st, Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()
	defer release()

	projectsDir := t.TempDir()
	oldRoot, newRoot := filepath.Join(projectsDir, "old"), filepath.Join(projectsDir, "current")
	for _, path := range []string{oldRoot, newRoot} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	create := domain.CreateSessionCmd{CommandID: "one-create", Harness: "codex", ProjectPaths: []string{oldRoot}}
	type createResult struct {
		value domain.CreateSessionResult
		err   error
	}
	first, replayed := make(chan createResult, 1), make(chan createResult, 1)
	go func() {
		res, err := eng.CreateSession(ctx, create)
		first <- createResult{res, err}
	}()

	var sessionDir string
	select {
	case sessionDir = <-ws.firstDir:
	case <-ctx.Done():
		t.Fatal("first create did not reach manifest write")
	}
	sessionID := filepath.Base(sessionDir)
	if err := os.Rename(oldRoot, filepath.Join(projectsDir, "moved")); err != nil {
		t.Fatal(err)
	}
	go func() {
		res, err := eng.CreateSession(ctx, create)
		replayed <- createResult{res, err}
	}()

	attached, detached := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := eng.AttachProject(ctx, sessionID, newRoot)
		attached <- err
	}()
	waitForProjectCount(t, ctx, st, sessionID, 2)
	go func() { detached <- eng.DetachProject(ctx, sessionID, "old") }()
	waitForProjectCount(t, ctx, st, sessionID, 1)

	// A stalled write for this session must not block other sessions.
	independent := make(chan createResult, 1)
	go func() {
		res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "different-create", Harness: "codex"})
		independent <- createResult{res, err}
	}()
	select {
	case other := <-independent:
		if other.err != nil || !other.value.Created {
			t.Fatalf("independent create: %+v, %v", other.value, other.err)
		}
	case <-ctx.Done():
		t.Fatal("a manifest write blocked another session")
	}

	if writes := ws.writes.Load(); writes != 2 {
		t.Fatalf("same-session writes overlapped, total calls = %d, want 2", writes)
	}
	release()
	for _, op := range []<-chan error{attached, detached} {
		select {
		case err := <-op:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("project mutation did not finish")
		}
	}
	for i, op := range []<-chan createResult{first, replayed} {
		select {
		case res := <-op:
			if res.err != nil || res.value.Created != (i == 0) || res.value.Session.ID != sessionID {
				t.Fatalf("create or replay result = %+v, %v", res.value, res.err)
			}
		case <-ctx.Done():
			t.Fatal("create or replay did not finish")
		}
	}

	dirs, err := os.ReadDir(filepath.Join(dataDir, "sessions"))
	if err != nil || len(dirs) != 2 {
		t.Fatalf("create replay allocated a workspace: %v, %v", dirs, err)
	}
	manifest, err := os.ReadFile(filepath.Join(sessionDir, "workspace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Projects []domain.ProjectRef
	}
	if err := json.Unmarshal(manifest, &saved); err != nil || len(saved.Projects) != 1 || saved.Projects[0].Name != "current" {
		t.Fatalf("project manifest = %s, %v", manifest, err)
	}
	agents, err := os.ReadFile(filepath.Join(sessionDir, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agents), newRoot) || strings.Contains(string(agents), oldRoot) {
		t.Fatalf("AGENTS.md has stale project roots: %s, %v", agents, err)
	}

	conflict := create
	conflict.Title = "different body"
	if _, err := eng.CreateSession(ctx, conflict); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("different body with same command ID: %v", err)
	}
	if err := eng.DeleteSession(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CreateSession(ctx, create); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("deleted session create retry = %v, want not found", err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "one-create", BodyHash: "different-hash", Harness: "codex",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("direct Store bypassed deleted command reservation: %v", err)
	}
}

func waitForProjectCount(t *testing.T, ctx context.Context, st *store.Store, sessionID string, count int) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		projects, err := st.ListProjects(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if len(projects) == count {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("project count stayed at %d, want %d while manifest write is blocked", len(projects), count)
		}
	}
}

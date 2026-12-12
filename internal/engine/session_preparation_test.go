package engine_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type preparationWorkspace struct {
	mockWorkspace
	calls int
	last  domain.SessionGitOptions
}

func (w *preparationWorkspace) CanonicalizeProject(path string) (domain.ProjectRef, error) {
	if path == "/link" {
		path = "/repo"
	}
	return w.mockWorkspace.CanonicalizeProject(path)
}

func (w *preparationWorkspace) PrepareSessionProjects(_ context.Context, _ string, projects []domain.ProjectRef, _ string, opts domain.SessionGitOptions) ([]domain.ProjectRef, func(), error) {
	w.calls++
	w.last = opts
	if opts.BaseByProject["/repo"] == "refs/heads/missing" {
		return nil, nil, &domain.ProjectPreparationError{Path: "/repo", Reason: "base_missing", Message: "missing branch"}
	}
	return projects, nil, nil
}

func TestSessionPreparationUsesSelectedPathsAndRespectsReplay(t *testing.T) {
	ws := &preparationWorkspace{}
	eng, err := engine.New(engine.Config{Store: newMockStore("node", "epoch"), Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	cmd := domain.CreateSessionCmd{
		CommandID: "test-selection", Harness: "codex", WorktreeBranch: "feat/example",
		ProjectPaths: []string{"/link"}, SessionGitOptions: domain.SessionGitOptions{SyncRepos: true},
	}
	cmd.BaseByProject = map[string]string{"/other": "refs/heads/main"}
	if _, err := eng.CreateSession(ctx, cmd); !errors.Is(err, domain.ErrBadRequest) || ws.calls != 0 {
		t.Fatalf("unexpected preparation for unselected path: %v, calls %d", err, ws.calls)
	}
	cmd.BaseByProject = map[string]string{"/link": "refs/heads/missing"}
	var failure *domain.ProjectPreparationError
	if _, err := eng.CreateSession(ctx, cmd); !errors.As(err, &failure) || failure.Path != "/link" || ws.calls != 1 {
		t.Fatalf("expected failure on original path, got %v, calls %d", err, ws.calls)
	}
	cmd.BaseByProject["/link"] = "refs/heads/release"
	created, err := eng.CreateSession(ctx, cmd)
	if err != nil || !created.Created || !ws.last.SyncRepos || ws.last.BaseByProject["/repo"] != "refs/heads/release" {
		t.Fatalf("preparation: %+v, %v", ws.last, err)
	}
	replayed, err := eng.CreateSession(ctx, cmd)
	if err != nil || replayed.Created || replayed.Session.ID != created.Session.ID || ws.calls != 2 {
		t.Fatalf("replayed: %+v, %v, calls %d", replayed, err, ws.calls)
	}
	cmd.SyncRepos = false
	if _, err := eng.CreateSession(ctx, cmd); !errors.Is(err, domain.ErrConflict) || ws.calls != 2 {
		t.Fatalf("changed sync mode: %v, calls %d", err, ws.calls)
	}
	cmd.SyncRepos = true
	cmd.BaseByProject["/link"] = "refs/heads/main"
	if _, err := eng.CreateSession(ctx, cmd); !errors.Is(err, domain.ErrConflict) || ws.calls != 2 {
		t.Fatalf("changed base: %v, calls %d", err, ws.calls)
	}
}

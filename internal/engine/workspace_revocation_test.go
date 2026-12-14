package engine_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type blockingWorkspace struct {
	*mockWorkspace
	nextBinding atomic.Int64

	onReadFile         func(reqPath string)
	onLocalDiff        func(projects []domain.ProjectRef, opts domain.DiffOpts) domain.WorkspaceDiff
	onInspectWorkspace func(projects []domain.ProjectRef)
}

func (w *blockingWorkspace) CanonicalizeProject(rawPath string) (domain.ProjectRef, error) {
	ref, err := w.mockWorkspace.CanonicalizeProject(rawPath)
	if err != nil {
		return domain.ProjectRef{}, err
	}
	ref.BindingID = fmt.Sprintf("binding-%d", w.nextBinding.Add(1))
	return ref, nil
}

func (w *blockingWorkspace) ReadAuthorizedFile(ctx context.Context, sessionDir string, projects []domain.ProjectRef, reqPath string) (domain.FileContent, error) {
	if w.onReadFile != nil {
		w.onReadFile(reqPath)
	}
	return domain.FileContent{Path: reqPath, Content: "sensitive-project-bytes", SizeBytes: 23}, nil
}

func (w *blockingWorkspace) LocalDiff(ctx context.Context, projects []domain.ProjectRef, opts domain.DiffOpts) (domain.WorkspaceDiff, error) {
	if w.onLocalDiff != nil {
		return w.onLocalDiff(projects, opts), nil
	}
	return domain.WorkspaceDiff{
		Files: []domain.DiffFile{{ProjectName: "repo", Path: "secret.txt", Patch: "+leaked"}},
	}, nil
}

func (w *blockingWorkspace) InspectWorkspace(ctx context.Context, projects []domain.ProjectRef) (domain.WorkspaceView, error) {
	if w.onInspectWorkspace != nil {
		w.onInspectWorkspace(projects)
	}
	return w.mockWorkspace.InspectWorkspace(ctx, projects)
}

func newRevocationTestEngine(t *testing.T, ws *blockingWorkspace) (*engine.Engine, string) {
	t.Helper()
	ctx := context.Background()
	st := newMockStore("node-1", "epoch-1")
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ws,
		Drivers:   map[string]domain.HarnessDriver{"codex": &mockDriver{name: "codex"}},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	sess := createTestSession(t, eng, "codex")
	return eng, sess.ID
}

func TestReadFileRejectsConcurrentProjectDetachAndRebind(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name      string
		reqPath   string
		mutate    func(t *testing.T, eng *engine.Engine, sessionID string)
		wantErr   error
		wantAllow bool
	}{
		{
			name:    "absolute path survives project detach mid-read",
			reqPath: "/srv/a/repo/file.txt",
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DetachProject(ctx, sessionID, "repo"); err != nil {
					t.Fatalf("DetachProject: %v", err)
				}
			},
			wantAllow: true,
		},
		{
			name:    "relative project path detached mid-read",
			reqPath: "repo/file.txt",
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DetachProject(ctx, sessionID, "repo"); err != nil {
					t.Fatalf("DetachProject: %v", err)
				}
			},
			wantErr: domain.ErrForbidden,
		},
		{
			name:    "relative project path rebound to different path mid-read",
			reqPath: "repo/file.txt",
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DetachProject(ctx, sessionID, "repo"); err != nil {
					t.Fatalf("DetachProject: %v", err)
				}
				if _, err := eng.AttachProject(ctx, sessionID, "/srv/b/repo"); err != nil {
					t.Fatalf("AttachProject(/srv/b/repo): %v", err)
				}
			},
			wantErr: domain.ErrForbidden,
		},
		{
			name:    "relative project path re-attached with new bindingId mid-read",
			reqPath: "repo/file.txt",
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DetachProject(ctx, sessionID, "repo"); err != nil {
					t.Fatalf("DetachProject: %v", err)
				}
				if _, err := eng.AttachProject(ctx, sessionID, "/srv/a/repo"); err != nil {
					t.Fatalf("AttachProject(/srv/a/repo): %v", err)
				}
			},
			wantErr: domain.ErrForbidden,
		},
		{
			name:    "session deleted mid-read of project file",
			reqPath: "/srv/a/repo/file.txt",
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DeleteSession(ctx, sessionID); err != nil {
					t.Fatalf("DeleteSession: %v", err)
				}
			},
			wantErr: domain.ErrNotFound,
		},
		{
			name:    "session deleted mid-read of session dir file",
			reqPath: "notes.md",
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DeleteSession(ctx, sessionID); err != nil {
					t.Fatalf("DeleteSession: %v", err)
				}
			},
			wantErr: domain.ErrNotFound,
		},
		{
			name:    "unrelated project detached mid-read still succeeds",
			reqPath: "/srv/a/repo/file.txt",
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DetachProject(ctx, sessionID, "other"); err != nil {
					t.Fatalf("DetachProject(other): %v", err)
				}
			},
			wantAllow: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			ws := &blockingWorkspace{
				mockWorkspace: &mockWorkspace{},
				onReadFile: func(string) {
					close(entered)
					<-release
				},
			}
			eng, sessionID := newRevocationTestEngine(t, ws)
			if _, err := eng.AttachProject(ctx, sessionID, "/srv/a/repo"); err != nil {
				t.Fatalf("AttachProject(repo): %v", err)
			}
			if _, err := eng.AttachProject(ctx, sessionID, "/srv/a/other"); err != nil {
				t.Fatalf("AttachProject(other): %v", err)
			}

			type readRes struct {
				fc  domain.FileContent
				err error
			}
			done := make(chan readRes, 1)
			go func() {
				fc, err := eng.ReadFile(ctx, sessionID, tc.reqPath)
				done <- readRes{fc: fc, err: err}
			}()

			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("ReadFile did not enter workspace I/O")
			}

			tc.mutate(t, eng, sessionID)
			close(release)

			res := <-done
			if tc.wantAllow {
				if res.err != nil || res.fc.Content != "sensitive-project-bytes" {
					t.Fatalf("ReadFile = (%+v, %v), want allowed content", res.fc, res.err)
				}
				return
			}
			if !errors.Is(res.err, tc.wantErr) {
				t.Fatalf("ReadFile err = %v, want %v (content=%q)", res.err, tc.wantErr, res.fc.Content)
			}
			if res.fc.Content != "" {
				t.Fatalf("revoked ReadFile leaked content %q", res.fc.Content)
			}
		})
	}
}

func TestLocalDiffRejectsConcurrentProjectDetachAndRebind(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name   string
		opts   domain.DiffOpts
		mutate func(t *testing.T, eng *engine.Engine, sessionID string)
		want   error
	}{
		{
			name: "filtered project detached mid-diff",
			opts: domain.DiffOpts{Project: "repo"},
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DetachProject(ctx, sessionID, "repo"); err != nil {
					t.Fatalf("DetachProject: %v", err)
				}
			},
			want: domain.ErrForbidden,
		},
		{
			name: "filtered project rebound to same name mid-diff",
			opts: domain.DiffOpts{Project: "repo"},
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DetachProject(ctx, sessionID, "repo"); err != nil {
					t.Fatalf("DetachProject: %v", err)
				}
				if _, err := eng.AttachProject(ctx, sessionID, "/srv/b/repo"); err != nil {
					t.Fatalf("AttachProject(/srv/b/repo): %v", err)
				}
			},
			want: domain.ErrForbidden,
		},
		{
			name: "unfiltered diff rejects when any inspected project is detached mid-diff",
			opts: domain.DiffOpts{},
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DetachProject(ctx, sessionID, "repo"); err != nil {
					t.Fatalf("DetachProject: %v", err)
				}
			},
			want: domain.ErrForbidden,
		},
		{
			name: "session deleted mid-diff",
			opts: domain.DiffOpts{Project: "repo"},
			mutate: func(t *testing.T, eng *engine.Engine, sessionID string) {
				if err := eng.DeleteSession(ctx, sessionID); err != nil {
					t.Fatalf("DeleteSession: %v", err)
				}
			},
			want: domain.ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			ws := &blockingWorkspace{
				mockWorkspace: &mockWorkspace{},
				onLocalDiff: func(_ []domain.ProjectRef, _ domain.DiffOpts) domain.WorkspaceDiff {
					close(entered)
					<-release
					return domain.WorkspaceDiff{
						Files: []domain.DiffFile{{ProjectName: "repo", Path: "a.go", Patch: "+secret"}},
					}
				},
			}
			eng, sessionID := newRevocationTestEngine(t, ws)
			if _, err := eng.AttachProject(ctx, sessionID, "/srv/a/repo"); err != nil {
				t.Fatalf("AttachProject(repo): %v", err)
			}

			type diffRes struct {
				diff domain.WorkspaceDiff
				err  error
			}
			done := make(chan diffRes, 1)
			go func() {
				diff, err := eng.LocalDiff(ctx, sessionID, tc.opts)
				done <- diffRes{diff: diff, err: err}
			}()

			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("LocalDiff did not enter workspace I/O")
			}

			tc.mutate(t, eng, sessionID)
			close(release)

			res := <-done
			if !errors.Is(res.err, tc.want) {
				t.Fatalf("LocalDiff err = %v, want %v (files=%d)", res.err, tc.want, len(res.diff.Files))
			}
			if len(res.diff.Files) != 0 {
				t.Fatalf("revoked LocalDiff leaked %d diff files", len(res.diff.Files))
			}
		})
	}
}

func TestInspectWorkspaceDropsRevokedProjectAfterIO(t *testing.T) {
	ctx := context.Background()
	entered := make(chan struct{})
	release := make(chan struct{})

	ws := &blockingWorkspace{
		mockWorkspace: &mockWorkspace{},
		onInspectWorkspace: func([]domain.ProjectRef) {
			close(entered)
			<-release
		},
	}
	eng, sessionID := newRevocationTestEngine(t, ws)
	if _, err := eng.AttachProject(ctx, sessionID, "/srv/a/repo"); err != nil {
		t.Fatalf("AttachProject(repo): %v", err)
	}
	if _, err := eng.AttachProject(ctx, sessionID, "/srv/a/keep"); err != nil {
		t.Fatalf("AttachProject(keep): %v", err)
	}

	type viewRes struct {
		view domain.WorkspaceView
		err  error
	}
	done := make(chan viewRes, 1)
	go func() {
		view, err := eng.InspectWorkspace(ctx, sessionID)
		done <- viewRes{view: view, err: err}
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("InspectWorkspace did not enter workspace I/O")
	}

	if err := eng.DetachProject(ctx, sessionID, "repo"); err != nil {
		t.Fatalf("DetachProject(repo): %v", err)
	}
	close(release)

	res := <-done
	if res.err != nil {
		t.Fatalf("InspectWorkspace err = %v, want nil", res.err)
	}
	if len(res.view.Projects) != 1 || res.view.Projects[0].Project.Name != "keep" {
		t.Fatalf("InspectWorkspace returned %+v, want only still-bound project keep", res.view.Projects)
	}
}

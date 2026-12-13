package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestVisualizationSnapshots(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ins := workspace.New(dataDir)
	create := func(id string) domain.Session {
		t.Helper()
		dir, err := ins.EnsureSessionDir(id)
		if err != nil {
			t.Fatal(err)
		}
		return domain.Session{ID: id, WorkspaceDir: dir}
	}
	s, other := create("session"), create("other")
	first := "<button>First</button>"
	key, err := workspace.PublishVisualization(s.WorkspaceDir, first)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := workspace.PublishVisualization(s.WorkspaceDir, first)
	if err != nil || retry != key {
		t.Fatalf("retry: %q, %v", retry, err)
	}
	next, err := workspace.PublishVisualization(s.WorkspaceDir, "<button>Second</button>")
	if err != nil || key == next {
		t.Fatalf("edit: %q, %v", next, err)
	}
	reopened := workspace.New(dataDir)
	page, err := reopened.ReadVisualization(ctx, s, key)
	if err != nil || page.Content != first || page.Path != key || page.Truncated || page.Binary {
		t.Fatalf("reopen: %+v, %v", page, err)
	}
	if _, err := reopened.ReadVisualization(ctx, other, key); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other session: %v", err)
	}
	file := filepath.Join(s.WorkspaceDir, "visualizations", strings.TrimPrefix(key, "zavod-viz:")+".html")
	if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ReadVisualization(ctx, s, key); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("modified: %v", err)
	}
}

func TestCodexVisualizationBoundToNativeThread(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	ins := workspace.New(t.TempDir(), workspace.WithHomeDir(home))
	dir, err := ins.EnsureSessionDir("demo")
	if err != nil {
		t.Fatal(err)
	}
	sess := domain.Session{ID: "demo", WorkspaceDir: dir, Harness: "codex", NativeSessionID: "thread-1"}
	const key = "zavod-viz:codex/thread-1/chart.html"
	src := filepath.Join(home, ".codex", "visualizations", "thread-1")
	if err := os.MkdirAll(src, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(src, "chart.html")
	if err := os.WriteFile(file, []byte("<p>Original</p>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(src, "alias.html")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"zavod-viz:codex/thread-1/alias.html", "zavod-viz:codex/thread-2/chart.html", "zavod-viz:codex/thread-1/../chart.html", "zavod-viz:codex/thread-1/x.json", "zavod-viz:" + file} {
		if _, err := ins.ReadVisualization(ctx, sess, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	for range 2 {
		result, err := ins.ReadVisualization(ctx, sess, key)
		if err != nil || result.Content != "<p>Original</p>" || result.Path != key {
			t.Fatalf("snapshot: %+v %v", result, err)
		}
		if err := os.WriteFile(file, []byte("<p>Edited</p>"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sess.Harness = "pi"
	if _, err := ins.ReadVisualization(ctx, sess, key); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("wrong driver: %v", err)
	}
}

func TestVisualizationPublicationLimits(t *testing.T) {
	ins := workspace.New(t.TempDir())
	dir, err := ins.EnsureSessionDir("test")
	if err != nil {
		t.Fatal(err)
	}
	for _, html := range []string{" ", strings.Repeat("x", 1<<20+1), "bad\x00", "\xff"} {
		if _, err := workspace.PublishVisualization(dir, html); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("input %d bytes: %v", len(html), err)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "visualizations")); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.PublishVisualization(dir, "<b>ok</b>"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("symlink: %v", err)
	}
}

package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

func TestPublishVisualizationFileSnapshotsAndContainment(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	outsideDir := t.TempDir()
	ins := workspace.New(dataDir)
	dir, err := ins.EnsureSessionDir("file-pub")
	if err != nil {
		t.Fatal(err)
	}
	sess := domain.Session{ID: "file-pub", WorkspaceDir: dir}

	const firstHTML = "<style>.box{color:var(--primary)}</style><div class=\"box\">v1</div>"
	const secondHTML = "<div>v2</div>"

	rootDraft := filepath.Join(dir, "draft.html")
	if err := os.WriteFile(rootDraft, []byte(firstHTML), 0600); err != nil {
		t.Fatal(err)
	}
	nestedDir := filepath.Join(dir, "drafts", "v4")
	if err := os.MkdirAll(nestedDir, 0700); err != nil {
		t.Fatal(err)
	}
	nestedDraft := filepath.Join(nestedDir, "view.HTM")
	if err := os.WriteFile(nestedDraft, []byte(firstHTML), 0600); err != nil {
		t.Fatal(err)
	}

	inlineKey, err := workspace.PublishVisualization(dir, firstHTML)
	if err != nil {
		t.Fatal(err)
	}
	relKey, err := workspace.PublishVisualizationFile(ctx, dir, "draft.html")
	if err != nil || relKey != inlineKey {
		t.Fatalf("relative root publish: key=%q want=%q err=%v", relKey, inlineKey, err)
	}
	nestedRelKey, err := workspace.PublishVisualizationFile(ctx, dir, "drafts/v4/view.HTM")
	if err != nil || nestedRelKey != inlineKey {
		t.Fatalf("nested relative publish: key=%q want=%q err=%v", nestedRelKey, inlineKey, err)
	}
	absKey, err := workspace.PublishVisualizationFile(ctx, dir, nestedDraft)
	if err != nil || absKey != inlineKey {
		t.Fatalf("absolute in-session publish: key=%q want=%q err=%v", absKey, inlineKey, err)
	}

	// Mutating or removing the draft must not alter the published snapshot.
	if err := os.WriteFile(rootDraft, []byte(secondHTML), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(nestedDraft); err != nil {
		t.Fatal(err)
	}
	snap, err := ins.ReadVisualization(ctx, sess, relKey)
	if err != nil || snap.Content != firstHTML {
		t.Fatalf("original snapshot mutated: %+v %v", snap, err)
	}
	updatedKey, err := workspace.PublishVisualizationFile(ctx, dir, "draft.html")
	if err != nil || updatedKey == relKey {
		t.Fatalf("republish edited draft: key=%q prev=%q err=%v", updatedKey, relKey, err)
	}
	updatedSnap, err := ins.ReadVisualization(ctx, sess, updatedKey)
	if err != nil || updatedSnap.Content != secondHTML {
		t.Fatalf("updated snapshot: %+v %v", updatedSnap, err)
	}

	// Missing files and missing parent directories map to ErrNotFound.
	for _, missing := range []string{"missing.html", "no-such-dir/page.html"} {
		if _, err := workspace.PublishVisualizationFile(ctx, dir, missing); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing %q: got %v, want ErrNotFound", missing, err)
		}
	}

	// Prepare fixtures for forbidden paths.
	outsideFile := filepath.Join(outsideDir, "secret.html")
	if err := os.WriteFile(outsideFile, []byte("<b>outside</b>"), 0600); err != nil {
		t.Fatal(err)
	}
	uploadFile := filepath.Join(dir, "uploads", "att.html")
	if err := os.WriteFile(uploadFile, []byte("<b>upload</b>"), 0600); err != nil {
		t.Fatal(err)
	}
	nonHTML := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(nonHTML, []byte("<b>txt</b>"), 0600); err != nil {
		t.Fatal(err)
	}
	nestedSibling := filepath.Join(nestedDir, "sibling.html")
	if err := os.WriteFile(nestedSibling, []byte("<b>nested</b>"), 0600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"link-out.html":          outsideFile,
		"link-in.html":           rootDraft,
		"link-dir":               outsideDir,
		"rel-link-draft.html":    "draft.html",
		"rel-link-upload.html":   "uploads/att.html",
		"rel-link-txt.html":      "notes.txt",
		"rel-link-dangling.html": "does-not-exist.html",
		"rel-link-uploads-dir":   "uploads",
		"drafts/rel-nested.html": "v4/sibling.html",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir.html"), 0700); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(dir, "pipe.html")
	if err := syscall.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatal(err)
	}

	forbidden := []string{
		outsideFile,
		outsideDir + "/",
		"../outside.html",
		"drafts/../../outside.html",
		dir + "/drafts/../draft.html",
		"uploads/att.html",
		"uploads/",
		"Uploads/att.html",
		uploadFile,
		"link-out.html",
		"link-in.html",
		"link-dir/secret.html",
		"rel-link-draft.html",
		"rel-link-upload.html",
		"rel-link-txt.html",
		"rel-link-dangling.html",
		"rel-link-uploads-dir/att.html",
		"drafts/rel-nested.html",
		"subdir.html",
		"pipe.html",
		".",
		dir,
		`drafts\v4.html`,
		"draft.html\x00",
	}
	for _, bad := range forbidden {
		if _, err := workspace.PublishVisualizationFile(ctx, dir, bad); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("forbidden %q: got %v, want ErrForbidden", bad, err)
		}
	}

	// Prepare fixtures for bad-request paths and contents.
	badContentFiles := map[string][]byte{
		"empty.html":    []byte(""),
		"spaces.html":   []byte("   \n\t "),
		"oversize.html": []byte(strings.Repeat("a", 1<<20+1)),
		"nul.html":      []byte("<b>\x00</b>"),
		"badutf8.html":  []byte{0xff, 0xfe},
	}
	badRequests := []string{"", "   ", "draft.html/", "notes.txt", "AGENTS.md", "workspace.json"}
	for name, content := range badContentFiles {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
		badRequests = append(badRequests, name)
	}
	for _, bad := range badRequests {
		if _, err := workspace.PublishVisualizationFile(ctx, dir, bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("bad request %q: got %v, want ErrBadRequest", bad, err)
		}
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := workspace.PublishVisualizationFile(canceledCtx, dir, "draft.html"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: got %v, want context.Canceled", err)
	}
}

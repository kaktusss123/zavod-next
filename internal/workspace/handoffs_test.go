package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestWriteAndReadHandoffFilesPermissionsAndSafety(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ins := New(dataDir)
	sessDir, err := ins.EnsureSessionDir("sess-handoff-1")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	briefPath, transcriptPath, err := ins.WriteHandoffFiles(
		sessDir,
		"handoff-1",
		[]byte("# Brief\nhello"),
		[]byte("# Transcript\nfull history"),
	)
	if err != nil {
		t.Fatalf("WriteHandoffFiles: %v", err)
	}
	if briefPath != "handoffs/handoff-1-brief.md" || transcriptPath != "handoffs/handoff-1-transcript.md" {
		t.Fatalf("unexpected relative paths: brief=%q transcript=%q", briefPath, transcriptPath)
	}

	dirInfo, err := os.Stat(filepath.Join(sessDir, "handoffs"))
	if err != nil {
		t.Fatalf("stat handoffs dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("handoffs dir perm = %o, want 0700", perm)
	}
	for _, rel := range []string{briefPath, transcriptPath} {
		fi, err := os.Stat(filepath.Join(sessDir, rel))
		if err != nil {
			t.Fatalf("stat %s: %v", rel, err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s perm = %o, want 0600", rel, perm)
		}
	}

	gotBrief, err := ins.ReadHandoffFile(sessDir, briefPath)
	if err != nil || string(gotBrief) != "# Brief\nhello" {
		t.Fatalf("ReadHandoffFile(brief) = (%q, %v)", string(gotBrief), err)
	}
	gotTranscript, err := ins.ReadHandoffFile(sessDir, transcriptPath)
	if err != nil || string(gotTranscript) != "# Transcript\nfull history" {
		t.Fatalf("ReadHandoffFile(transcript) = (%q, %v)", string(gotTranscript), err)
	}

	// Reject traversal and non-handoffs paths.
	for _, bad := range []string{
		"../secret.txt",
		"handoffs/../workspace.json",
		"uploads/att-1.txt",
		"handoffs/sub/file.md",
		"/etc/passwd",
	} {
		if _, err := ins.ReadHandoffFile(sessDir, bad); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("ReadHandoffFile(%q) err = %v, want ErrForbidden", bad, err)
		}
	}

	// Reject symlinks inside handoffs/.
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(sessDir, "handoffs", "link-brief.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := ins.ReadHandoffFile(sessDir, "handoffs/link-brief.md"); err == nil {
		t.Fatalf("expected symlink read inside handoffs/ to fail")
	}
}

func TestReadVisualizationWithAuthorizedHistoricalCodexThread(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	home := t.TempDir()
	dataDir := t.TempDir()

	ins := New(dataDir, WithHomeDir(home))

	sessDir, err := ins.EnsureSessionDir("sess-codex-viz")
	if err != nil {
		t.Fatalf("EnsureSessionDir: %v", err)
	}

	vizDir := filepath.Join(home, ".codex", "visualizations", "codex-thread-42")
	if err := os.MkdirAll(vizDir, 0o700); err != nil {
		t.Fatalf("mkdir codex viz: %v", err)
	}
	wantHTML := "<!doctype html><html><body>historical codex chart</body></html>"
	if err := os.WriteFile(filepath.Join(vizDir, "chart.html"), []byte(wantHTML), 0o600); err != nil {
		t.Fatalf("write chart.html: %v", err)
	}

	// Session has since switched to agy with a different native session ID.
	switchedSess := domain.Session{
		ID:              "sess-codex-viz",
		Harness:         "agy",
		NativeSessionID: "agy-thread-99",
		WorkspaceDir:    sessDir,
	}
	key := "zavod-viz:codex/codex-thread-42/chart.html"

	// Without historical thread authorization, reading fails with ErrForbidden.
	if _, err := ins.ReadVisualization(ctx, switchedSess, key); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ReadVisualization without historical auth err = %v, want ErrForbidden", err)
	}

	// With historical thread authorization matching codex-thread-42, reading succeeds.
	fc, err := ins.ReadVisualizationWithAuthorizedThread(ctx, switchedSess, key, func(threadID string) (bool, error) {
		return threadID == "codex-thread-42", nil
	})
	if err != nil {
		t.Fatalf("ReadVisualizationWithAuthorizedThread: %v", err)
	}
	if fc.Content != wantHTML {
		t.Fatalf("viz content = %q, want %q", fc.Content, wantHTML)
	}

	// Unauthorized thread ID still fails with ErrForbidden.
	if _, err := ins.ReadVisualizationWithAuthorizedThread(ctx, switchedSess, "zavod-viz:codex/other-thread/chart.html", func(threadID string) (bool, error) {
		return threadID == "codex-thread-42", nil
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unauthorized thread err = %v, want ErrForbidden", err)
	}
}

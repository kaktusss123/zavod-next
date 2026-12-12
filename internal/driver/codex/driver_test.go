package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestHelperCodexInternal(t *testing.T) {
	if os.Getenv("ZAVOD_CODEX_INTERNAL_HELPER") != "fail_initialize" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadBytes('\n')
	if err == nil && len(line) > 0 {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if json.Unmarshal(line, &req) == nil && len(req.ID) > 0 {
			resp, _ := json.Marshal(map[string]any{
				"id": req.ID,
				"error": map[string]any{
					"code":    -32000,
					"message": "initialize rejected",
				},
			})
			_, _ = os.Stdout.Write(append(resp, '\n'))
		}
	}
	time.Sleep(10 * time.Second)
	os.Exit(0)
}

type handshakeExitSink struct {
	domain.DriverEventSink
	exited chan int64
}

func (s handshakeExitSink) OnProcessExit(_ context.Context, launchID int64, _ error) {
	s.exited <- launchID
}

func TestStartHandshakeFailureWithCloseFailureWrapsErrCloseFailed(t *testing.T) {
	d := New(Config{
		BinaryPath:  os.Args[0],
		BaseArgs:    []string{"-test.run=^TestHelperCodexInternal$"},
		ExtraEnv:    map[string]string{"ZAVOD_CODEX_INTERNAL_HELPER": "fail_initialize"},
		CloseGrace:  50 * time.Millisecond,
		InitTimeout: 2 * time.Second,
	})
	d.closeTransport = func(_ context.Context, tr *transport.JsonRpcStdioTransport) error {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = tr.Close(ctx)
		})
		return context.DeadlineExceeded
	}

	exited := make(chan int64, 1)
	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID:       "s-init-close-fail",
		LaunchAttemptID: 1,
		WorkspaceDir:    t.TempDir(),
	}, nil, handshakeExitSink{exited: exited})
	if sess == nil {
		t.Fatalf("expected a process handle when close failed")
	}
	if !errors.Is(err, domain.ErrCloseFailed) {
		t.Fatalf("expected domain.ErrCloseFailed when tr.Close fails after handshake error, got %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected wrapped close error DeadlineExceeded, got %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := sess.Close(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-exited:
		if id != 1 {
			t.Fatalf("exit for launch %d", id)
		}
	case <-ctx.Done():
		t.Fatal("late exit was suppressed after handshake failure")
	}
}

func TestStartHandshakeFailureWithCleanCloseDoesNotWrapErrCloseFailed(t *testing.T) {
	d := New(Config{
		BinaryPath:  os.Args[0],
		BaseArgs:    []string{"-test.run=^TestHelperCodexInternal$"},
		ExtraEnv:    map[string]string{"ZAVOD_CODEX_INTERNAL_HELPER": "fail_initialize"},
		CloseGrace:  50 * time.Millisecond,
		InitTimeout: 2 * time.Second,
	})

	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID:       "s-init-close-ok",
		LaunchAttemptID: 2,
		WorkspaceDir:    t.TempDir(),
	}, nil, nil)
	if sess != nil {
		t.Fatalf("expected nil session on handshake failure")
	}
	if err == nil {
		t.Fatalf("expected handshake error")
	}
	if errors.Is(err, domain.ErrCloseFailed) {
		t.Fatalf("did not expect domain.ErrCloseFailed when tr.Close succeeded, got %v", err)
	}
}

func TestEffectiveCodexCwd(t *testing.T) {
	wsDir := t.TempDir()
	projDir := t.TempDir()
	projDir2 := t.TempDir()

	if got := effectiveCodexCwd(domain.LaunchSpec{WorkspaceDir: wsDir}); got != wsDir {
		t.Fatalf("0 projects cwd = %q, want %q", got, wsDir)
	}
	if got := effectiveCodexCwd(domain.LaunchSpec{
		WorkspaceDir: wsDir,
		Projects:     []domain.ProjectRef{{CanonicalPath: projDir}},
	}); got != projDir {
		t.Fatalf("1 project cwd = %q, want %q", got, projDir)
	}
	if got := effectiveCodexCwd(domain.LaunchSpec{
		WorkspaceDir: wsDir,
		Projects:     []domain.ProjectRef{{CanonicalPath: projDir}, {CanonicalPath: projDir2}},
	}); got != wsDir {
		t.Fatalf("2 projects cwd = %q, want %q", got, wsDir)
	}
	if got := effectiveCodexCwd(domain.LaunchSpec{
		WorkspaceDir: wsDir,
		Projects:     []domain.ProjectRef{{CanonicalPath: "relative/path"}},
	}); got != wsDir {
		t.Fatalf("relative project cwd = %q, want %q", got, wsDir)
	}
}

func TestDiscardCodexFrameAtEveryByteBoundary(t *testing.T) {
	frame := []byte("{\"id\":17,\"text\":\"a\u00f1\u0800\u754c\U00010000\U0001f600\U0010ffff\"}")
	for n := 1; n <= len(frame); n++ {
		prefix := frame[:n:n]
		line := append(prefix, discardCodexFrame(prefix)...)
		if !utf8.Valid(line) || line[len(line)-1] != '\n' || json.Valid(line) {
			t.Fatalf("invalid abort marker at byte %d: %q", n, line)
		}
	}
}

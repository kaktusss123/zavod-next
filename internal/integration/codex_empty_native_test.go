package integration_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

var errRejectDirectIntake = errors.New("stop before recording direct input")

type rejectDirectIntakeStore struct {
	domain.Store
}

func (rejectDirectIntakeStore) BeginDirectInput(context.Context, domain.BeginDirectInputReq) (domain.DirectInputLease, error) {
	return domain.DirectInputLease{}, errRejectDirectIntake
}

// Run with ZAVOD_TEST_REAL_CODEX=1 and codex 0.166.0 on PATH. Halt at the
// intake boundary after the engine saves the native ID and before any delivery
// attempt is recorded. No turn/start reaches the real app-server.
func TestRealCodexReplacesEmptyNativeThreadAfterStop(t *testing.T) {
	if os.Getenv("ZAVOD_TEST_REAL_CODEX") != "1" {
		t.Skip("requires explicit real Codex test run")
	}
	codexBin, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, codexBin, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != "codex-cli 0.166.0" {
		t.Fatalf("expected Codex 0.166.0: %s (%v)", out, err)
	}

	dataDir := t.TempDir()
	codexHome := t.TempDir()
	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	driver := codex.New(codex.Config{
		BinaryPath: codexBin, ExtraEnv: map[string]string{"CODEX_HOME": codexHome},
	})
	eng, err := engine.New(engine.Config{
		Store: rejectDirectIntakeStore{Store: st}, Workspace: workspace.New(dataDir),
		Drivers: map[string]domain.HarnessDriver{driver.Name(): driver},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	session, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create", Harness: driver.Name(), PermissionMode: "never",
	})
	if err != nil {
		t.Fatal(err)
	}

	openBeforeIntake := func(commandID string) string {
		t.Helper()
		_, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			SessionID: session.Session.ID, CommandID: commandID, Mode: domain.InputModeSend,
			Text: "test input",
		})
		if !errors.Is(err, errRejectDirectIntake) {
			t.Fatalf("%s did not reach intake boundary: %v", commandID, err)
		}
		saved, err := st.GetSession(ctx, session.Session.ID)
		if err != nil || saved.NativeSessionID == "" {
			t.Fatalf("native ID after %s: %+v %v", commandID, saved, err)
		}
		return saved.NativeSessionID
	}
	first := openBeforeIntake("first")
	if err := eng.StopSession(ctx, session.Session.ID); err != nil {
		t.Fatal(err)
	}
	if second := openBeforeIntake("second"); second == first {
		t.Fatalf("Codex reused missing thread %q", first)
	}
}

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

type pauseSteerDriver struct {
	domain.HarnessDriver
	approved chan error
	resume   <-chan struct{}
}

func (d *pauseSteerDriver) Start(ctx context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
	session, err := d.HarnessDriver.Start(ctx, spec, onSpawned, sink)
	if err != nil {
		return session, err
	}
	return &pauseSteerSession{DriverSession: session, driver: d}, nil
}

type pauseSteerSession struct {
	domain.DriverSession
	driver *pauseSteerDriver
}

func (s *pauseSteerSession) Steer(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	beforeWrite := guard.BeforeWrite
	guard.BeforeWrite = func() error {
		err := beforeWrite()
		s.driver.approved <- err
		<-s.driver.resume
		return err
	}
	return s.DriverSession.Steer(ctx, input, guard)
}

func TestStopRevokesSteerAfterSuccessfulBeforeWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dataDir := t.TempDir()
	stdinLog := filepath.Join(dataDir, "stdin.log")
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	driver := &pauseSteerDriver{
		HarnessDriver: codex.New(codex.Config{
			BinaryPath: os.Args[0],
			BaseArgs:   []string{"-test.run=^TestHelperIntegrationCodexProcess$"},
			ExtraEnv: map[string]string{
				"ZAVOD_INTEGRATION_CODEX_SCENARIO": "record_stop_write",
				"ZAVOD_INTEGRATION_STDIN_LOG":      stdinLog,
			},
			Models: codex.DefaultModels(),
		}),
		approved: make(chan error, 1),
		resume:   resume,
	}
	st, eng, _ := newRealNodeStack(t, dataDir, driver, nil)
	defer func() { _ = st.Close() }()
	defer func() { _ = eng.Shutdown(context.Background()) }()
	defer release()

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "create", Title: "Write revocation", Harness: driver.Name(),
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := created.Session.ID
	started, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "start", SessionID: sessionID, Mode: domain.InputModeSend, Text: "initial turn",
	})
	if err != nil || started.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("initial turn: %+v, %v", started, err)
	}

	initialBytes, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatal(err)
	}
	const forbidden = "must-never-write-this-steer"
	type steerResult struct {
		result domain.SubmitInputResult
		err    error
	}
	steerDone := make(chan steerResult, 1)
	go func() {
		result, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
			CommandID: "steer", SessionID: sessionID, Mode: domain.InputModeSteer, Text: forbidden,
		})
		steerDone <- steerResult{result, err}
	}()
	select {
	case err := <-driver.approved:
		if err != nil {
			t.Fatalf("preliminary write check: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("steer never passed its preliminary write check: %v", ctx.Err())
	}

	startedStop := time.Now()
	if err := eng.StopSession(ctx, sessionID); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	if elapsed := time.Since(startedStop); elapsed >= 50*time.Millisecond {
		t.Errorf("StopSession took %v, want < 50ms", elapsed)
	}
	release()

	select {
	case got := <-steerDone:
		if got.err != nil || got.result.DeliveryState != domain.DeliveryStateNotSent {
			t.Errorf("steer: %+v, %v; want not_sent", got.result, got.err)
		}
	case <-ctx.Done():
		t.Fatal("steer did not complete")
	}

	// The native interrupt uses the same pipe and proves that the helper kept
	// reading after the steer was released. The file records raw pipe bytes.
	waitUntil(t, 3*time.Second, "native interrupt reached stdin", func() bool {
		raw, _ := os.ReadFile(stdinLog)
		return bytes.HasSuffix(raw, []byte("\n")) && bytes.Contains(raw, []byte(`"method":"turn/interrupt"`))
	})
	raw, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatal(err)
	}
	suffix, ok := bytes.CutPrefix(raw, initialBytes)
	if !ok || !json.Valid(suffix) || bytes.Count(suffix, []byte("\n")) != 1 || bytes.Contains(suffix, []byte(forbidden)) {
		t.Errorf("want only the native interrupt bytes after the initial turn, got %q", suffix)
	}
}

//go:build linux

package transport

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseLinuxProcStatHandlesSpacesAndParensInComm(t *testing.T) {
	// Fields: pid (comm) state(1) ppid(2) pgrp(3) session(4) tty(5) tpgid(6) flags(7)
	// minflt(8) cminflt(9) majflt(10) cmajflt(11) utime(12) stime(13) cutime(14) cstime(15)
	// priority(16) nice(17) num_threads(18) itrealvalue(19) starttime(20) vsize(21)
	raw := []byte("4242 (my (weird) proc name) S 1 4242 4242 0 -1 4194304 10 0 0 0 1 2 0 0 20 0 1 0 987654321 102400 42")
	got, err := parseLinuxProcStat(raw)
	if err != nil {
		t.Fatalf("parseLinuxProcStat() unexpected error: %v", err)
	}
	want := "linux:987654321:my (weird) proc name"
	if got != want {
		t.Fatalf("parseLinuxProcStat() = %q, want %q", got, want)
	}
}

func TestParseLinuxProcStatZombieAndMalformed(t *testing.T) {
	zombie := []byte("4242 (codex) Z 1 4242 4242 0 -1 4194304 10 0 0 0 1 2 0 0 20 0 1 0 987654321 102400 42")
	if _, err := parseLinuxProcStat(zombie); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for zombie state, got %v", err)
	}

	malformed := []byte("4242 (codex) S 1 2")
	_, err := parseLinuxProcStat(malformed)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected non-ErrNotExist parse error for malformed stat, got %v", err)
	}
}

func TestLinuxCLIExitsWhenWatchdogDies(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "cli.pid")
	ready := make(chan struct{})
	tr, err := Start(context.Background(), Config{
		Binary: os.Args[0],
		Args:   []string{"-test.run=^TestHelperTransportProcess$"},
		ExtraEnv: map[string]string{
			"ZAVOD_TEST_HELPER_MODE":   "sleep_ignore_sigterm",
			"ZAVOD_TEST_SELF_PID_FILE": pidFile,
		},
		OnNotification: func(method string, _ json.RawMessage) {
			if method == "helper/ready" {
				close(ready)
			}
		},
		// The owner cannot kill the CLI on noticing the watchdog's exit.
		signalGroup: func(int, syscall.Signal) error { return syscall.EPERM },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = tr.cmd.Process.Kill()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("supervised CLI did not start")
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 || pid == tr.PID() {
		t.Fatalf("invalid CLI PID %q for watchdog %d", raw, tr.PID())
	}
	cli, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cli.Kill()
		_ = cli.Release()
	})
	if _, err := InspectProcessIdentity(pid); err != nil {
		t.Fatalf("CLI must be live before killing its watchdog: %v", err)
	}
	if pgid, err := syscall.Getpgid(pid); err != nil || pgid != tr.PGID() {
		t.Fatalf("CLI group = %d, %v, want watchdog group %d", pgid, err, tr.PGID())
	}
	if err := tr.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill watchdog: %v", err)
	}
	select {
	case <-tr.Done():
	case <-ctx.Done():
		t.Fatal("CLI survived watchdog death while group signalling was disabled")
	}
	if _, err := InspectProcessIdentity(pid); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("CLI still live after watchdog exit: %v", err)
	}
}

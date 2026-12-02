//go:build linux

package transport

import (
	"errors"
	"os"
	"testing"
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

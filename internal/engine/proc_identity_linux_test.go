//go:build linux

package engine

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestDefaultInspectProcessIdentityLinuxSelf(t *testing.T) {
	id, err := defaultInspectProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatalf("defaultInspectProcessIdentity(self) error = %v", err)
	}
	if !strings.HasPrefix(id, "linux:") {
		t.Fatalf("expected linux: prefix for self process identity, got %q", id)
	}
	parts := strings.SplitN(id, ":", 3)
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		t.Fatalf("unexpected linux process identity format: %q", id)
	}
}

func TestParseLinuxProcStatIdentityWithParensAndSpaces(t *testing.T) {
	// Fields after ')': 3(state)..22(starttime) => index 19 is 987654321.
	stat := []byte("4242 (my (weird) proc) S 1 4242 4242 0 -1 4194304 10 0 0 0 5 2 0 0 20 0 1 0 987654321 12345 100")
	got, err := parseLinuxProcStatIdentity(stat)
	if err != nil {
		t.Fatalf("parseLinuxProcStatIdentity error = %v", err)
	}
	want := "linux:987654321:my (weird) proc"
	if got != want {
		t.Fatalf("parseLinuxProcStatIdentity = %q, want %q", got, want)
	}
}

func TestParseLinuxProcStatIdentityZombieAndMalformed(t *testing.T) {
	zombie := []byte("4242 (codex) Z 1 4242 4242 0 -1 4194304 10 0 0 0 5 2 0 0 20 0 1 0 987654321 12345 100")
	if _, err := parseLinuxProcStatIdentity(zombie); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for zombie stat, got %v", err)
	}

	if _, err := parseLinuxProcStatIdentity([]byte("malformed")); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected non-ErrNotExist error for malformed stat, got %v", err)
	}
}

//go:build linux

package engine

import (
	"os"
	"strings"
	"testing"
)

func TestDefaultProcessIdentityLinuxSelf(t *testing.T) {
	id := defaultProcessIdentity(os.Getpid())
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
	got := parseLinuxProcStatIdentity(stat)
	want := "linux:987654321:my (weird) proc"
	if got != want {
		t.Fatalf("parseLinuxProcStatIdentity = %q, want %q", got, want)
	}
}

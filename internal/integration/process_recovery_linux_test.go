package integration_test

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/process"
)

func TestStaleZombieOnlyProcessGroupDoesNotBlockStartup(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	if err := process.WaitChildExit(pid); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(-pid, 0); err != nil {
		t.Fatalf("kernel group must still exist before the test reaps it: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := engine.NewUnixProcessKiller(50*time.Millisecond).KillProcessGroup(ctx, domain.RuntimeLease{
		PID: pid, PGID: pid,
	}); err != nil {
		t.Fatalf("zombie-only group must not block recovery: %v", err)
	}
}

func TestStaleProcessKillerChecksIdentityAtEscalation(t *testing.T) {
	cmd := exec.Command("sh", "-c", "trap '' TERM; echo ready; read _")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("TERM-resistant subprocess failed to start: %q, %v", line, err)
	}
	pid := cmd.Process.Pid
	identity := transport.ProcessIdentity(pid)
	if identity == "" {
		t.Fatal("TERM-resistant subprocess has no process identity")
	}
	calls := 0
	killer := engine.NewUnixProcessKiller(50 * time.Millisecond)
	killer.IdentityFunc = func(int) (string, error) {
		calls++
		if calls == 1 {
			return identity, nil
		}
		return "different-identity", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err = killer.KillProcessGroup(ctx, domain.RuntimeLease{PID: pid, PGID: pid, ProcessIdentity: identity})
	if err != nil && errors.Is(err, syscall.EINVAL) {
		t.Skip("kernel does not support process-group pidfd signalling")
	}
	if err == nil || !strings.Contains(err.Error(), "identity mismatch during escalation") {
		t.Fatalf("KillProcessGroup result: %v", err)
	}
	if current, err := transport.InspectProcessIdentity(pid); errors.Is(err, os.ErrNotExist) || current != identity {
		t.Fatalf("TERM-resistant subprocess did not survive the rejected escalation: %q, %v", current, err)
	}
}

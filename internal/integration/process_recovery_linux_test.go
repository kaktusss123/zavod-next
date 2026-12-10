package integration_test

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/process"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestStartupClearsOnlyConfirmedPreviousBootLeaseWithLiveGroup(t *testing.T) {
	bootID, err := process.BootID()
	if err != nil {
		t.Fatal(err)
	}
	previousBoot := "09e873b6-10b8-4ddc-9c53-f359c384edd9"
	if previousBoot == bootID {
		previousBoot = "42becd95-c599-44a5-98b9-5b410752050a"
	}
	for _, tc := range []struct {
		name        string
		boot        string
		wantCleared bool
	}{
		{name: "previous boot", boot: previousBoot, wantCleared: true},
		{name: "same boot", boot: bootID},
		{name: "legacy"},
		{name: "malformed boot", boot: "unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("sh", "-c", "echo ready; read _")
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
			t.Cleanup(func() {
				_ = stdin.Close()
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			})
			if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("group fixture did not start: %q, %v", line, err)
			}
			pid := cmd.Process.Pid
			liveIdentity, err := transport.InspectProcessIdentity(pid)
			if err != nil {
				t.Fatal(err)
			}
			leaseIdentity := "linux:1:foreign"
			if tc.wantCleared {
				// Even an exact PID identity match is unrelated on another boot.
				leaseIdentity = liveIdentity
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			session, err := st.CreateSession(ctx, domain.CreateSessionCmd{Title: tc.name, Harness: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			res, err := st.ReserveLaunch(ctx, session.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			lease := domain.RuntimeLease{
				PID:             pid,
				PGID:            pid,
				ProcessIdentity: process.EncodeLeaseIdentity(tc.boot, leaseIdentity),
				StartedAt:       time.Now().Add(time.Hour),
			}
			if valid, err := st.RecordRuntimeLease(ctx, res, lease); err != nil || !valid {
				t.Fatalf("record lease = %v, %v", valid, err)
			}
			eng, err := engine.New(engine.Config{Store: st, NodeName: "boot-recovery", NodeRole: domain.NodeRoleLocal})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(ctx) }()
			err = eng.Start(ctx)
			if tc.wantCleared && err != nil {
				t.Fatalf("startup with old boot lease = %v", err)
			}
			if !tc.wantCleared && (err == nil || !strings.Contains(err.Error(), "identity mismatch")) {
				t.Fatalf("startup with unconfirmed lease = %v, want identity mismatch", err)
			}
			leases, err := st.ListStaleLeases(ctx)
			if err != nil || (len(leases) == 0) != tc.wantCleared {
				t.Fatalf("remaining leases = %+v, %v, want cleared = %v", leases, err, tc.wantCleared)
			}
			if current, err := transport.InspectProcessIdentity(pid); err != nil || current != liveIdentity {
				t.Fatalf("unrelated group leader did not survive startup: %q, %v", current, err)
			}
		})
	}
}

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

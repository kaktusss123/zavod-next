package process_test

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/process"
)

func TestGroupAliveReportsDeadForUnreapedZombieGroup(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	pgid := cmd.Process.Pid
	alive, err := process.GroupAlive(pgid, 0)
	if err != nil {
		t.Fatalf("GroupAlive(running) error = %v", err)
	}
	if !alive {
		t.Fatalf("GroupAlive(running) = false, want true")
	}

	// Kill the process group without calling cmd.Wait so the leader remains an
	// unreaped zombie in its process group (on Darwin, kill(-pgid, 0) returns EPERM).
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill process group: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := process.WaitGroupExit(ctx, pgid); err != nil {
		t.Fatalf("WaitGroupExit(unreaped zombie group) = %v, want nil", err)
	}

	alive, err = process.GroupAlive(pgid, 0)
	if err != nil {
		t.Fatalf("GroupAlive(zombie) error = %v", err)
	}
	if alive {
		t.Fatalf("GroupAlive(zombie) = true, want false")
	}
}

func TestWatchdogGroupDetectsExtraWorkers(t *testing.T) {
	start := func(group int) int {
		cmd := exec.Command("sleep", "30")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd.Process.Pid
	}
	group := start(0)
	start(group)
	if process.HasDescendants(group) {
		t.Fatal("watchdog and CLI alone should be idle")
	}
	start(group)
	if !process.HasDescendants(group) {
		t.Fatal("missed worker")
	}
}

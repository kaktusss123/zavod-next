package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	defaultShellSubBuffer   = 64
	defaultSessionSubBuffer = 128
	defaultEventReplayLimit = 1000
	defaultStopGraceTimeout = 5 * time.Second
	defaultKillGraceTimeout = 500 * time.Millisecond
	finalizationTimeout     = 10 * time.Second
)

// ProcessKiller terminates orphaned CLI process groups recorded in runtime_leases on startup recovery.
type ProcessKiller interface {
	KillProcessGroup(ctx context.Context, lease domain.RuntimeLease) error
}

// FailpointPoint identifies an injectable crash/fault hook for deterministic failure testing.
type FailpointPoint string

const (
	FailpointAfterReserveLaunch FailpointPoint = "after_reserve_launch"
	FailpointAfterRecordLease   FailpointPoint = "after_record_lease"
	FailpointBeforeDriverSend   FailpointPoint = "before_driver_send"
	FailpointAfterDriverSend    FailpointPoint = "after_driver_send"
	FailpointBeforeDriverDialog FailpointPoint = "before_driver_dialog"
	FailpointAfterDriverDialog  FailpointPoint = "after_driver_dialog"
)

// FailpointFunc is invoked at key persistence/driver boundaries when configured in tests.
// Returning a non-nil error aborts the operation at that boundary without running Phase 2 cleanup.
type FailpointFunc func(ctx context.Context, point FailpointPoint, sessionID string) error

// Config configures a SessionEngine instance.
type Config struct {
	NodeName                string
	NodeRole                domain.NodeRole
	Store                   domain.Store
	Workspace               domain.WorkspaceInspector
	Drivers                 map[string]domain.HarnessDriver
	ProcessKiller           ProcessKiller
	Failpoint               FailpointFunc
	ShellSubscriberBuffer   int
	SessionSubscriberBuffer int
	EventReplayLimit        int
	StopGraceTimeout        time.Duration
	Logger                  *slog.Logger
}

func (c Config) withDefaults() Config {
	if c.NodeRole == "" {
		c.NodeRole = domain.NodeRoleLocal
	}
	if c.ProcessKiller == nil {
		c.ProcessKiller = NewUnixProcessKiller(defaultKillGraceTimeout)
	}
	if c.ShellSubscriberBuffer <= 0 {
		c.ShellSubscriberBuffer = defaultShellSubBuffer
	}
	if c.SessionSubscriberBuffer <= 0 {
		c.SessionSubscriberBuffer = defaultSessionSubBuffer
	}
	if c.EventReplayLimit <= 0 {
		c.EventReplayLimit = defaultEventReplayLimit
	}
	if c.StopGraceTimeout <= 0 {
		c.StopGraceTimeout = defaultStopGraceTimeout
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if c.Drivers == nil {
		c.Drivers = make(map[string]domain.HarnessDriver)
	}
	return c
}

// UnixProcessKiller terminates Unix process groups with SIGTERM -> grace -> SIGKILL.
type UnixProcessKiller struct {
	grace time.Duration
	// IdentityFunc returns a stable OS process identity string for pid (or "" if the process
	// does not exist or cannot be inspected). Defaults to defaultProcessIdentity on Linux;
	// on non-Linux platforms callers such as cmd/zavod may inject a platform-specific helper.
	IdentityFunc func(pid int) string
}

// NewUnixProcessKiller constructs a UnixProcessKiller with the given SIGTERM grace period.
func NewUnixProcessKiller(grace time.Duration) *UnixProcessKiller {
	if grace <= 0 {
		grace = defaultKillGraceTimeout
	}
	return &UnixProcessKiller{
		grace:        grace,
		IdentityFunc: defaultProcessIdentity,
	}
}

func (k *UnixProcessKiller) KillProcessGroup(ctx context.Context, lease domain.RuntimeLease) error {
	if lease.PID <= 0 && lease.PGID <= 0 {
		return nil
	}

	if lease.ProcessIdentity != "" {
		checkPID := lease.PID
		if checkPID <= 0 {
			checkPID = lease.PGID
		}
		identityFn := k.IdentityFunc
		if identityFn == nil {
			identityFn = defaultProcessIdentity
		}
		cur := identityFn(checkPID)
		if cur == "" || cur != lease.ProcessIdentity {
			// Process no longer exists or PID was reused by a different process; do not signal.
			return nil
		}
	}

	target := -lease.PGID
	if lease.PGID <= 0 {
		target = lease.PID
	}

	if err := syscall.Kill(target, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}

	grace := k.grace
	if grace <= 0 {
		grace = defaultKillGraceTimeout
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			_ = syscall.Kill(target, syscall.SIGKILL)
			return ctx.Err()
		case <-deadline.C:
			if err := syscall.Kill(target, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return err
			}
			return nil
		case <-ticker.C:
			if err := syscall.Kill(target, 0); errors.Is(err, syscall.ESRCH) {
				return nil
			}
		}
	}
}

func rootStreamID(sessionID string) string {
	return sessionID + ":root"
}

func normalizeStreamID(sessionID, streamID string) string {
	if streamID == "" || streamID == "root" {
		return rootStreamID(sessionID)
	}
	return streamID
}

func newID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}

func computeBodyHash(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

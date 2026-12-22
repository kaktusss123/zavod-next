package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/buildinfo"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/process"
)

const (
	defaultShellSubBuffer      = 64
	defaultSessionSubBuffer    = 128
	defaultEventReplayLimit    = 1000
	DefaultHarnessIdleTimeout  = 15 * time.Minute
	DefaultSubagentIdleTimeout = 2 * time.Minute
	DefaultColdArchiveAge      = 30 * 24 * time.Hour
	defaultStopGraceTimeout    = 5 * time.Second
	defaultKillGraceTimeout    = 500 * time.Millisecond
	sigkillConfirmTimeout      = 2 * time.Second
	finalizationTimeout        = 10 * time.Second
	defaultQuotaCacheTTL       = 5 * time.Minute
	defaultQuotaErrorCooldown  = 45 * time.Second
	defaultQuotaProbeTimeout   = 15 * time.Second

	// shellPublishTimeout caps cooperative GetShellSession reads under commitPublishMu so a
	// stalled store does not hold up another session's Stop for long while giving cold/-race
	// runs enough headroom for normal summary reads. It is a cooperative store deadline, not a
	// hard Stop wall-clock guarantee; on timeout, shell subscribers fall back to resnapshot.
	shellPublishTimeout = 40 * time.Millisecond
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
	DataDir                    string
	NodeName                   string
	NodeRole                   domain.NodeRole
	BuildCommit                string
	Store                      domain.Store
	Workspace                  domain.WorkspaceInspector
	Forge                      domain.ForgeClient
	Atlassian                  domain.AtlassianSettings
	Updater                    domain.NodeUpdateService
	Drivers                    map[string]domain.HarnessDriver
	ProcessKiller              ProcessKiller
	Failpoint                  FailpointFunc
	ShellSubscriberBuffer      int
	SessionSubscriberBuffer    int
	EventReplayLimit           int
	StopGraceTimeout           time.Duration
	HarnessIdleTimeout         time.Duration
	SubagentIdleTimeout        time.Duration
	DefaultShareCodexAppServer bool
	DefaultColdArchiveAge      time.Duration
	DefaultColdArchiveAgeSet   bool
	OnNodeSettingsApplied      func(domain.NodeSettings)
	QuotaCacheTTL              time.Duration
	QuotaErrorCooldown         time.Duration
	QuotaProbeTimeout          time.Duration
	Logger                     *slog.Logger
}

func (c Config) withDefaults() Config {
	c.DataDir = strings.TrimSpace(c.DataDir)
	c.BuildCommit = strings.TrimSpace(c.BuildCommit)
	if c.BuildCommit == "" {
		c.BuildCommit = strings.TrimSpace(buildinfo.Commit)
	}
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
	if c.SubagentIdleTimeout <= 0 {
		c.SubagentIdleTimeout = DefaultSubagentIdleTimeout
		if c.HarnessIdleTimeout > 0 && c.HarnessIdleTimeout < c.SubagentIdleTimeout {
			c.SubagentIdleTimeout = c.HarnessIdleTimeout
		}
	}
	if !c.DefaultColdArchiveAgeSet && c.DefaultColdArchiveAge == 0 {
		c.DefaultColdArchiveAge = DefaultColdArchiveAge
	}
	if c.DefaultColdArchiveAge < 0 {
		c.DefaultColdArchiveAge = DefaultColdArchiveAge
	}
	if c.QuotaCacheTTL <= 0 {
		c.QuotaCacheTTL = defaultQuotaCacheTTL
	}
	if c.QuotaErrorCooldown <= 0 {
		c.QuotaErrorCooldown = defaultQuotaErrorCooldown
	}
	if c.QuotaProbeTimeout <= 0 {
		c.QuotaProbeTimeout = defaultQuotaProbeTimeout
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
	// IdentityFunc inspects the OS process identity for pid.
	// It returns ("", os.ErrNotExist) when the process is confirmed gone or a zombie,
	// or a non-nil error if process identity cannot be inspected.
	IdentityFunc func(pid int) (string, error)
}

// NewUnixProcessKiller constructs a UnixProcessKiller with the given SIGTERM grace period.
func NewUnixProcessKiller(grace time.Duration) *UnixProcessKiller {
	if grace <= 0 {
		grace = defaultKillGraceTimeout
	}
	return &UnixProcessKiller{
		grace:        grace,
		IdentityFunc: defaultInspectProcessIdentity,
	}
}

func (k *UnixProcessKiller) KillProcessGroup(ctx context.Context, lease domain.RuntimeLease) error {
	bootID, leaseIdentity := process.DecodeLeaseIdentity(lease.ProcessIdentity)
	var bootErr error
	if bootID != "" {
		var currentBoot string
		currentBoot, bootErr = process.BootID()
		if bootErr == nil && currentBoot != "" && currentBoot != bootID {
			// A numeric PID or PGID from an earlier boot can belong to any process.
			return nil
		}
		if bootErr == nil && currentBoot == "" {
			bootErr = errors.New("kernel boot ID unavailable")
		}
	}

	pid := lease.PID
	if pid <= 0 {
		pid = lease.PGID
	}
	if pid <= 0 {
		return nil
	}
	identity := k.IdentityFunc
	if identity == nil {
		identity = defaultInspectProcessIdentity
	}
	grace := k.grace
	if grace <= 0 {
		grace = defaultKillGraceTimeout
	}
	live := func() (bool, error) {
		if lease.PGID > 0 {
			return process.GroupAlive(lease.PGID, 0)
		}
		_, err := defaultInspectProcessIdentity(pid)
		return err == nil, ifProcessGone(err)
	}
	wait := func(timeout time.Duration) error {
		waitCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if lease.PGID > 0 {
			return process.WaitGroupExit(waitCtx, lease.PGID)
		}
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			running, err := live()
			if err != nil || !running {
				return err
			}
			select {
			case <-waitCtx.Done():
				return waitCtx.Err()
			case <-ticker.C:
			}
		}
	}

	running, err := live()
	if err != nil || !running {
		return err
	}
	if bootErr != nil {
		return fmt.Errorf("verify boot for live runtime lease pid=%d: %w", pid, bootErr)
	}
	// Capture the signal capability before inspecting the identity. BindSignal
	// can fail on platforms without pidfds. A kernel can also reject group signalling.
	signal, release, bindErr := process.BindSignal(pid, lease.PGID)
	if release != nil {
		defer release()
	}

	if leaseIdentity == "" {
		return fmt.Errorf("unverified runtime lease (session=%s launch=%d pid=%d pgid=%d) still alive without process identity",
			lease.SessionID, lease.LaunchAttemptID, lease.PID, lease.PGID)
	}
	current, err := identity(pid)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// The owner-death watchdog and the init reaper can race with startup.
		if waitErr := wait(grace); waitErr == nil {
			return nil
		}
		return fmt.Errorf("leader pid=%d exited while pgid=%d still has live members", pid, lease.PGID)
	case err != nil:
		return fmt.Errorf("inspect process identity for pid=%d: %w", pid, err)
	case current != leaseIdentity:
		return fmt.Errorf("runtime lease pid=%d identity mismatch (have %q, want %q) while group is alive", pid, current, leaseIdentity)
	}
	if bindErr != nil {
		return k.waitWithoutSignal(wait, grace, bindErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := signal(syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return k.waitWithoutSignal(wait, grace, err)
	}
	if err := wait(grace); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A missing leader does not revoke a bound group capability. A conflicting
	// or unreadable identity does prevent escalation.
	current, err = identity(pid)
	switch {
	case err == nil && current != leaseIdentity:
		return fmt.Errorf("runtime lease pid=%d identity mismatch during escalation", pid)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("inspect process identity for pid=%d during escalation: %w", pid, err)
	}
	if err := signal(syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal process group %d: %w", lease.PGID, err)
	}
	if err := wait(sigkillConfirmTimeout); err != nil {
		return fmt.Errorf("confirm termination of process group %d: %w", lease.PGID, err)
	}
	return nil
}

func (k *UnixProcessKiller) waitWithoutSignal(wait func(time.Duration) error, grace time.Duration, signalErr error) error {
	if err := wait(grace); err == nil {
		return nil
	}
	return signalErr
}

func ifProcessGone(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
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

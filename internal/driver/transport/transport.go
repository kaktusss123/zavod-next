package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/process"
)

const (
	defaultCloseGrace = 500 * time.Millisecond
	groupKillTimeout  = 2 * time.Second
	closeRetryDelay   = 100 * time.Millisecond
	maxStderrBytes    = 8 * 1024
)

// ErrTransportClosed indicates the transport has closed or the child process has exited.
var ErrTransportClosed = errors.New("stdio transport closed")

// ErrFrameDiscarded marks a partial write that was explicitly invalidated.
// Written remains true for byte accounting, but the RPC cannot be executed.
var ErrFrameDiscarded = errors.New("partial frame discarded")

// Config configures an NDJSON child process and optional JSON-RPC callbacks.
type Config struct {
	Binary             string
	Args               []string
	Dir                string
	Env                []string // If nil, ScrubEnv(os.Environ(), AllowedEnvPrefixes, ExtraEnv) is used.
	AllowedEnvPrefixes []string
	ExtraEnv           map[string]string
	MaxFrameBytes      int                        // Incoming stdout NDJSON frame limit (defaults to 4 MiB).
	MaxWriteFrameBytes int                        // Outgoing stdin NDJSON frame limit (inherits MaxFrameBytes if set, else 68 MiB).
	CloseOnFrameError  bool                       // Discard the connection after an unreadable incoming frame.
	AbortPartialFrame  func(prefix []byte) []byte // Optional protocol-specific abort marker.
	CloseGrace         time.Duration
	signalGroup        func(int, syscall.Signal) error

	SessionID       string
	LaunchAttemptID int64

	// OnSpawned runs immediately after cmd.Start() and BEFORE any protocol I/O.
	// If it returns a non-nil error, the process group is immediately killed with SIGKILL.
	OnSpawned func(domain.RuntimeLease) error

	// Callbacks for incoming JSON-RPC messages and process lifecycle.
	OnNotification  func(method string, params json.RawMessage)
	OnServerRequest func(req IncomingRequest)
	OnFrameError    func(err error)
	OnStderr        func(line string)
	OnExit          func(err error)
}

type closeAttempt struct {
	done chan struct{}
	err  error
}

// Stdio supervises a child process exchanging bounded NDJSON frames.
type Stdio struct {
	cmd                *exec.Cmd
	stdin              *os.File
	stdinRaw           syscall.RawConn
	stdout             io.ReadCloser
	stderr             io.ReadCloser
	watchdog           *procWatchdog
	signalGroup        func(int, syscall.Signal) error
	pid                int
	pgid               int
	maxFrameBytes      int
	maxWriteFrameBytes int
	closeGrace         time.Duration

	onFrame           func([]byte) error
	onStopping        func(error)
	onFrameError      func(err error)
	closeOnFrameError bool
	abortPartialFrame func([]byte) []byte
	frameErr          error // Written by readLoop, observed after ioWG.Wait.
	onStderr          func(line string)
	onExit            func(err error)

	writeSem chan struct{}
	closing  atomic.Bool
	closeCh  chan struct{}

	stateMu    sync.RWMutex
	exited     bool
	exitErr    error
	stderrTail stderrTail

	ioWG          sync.WaitGroup
	groupDone     chan struct{}
	doneCh        chan struct{}
	closeMu       sync.Mutex
	closeAttempt  *closeAttempt
	closeRequests chan *closeAttempt
}

// ResolveFrameLimits returns the effective stdout read and stdin write NDJSON
// frame bounds. When maxWrite is unset and maxRead is explicitly positive,
// maxWrite inherits maxRead so explicit small limits bound both directions.
func ResolveFrameLimits(maxRead, maxWrite int) (readLimit, writeLimit int) {
	readLimit = maxRead
	writeLimit = maxWrite
	if writeLimit <= 0 {
		if readLimit > 0 {
			writeLimit = readLimit
		} else {
			writeLimit = DefaultMaxWriteFrameBytes
		}
	}
	if readLimit <= 0 {
		readLimit = DefaultMaxFrameBytes
	}
	return readLimit, writeLimit
}

// StartStdio spawns a process and dispatches incoming NDJSON records to onFrame.
// On ErrCloseFailed it returns the transport so callers can retry termination.
func StartStdio(ctx context.Context, cfg Config, onFrame func([]byte) error) (*Stdio, error) {
	return startStdio(ctx, cfg, onFrame, nil)
}

func startStdio(ctx context.Context, cfg Config, onFrame func([]byte) error, onStopping func(error)) (*Stdio, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.Binary == "" {
		return nil, fmt.Errorf("transport binary path is required")
	}

	maxFrame, maxWriteFrame := ResolveFrameLimits(cfg.MaxFrameBytes, cfg.MaxWriteFrameBytes)
	closeGrace := cfg.CloseGrace
	if closeGrace <= 0 {
		closeGrace = defaultCloseGrace
	}

	var bootID string
	if cfg.OnSpawned != nil {
		var err error
		bootID, err = process.BootID()
		if err != nil {
			return nil, err
		}
	}
	exePath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve watchdog executable: %w", err)
	}
	wdArgs := make([]string, 0, 2+len(cfg.Args))
	wdArgs = append(wdArgs, "--", cfg.Binary)
	wdArgs = append(wdArgs, cfg.Args...)
	cmd := exec.Command(exePath, wdArgs...)
	cmd.Dir = cfg.Dir
	if cfg.Env != nil {
		cmd.Env = append([]string(nil), cfg.Env...)
	} else {
		cmd.Env = ScrubEnv(os.Environ(), cfg.AllowedEnvPrefixes, cfg.ExtraEnv)
	}

	stdinRead, stdin, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	defer func() { _ = stdinRead.Close() }()
	cmd.Stdin = stdinRead
	stdinRaw, err := pollableStdin(stdin)
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("configure pollable stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}

	watchdog, err := configureWatchdogProcAttr(cmd)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}

	startedAt := time.Now().UTC()
	if err := cmd.Start(); err != nil {
		watchdog.closeParent()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("start %s: %w", cfg.Binary, err)
	}
	_ = stdinRead.Close()
	watchdog.afterStart()

	pid := cmd.Process.Pid
	pgid := pid // Setpgid creates a group whose ID is the launch leader PID.
	signalGroup := cfg.signalGroup
	if signalGroup == nil {
		signalGroup = signalProcessGroup
	}

	writeSem := make(chan struct{}, 1)
	writeSem <- struct{}{}

	t := &Stdio{
		cmd:                cmd,
		stdin:              stdin,
		stdinRaw:           stdinRaw,
		stdout:             stdout,
		stderr:             stderr,
		watchdog:           watchdog,
		signalGroup:        signalGroup,
		pid:                pid,
		pgid:               pgid,
		maxFrameBytes:      maxFrame,
		maxWriteFrameBytes: maxWriteFrame,
		closeGrace:         closeGrace,
		onFrame:            onFrame,
		onStopping:         onStopping,
		onFrameError:       cfg.OnFrameError,
		closeOnFrameError:  cfg.CloseOnFrameError,
		abortPartialFrame:  cfg.AbortPartialFrame,
		onStderr:           cfg.OnStderr,
		onExit:             cfg.OnExit,
		writeSem:           writeSem,
		closeCh:            make(chan struct{}),
		doneCh:             make(chan struct{}),
		closeRequests:      make(chan *closeAttempt, 1),
		groupDone:          make(chan struct{}),
	}

	// Run OnSpawned before the read loops can accept protocol messages.
	if cfg.OnSpawned != nil {
		lease := domain.RuntimeLease{
			SessionID:       cfg.SessionID,
			LaunchAttemptID: cfg.LaunchAttemptID,
			PID:             pid,
			PGID:            pgid,
			ProcessIdentity: process.EncodeLeaseIdentity(bootID, ProcessIdentity(pid)),
			StartedAt:       startedAt,
		}
		if err := cfg.OnSpawned(lease); err != nil {
			_ = stdout.Close()
			_ = stderr.Close()
			attempt := t.startClose(true, false)
			go t.waitLoop()
			<-attempt.done
			if attempt.err != nil {
				return t, fmt.Errorf("onSpawned (%w); %w: %w", err, domain.ErrCloseFailed, attempt.err)
			}
			<-t.doneCh
			return nil, err
		}
	}

	t.ioWG.Add(2)
	go t.readLoop()
	go t.stderrLoop()
	go t.waitLoop()

	return t, nil
}

// pollableStdin verifies that waiting for pipe space can be delegated to
// RawConn, and that a syscall under the session's authorization cannot wait.
func pollableStdin(stdin *os.File) (syscall.RawConn, error) {
	if err := stdin.SetWriteDeadline(time.Time{}); err != nil {
		return nil, err
	}
	raw, err := stdin.SyscallConn()
	if err != nil {
		return nil, err
	}
	var flags int
	var flagErr error
	if err := raw.Control(func(fd uintptr) { flags, flagErr = unix.FcntlInt(fd, unix.F_GETFL, 0) }); err != nil {
		return nil, err
	}
	if flagErr != nil {
		return nil, flagErr
	}
	if flags&unix.O_NONBLOCK == 0 {
		return nil, errors.New("descriptor is blocking")
	}
	return raw, nil
}

// PID returns the watchdog process ID, which is also the group leader.
func (t *Stdio) PID() int { return t.pid }

// PGID returns the child process group ID.
func (t *Stdio) PGID() int { return t.pgid }

// Done returns a channel closed once the child process has exited and been reaped.
func (t *Stdio) Done() <-chan struct{} { return t.doneCh }

// RecentStderr returns the captured tail of stderr for diagnostics.
func (t *Stdio) RecentStderr() string {
	t.stateMu.RLock()
	defer t.stateMu.RUnlock()
	return strings.TrimSpace(t.stderrTail.String())
}

var errMissingExecutable = errors.New("start CLI: executable not found")

// ErrAuthRequired identifies an explicit sign-in requirement from a driver probe.
var ErrAuthRequired = errors.New("authentication required")

// ProbeFailure keeps arbitrary CLI messages out of the capabilities payload.
func ProbeFailure(err error) string {
	switch {
	case errors.Is(err, errMissingExecutable):
		return domain.HarnessMissing
	case errors.Is(err, ErrAuthRequired):
		return domain.HarnessAuthRequired
	default:
		return domain.HarnessUnavailable
	}
}

// ProcessStartError reports an exec failure from the watchdog after it exits.
func (t *Stdio) ProcessStartError() error {
	t.stateMu.RLock()
	defer t.stateMu.RUnlock()

	var exitErr *exec.ExitError
	if !errors.As(t.exitErr, &exitErr) || (exitErr.ExitCode() != watchdogStartFailed && exitErr.ExitCode() != watchdogBinaryMissing) {
		return nil
	}
	line := strings.TrimSpace(t.stderrTail.String())
	quoted, ok := strings.CutPrefix(line, watchdogStartErrorPrefix)
	if !ok {
		return nil
	}
	message, err := strconv.Unquote(quoted)
	if err != nil {
		return nil
	}
	if exitErr.ExitCode() == watchdogBinaryMissing {
		return fmt.Errorf("%w: %s", errMissingExecutable, message)
	}
	return fmt.Errorf("start CLI: %s", message)
}

func (t *Stdio) writeFrameLimit() int {
	if t.maxWriteFrameBytes > 0 {
		return t.maxWriteFrameBytes
	}
	if t.maxFrameBytes > 0 {
		return t.maxFrameBytes
	}
	return DefaultMaxWriteFrameBytes
}

// WriteFrame writes a single NDJSON frame to stdin while holding the write semaphore.
// If beforeWrite returns an error, zero bytes are written and (false, err) is returned.
func (t *Stdio) WriteFrame(ctx context.Context, frame []byte, beforeWrite func() error) (bool, error) {
	return t.WriteFrameGuarded(ctx, frame, domain.DeliveryGuard{BeforeWrite: beforeWrite})
}

// WriteFrameGuarded checks delivery authorization at each nonblocking stdin write.
func (t *Stdio) WriteFrameGuarded(ctx context.Context, frame []byte, guard domain.DeliveryGuard) (bool, error) {
	trimmed := bytes.TrimRight(frame, "\r\n")
	if len(trimmed) == 0 {
		return false, fmt.Errorf("empty frame")
	}
	if bytes.IndexByte(trimmed, '\n') >= 0 {
		return false, fmt.Errorf("frame contains embedded newline")
	}
	if len(trimmed)+1 > t.writeFrameLimit() {
		return false, domain.ErrPayloadTooLarge
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	payload := make([]byte, len(trimmed)+1)
	copy(payload, trimmed)
	payload[len(trimmed)] = '\n'

	select {
	case <-t.writeSem:
		defer func() { t.writeSem <- struct{}{} }()
	case <-ctx.Done():
		return false, ctx.Err()
	case <-t.closeCh:
		return false, t.closedOrExitErr()
	case <-t.doneCh:
		return false, t.closedOrExitErr()
	}

	if t.closing.Load() || t.hasExited() {
		return false, t.closedOrExitErr()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return false, err
		}
	}

	woken := make(chan struct{})
	stopWake := context.AfterFunc(ctx, func() {
		_ = t.stdin.SetWriteDeadline(time.Now())
		close(woken)
	})
	withWriteAttempt := guard.WithWriteAttempt
	if withWriteAttempt == nil {
		withWriteAttempt = func(write func()) error {
			write()
			return nil
		}
	}
	totalWritten := 0
	var attemptErr error
	pollErr := t.stdinRaw.Write(func(fd uintptr) bool {
		for totalWritten < len(payload) {
			if t.closing.Load() {
				attemptErr = t.closedOrExitErr()
				return true
			}
			if attemptErr = ctx.Err(); attemptErr != nil {
				return true
			}

			// Limit work per syscall while holding the session's write
			// authorization. RawConn waits outside it when the pipe is full.
			end := min(totalWritten+64*1024, len(payload))
			var n int
			var writeErr error
			attemptErr = withWriteAttempt(func() {
				n, writeErr = unix.Write(int(fd), payload[totalWritten:end])
				if n > 0 && totalWritten == 0 && guard.OnWriteStart != nil {
					guard.OnWriteStart()
				}
				if writeErr == nil && n > 0 && totalWritten+n == len(payload) && guard.OnWriteComplete != nil {
					guard.OnWriteComplete()
				}
			})
			if n > 0 {
				totalWritten += n
			}
			if attemptErr != nil {
				return true
			}
			switch writeErr {
			case nil:
				if n == 0 {
					attemptErr = io.ErrShortWrite
					return true
				}
				continue
			case unix.EINTR:
				continue
			case unix.EAGAIN:
				return false
			default:
				attemptErr = writeErr
				return true
			}
		}
		return true
	})
	if !stopWake() {
		<-woken
		_ = t.stdin.SetWriteDeadline(time.Time{})
	}
	if pollErr != nil {
		attemptErr = pollErr
		if errors.Is(pollErr, os.ErrDeadlineExceeded) && ctx.Err() != nil {
			attemptErr = ctx.Err()
		} else if t.closing.Load() {
			attemptErr = t.closedOrExitErr()
		}
	}
	if attemptErr != nil {
		if totalWritten > 0 {
			if t.abortWrite(payload[:totalWritten]) {
				return true, fmt.Errorf("%w: %w", ErrFrameDiscarded, attemptErr)
			}
			// A later frame would be appended to an incomplete NDJSON record.
			t.closing.Store(true)
			t.startClose(false, false)
		}
		return totalWritten > 0, fmt.Errorf("write stdin frame: %w", attemptErr)
	}
	return true, nil
}

// Still under writeSem. Never continue a revoked frame. A shared protocol
// may explicitly discard it and restore framing before the next writer.
func (t *Stdio) abortWrite(prefix []byte) bool {
	if t.abortPartialFrame == nil || t.closing.Load() {
		return false
	}
	marker := t.abortPartialFrame(prefix)
	if len(marker) == 0 || t.stdin.SetWriteDeadline(time.Now().Add(time.Second)) != nil {
		return false
	}
	defer func() { _ = t.stdin.SetWriteDeadline(time.Time{}) }()
	n, err := t.stdin.Write(marker)
	return err == nil && n == len(marker)
}

// Close gracefully terminates the process group (SIGTERM -> grace -> SIGKILL),
// reaps the child process, and is safe to call concurrently and repeatedly.
func (t *Stdio) Close(ctx context.Context) error {
	if attempt := t.startClose(false, true); attempt != nil {
		select {
		case <-attempt.done:
			if attempt.err != nil {
				return attempt.err
			}
		case <-t.groupDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case <-t.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *Stdio) startClose(immediate, retry bool) *closeAttempt {
	t.closeMu.Lock()
	defer t.closeMu.Unlock()

	select {
	case <-t.groupDone:
		return nil
	default:
	}
	previous := t.closeAttempt
	if previous != nil {
		if !retry {
			return previous
		}
		select {
		case <-previous.done:
		default:
			return previous
		}
	}
	attempt := &closeAttempt{done: make(chan struct{})}
	t.closeAttempt = attempt
	if previous == nil {
		go t.runCloseSequence(attempt, immediate)
	} else {
		t.closeRequests <- attempt
	}
	return attempt
}

func (t *Stdio) runCloseSequence(attempt *closeAttempt, immediate bool) {
	t.closing.Store(true)
	close(t.closeCh)
	_ = t.stdin.Close()

	if t.finishCloseAttempt(attempt, immediate) {
		return
	}

	// Keep the unreaped leader and the lease until positive confirmation.
	// Continue observing a late exit. Only explicit callers request more signals.
	ticker := time.NewTicker(closeRetryDelay)
	defer ticker.Stop()
	for range ticker.C {
		if live, err := process.GroupAlive(t.pgid, 0); err == nil && !live {
			close(t.groupDone)
			return
		}
		select {
		case next := <-t.closeRequests:
			if t.finishCloseAttempt(next, true) {
				return
			}
			ticker.Reset(closeRetryDelay)
		default:
		}
	}
}

func (t *Stdio) finishCloseAttempt(attempt *closeAttempt, immediate bool) bool {
	attempt.err = t.terminateGroup(immediate)
	if attempt.err == nil {
		close(t.groupDone)
	}
	close(attempt.done)
	return attempt.err == nil
}

func (t *Stdio) terminateGroup(immediate bool) error {
	// cmd.Wait cannot reap this child before groupDone. Its reserved PID
	// prevents numeric group-ID reuse for both signals, even after it exits.
	if !immediate {
		if t.signalGroup(t.pgid, syscall.SIGTERM) == nil {
			grace, cancel := context.WithTimeout(context.Background(), t.closeGrace)
			err := process.WaitGroupExit(grace, t.pgid)
			cancel()
			if err == nil {
				return nil
			}
		}
	}

	// Keep the watchdog armed in case the owner dies during an unconfirmed stop.
	if err := t.signalGroup(t.pgid, syscall.SIGKILL); err != nil {
		return fmt.Errorf("kill process group %d: %w", t.pgid, err)
	}
	confirm, cancel := context.WithTimeout(context.Background(), groupKillTimeout)
	defer cancel()
	if err := process.WaitGroupExit(confirm, t.pgid); err != nil {
		return fmt.Errorf("confirm termination of process group %d: %w", t.pgid, err)
	}
	return nil
}

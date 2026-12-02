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

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	defaultCloseGrace = 500 * time.Millisecond
	maxStderrBytes    = 8 * 1024
)

// ErrTransportClosed indicates the transport has closed or the child process has exited.
var ErrTransportClosed = errors.New("stdio transport closed")

// Config configures a JsonRpcStdioTransport child process.
type Config struct {
	Binary             string
	Args               []string
	Dir                string
	Env                []string // If nil, ScrubEnv(os.Environ(), AllowedEnvPrefixes, ExtraEnv) is used.
	AllowedEnvPrefixes []string
	ExtraEnv           map[string]string
	MaxFrameBytes      int
	CloseGrace         time.Duration
	ForceWatchdog      bool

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

// CallResult reports the outcome of a JSON-RPC Call, preserving whether any
// bytes were written to stdin so drivers can accurately classify NotSent vs Uncertain.
type CallResult struct {
	Written  bool
	Result   json.RawMessage
	RPCError *RPCError
	Err      error
}

type rpcResponse struct {
	result       json.RawMessage
	rpcErr       *RPCError
	transportErr error
}

type writeDeadliner interface {
	SetWriteDeadline(t time.Time) error
}

// JsonRpcStdioTransport manages a single NDJSON JSON-RPC 2.0 child process over stdio.
type JsonRpcStdioTransport struct {
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	stdout        io.ReadCloser
	stderr        io.ReadCloser
	watchdog      *procWatchdog
	pid           int
	pgid          int
	maxFrameBytes int
	closeGrace    time.Duration

	onNotification  func(method string, params json.RawMessage)
	onServerRequest func(req IncomingRequest)
	onFrameError    func(err error)
	onStderr        func(line string)
	onExit          func(err error)

	writeSem       chan struct{}
	closing        atomic.Bool
	closeCh        chan struct{}
	closeChOnce    sync.Once
	stdinCloseOnce sync.Once

	pendingMu sync.Mutex
	pending   map[string]chan rpcResponse

	stateMu   sync.RWMutex
	exited    bool
	exitErr   error
	stderrBuf bytes.Buffer

	nextID atomic.Int64

	ioWG      sync.WaitGroup
	doneCh    chan struct{}
	closeOnce sync.Once
	closeDone chan struct{}
	closeErr  error
}

// Start spawns the configured CLI process, invokes OnSpawned before any I/O,
// and starts the stdio read/stderr/wait loops.
func Start(_ context.Context, cfg Config) (*JsonRpcStdioTransport, error) {
	if cfg.Binary == "" {
		return nil, fmt.Errorf("transport binary path is required")
	}

	maxFrame := cfg.MaxFrameBytes
	if maxFrame <= 0 {
		maxFrame = DefaultMaxFrameBytes
	}
	closeGrace := cfg.CloseGrace
	if closeGrace <= 0 {
		closeGrace = defaultCloseGrace
	}

	useWatchdog := useWatchdogByDefault() || cfg.ForceWatchdog

	var cmd *exec.Cmd
	if useWatchdog {
		exePath, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("resolve watchdog executable: %w", err)
		}
		wdArgs := make([]string, 0, 2+len(cfg.Args))
		wdArgs = append(wdArgs, "--", cfg.Binary)
		wdArgs = append(wdArgs, cfg.Args...)
		cmd = exec.Command(exePath, wdArgs...)
	} else {
		cmd = exec.Command(cfg.Binary, cfg.Args...)
	}
	cmd.Dir = cfg.Dir
	if cfg.Env != nil {
		cmd.Env = append([]string(nil), cfg.Env...)
	} else {
		cmd.Env = ScrubEnv(os.Environ(), cfg.AllowedEnvPrefixes, cfg.ExtraEnv)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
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

	var watchdog *procWatchdog
	if useWatchdog {
		watchdog, err = configureWatchdogProcAttr(cmd)
	} else {
		watchdog, err = configureDirectProcAttr(cmd)
	}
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
	watchdog.afterStart()

	pid := cmd.Process.Pid
	pgid := resolvePGID(pid)
	procIdentity := ProcessIdentity(pid)

	// Run OnSpawned synchronously right after cmd.Start() and BEFORE any protocol traffic.
	if cfg.OnSpawned != nil {
		lease := domain.RuntimeLease{
			SessionID:       cfg.SessionID,
			LaunchAttemptID: cfg.LaunchAttemptID,
			PID:             pid,
			PGID:            pgid,
			ProcessIdentity: procIdentity,
			StartedAt:       startedAt,
		}
		if cbErr := cfg.OnSpawned(lease); cbErr != nil {
			_ = stdin.Close()
			watchdog.closeParent()
			killErr := signalProcessGroup(pgid, syscall.SIGKILL)
			_ = stdout.Close()
			_ = stderr.Close()

			waitDone := make(chan struct{})
			go func() {
				_ = cmd.Wait()
				close(waitDone)
			}()

			timer := time.NewTimer(closeGrace + time.Second)
			defer timer.Stop()

			select {
			case <-waitDone:
				if killErr != nil {
					return nil, fmt.Errorf("onSpawned (%w); %w: %w", cbErr, domain.ErrCloseFailed, killErr)
				}
				return nil, cbErr
			case <-timer.C:
				if killErr != nil {
					return nil, fmt.Errorf("onSpawned (%w); %w: kill=%w; timed out waiting for pid %d exit", cbErr, domain.ErrCloseFailed, killErr, pid)
				}
				return nil, fmt.Errorf("onSpawned (%w); %w: timed out waiting for pid %d exit", cbErr, domain.ErrCloseFailed, pid)
			}
		}
	}

	writeSem := make(chan struct{}, 1)
	writeSem <- struct{}{}

	t := &JsonRpcStdioTransport{
		cmd:             cmd,
		stdin:           stdin,
		stdout:          stdout,
		stderr:          stderr,
		watchdog:        watchdog,
		pid:             pid,
		pgid:            pgid,
		maxFrameBytes:   maxFrame,
		closeGrace:      closeGrace,
		onNotification:  cfg.OnNotification,
		onServerRequest: cfg.OnServerRequest,
		onFrameError:    cfg.OnFrameError,
		onStderr:        cfg.OnStderr,
		onExit:          cfg.OnExit,
		writeSem:        writeSem,
		closeCh:         make(chan struct{}),
		pending:         make(map[string]chan rpcResponse),
		doneCh:          make(chan struct{}),
		closeDone:       make(chan struct{}),
	}

	t.ioWG.Add(2)
	go t.readLoop()
	go t.stderrLoop()
	go t.waitLoop()

	return t, nil
}

// PID returns the child process ID.
func (t *JsonRpcStdioTransport) PID() int { return t.pid }

// PGID returns the child process group ID.
func (t *JsonRpcStdioTransport) PGID() int { return t.pgid }

// Done returns a channel closed once the child process has exited and been reaped.
func (t *JsonRpcStdioTransport) Done() <-chan struct{} { return t.doneCh }

// RecentStderr returns the captured tail of stderr for diagnostics.
func (t *JsonRpcStdioTransport) RecentStderr() string {
	t.stateMu.RLock()
	defer t.stateMu.RUnlock()
	return strings.TrimSpace(t.stderrBuf.String())
}

// WriteFrame writes a single NDJSON frame to stdin while holding the write semaphore.
// beforeWrite runs synchronously while holding writeSem immediately before stdin.Write.
// If beforeWrite returns an error, zero bytes are written and (false, err) is returned.
func (t *JsonRpcStdioTransport) WriteFrame(ctx context.Context, frame []byte, beforeWrite func() error) (bool, error) {
	trimmed := bytes.TrimRight(frame, "\r\n")
	if len(trimmed) == 0 {
		return false, fmt.Errorf("empty frame")
	}
	if bytes.IndexByte(trimmed, '\n') >= 0 {
		return false, fmt.Errorf("frame contains embedded newline")
	}
	if len(trimmed)+1 > t.maxFrameBytes {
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

	if beforeWrite != nil {
		if err := beforeWrite(); err != nil {
			return false, err
		}
	}

	// Re-check close/cancel state strictly before entering stdin.Write.
	if t.closing.Load() || t.hasExited() {
		return false, t.closedOrExitErr()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	var interruptedByCtx atomic.Bool
	var interruptedByClose atomic.Bool
	if dl, ok := t.stdin.(writeDeadliner); ok {
		watchDone := make(chan struct{})
		var watchWG sync.WaitGroup
		watchWG.Add(1)
		go func() {
			defer watchWG.Done()
			select {
			case <-watchDone:
				return
			case <-ctx.Done():
				interruptedByCtx.Store(true)
				_ = dl.SetWriteDeadline(time.Now())
			case <-t.closeCh:
				interruptedByClose.Store(true)
				_ = dl.SetWriteDeadline(time.Now())
			case <-t.doneCh:
				interruptedByClose.Store(true)
				_ = dl.SetWriteDeadline(time.Now())
			}
		}()
		defer func() {
			close(watchDone)
			watchWG.Wait()
			_ = dl.SetWriteDeadline(time.Time{})
		}()
	}

	totalWritten := 0
	for totalWritten < len(payload) {
		n, err := t.stdin.Write(payload[totalWritten:])
		totalWritten += n
		if err != nil {
			uncertain := totalWritten > 0 || errors.Is(err, os.ErrDeadlineExceeded)
			if interruptedByCtx.Load() && errors.Is(err, os.ErrDeadlineExceeded) {
				return uncertain, fmt.Errorf("write stdin frame: %w (%w)", ctx.Err(), err)
			}
			if interruptedByClose.Load() && (errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, os.ErrClosed)) {
				return uncertain, fmt.Errorf("write stdin frame: %w (%w)", t.closedOrExitErr(), err)
			}
			return uncertain, fmt.Errorf("write stdin frame: %w", err)
		}
	}

	return true, nil
}

// Call sends a JSON-RPC 2.0 request and waits for the correlated response.
func (t *JsonRpcStdioTransport) Call(ctx context.Context, method string, params any, beforeWrite func() error) CallResult {
	id := t.nextID.Add(1)
	idKey := strconv.FormatInt(id, 10)

	raw, err := json.Marshal(outgoingRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return CallResult{Written: false, Err: fmt.Errorf("marshal request %s: %w", method, err)}
	}
	if len(raw)+1 > t.maxFrameBytes {
		return CallResult{Written: false, Err: domain.ErrPayloadTooLarge}
	}

	respCh := make(chan rpcResponse, 1)
	if !t.registerPending(idKey, respCh) {
		return CallResult{Written: false, Err: t.closedOrExitErr()}
	}

	written, err := t.WriteFrame(ctx, raw, beforeWrite)
	if err != nil {
		t.removePending(idKey)
		return CallResult{Written: written, Err: err}
	}

	select {
	case resp := <-respCh:
		if resp.transportErr != nil {
			return CallResult{Written: true, Err: resp.transportErr}
		}
		if resp.rpcErr != nil {
			return CallResult{Written: true, RPCError: resp.rpcErr, Err: resp.rpcErr}
		}
		return CallResult{Written: true, Result: resp.result}
	case <-ctx.Done():
		t.removePending(idKey)
		return CallResult{Written: true, Err: ctx.Err()}
	case <-t.doneCh:
		t.removePending(idKey)
		return CallResult{Written: true, Err: t.closedOrExitErr()}
	}
}

// Notify sends a JSON-RPC 2.0 notification without expecting a response.
func (t *JsonRpcStdioTransport) Notify(ctx context.Context, method string, params any, beforeWrite func() error) (bool, error) {
	raw, err := json.Marshal(outgoingNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return false, fmt.Errorf("marshal notification %s: %w", method, err)
	}
	return t.WriteFrame(ctx, raw, beforeWrite)
}

// Respond sends a JSON-RPC 2.0 response to a server-initiated request.
func (t *JsonRpcStdioTransport) Respond(ctx context.Context, rawID json.RawMessage, result any, beforeWrite func() error) (bool, error) {
	raw, err := json.Marshal(outgoingResponse{
		JSONRPC: "2.0",
		ID:      rawID,
		Result:  result,
	})
	if err != nil {
		return false, fmt.Errorf("marshal response: %w", err)
	}
	return t.WriteFrame(ctx, raw, beforeWrite)
}

// RespondError sends a JSON-RPC 2.0 error response to a server-initiated request.
func (t *JsonRpcStdioTransport) RespondError(
	ctx context.Context,
	rawID json.RawMessage,
	code int,
	message string,
	beforeWrite func() error,
) (bool, error) {
	raw, err := json.Marshal(outgoingResponse{
		JSONRPC: "2.0",
		ID:      rawID,
		Error: &RPCError{
			Code:    code,
			Message: message,
		},
	})
	if err != nil {
		return false, fmt.Errorf("marshal error response: %w", err)
	}
	return t.WriteFrame(ctx, raw, beforeWrite)
}

// Close gracefully terminates the process group (SIGTERM -> grace -> SIGKILL),
// reaps the child process, and is safe to call concurrently and repeatedly.
func (t *JsonRpcStdioTransport) Close(ctx context.Context) error {
	t.closeOnce.Do(func() {
		go t.runCloseSequence()
	})

	select {
	case <-t.closeDone:
		return t.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *JsonRpcStdioTransport) runCloseSequence() {
	defer close(t.closeDone)
	defer t.watchdog.closeParent()

	t.closing.Store(true)
	t.closeChOnce.Do(func() {
		close(t.closeCh)
	})
	if dl, ok := t.stdin.(writeDeadliner); ok {
		_ = dl.SetWriteDeadline(time.Now())
	}
	t.stdinCloseOnce.Do(func() {
		_ = t.stdin.Close()
	})

	if !t.hasExited() {
		if err := signalProcessGroup(t.pgid, syscall.SIGTERM); err != nil {
			t.closeErr = err
		}

		timer := time.NewTimer(t.closeGrace)
		select {
		case <-t.doneCh:
			timer.Stop()
		case <-timer.C:
			t.watchdog.closeParent()
			if err := signalProcessGroup(t.pgid, syscall.SIGKILL); err != nil && t.closeErr == nil {
				t.closeErr = err
			}
			<-t.doneCh
		}
	}
}

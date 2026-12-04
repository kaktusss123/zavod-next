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

// Config configures a JsonRpcStdioTransport child process.
type Config struct {
	Binary             string
	Args               []string
	Dir                string
	Env                []string // If nil, ScrubEnv(os.Environ(), AllowedEnvPrefixes, ExtraEnv) is used.
	AllowedEnvPrefixes []string
	ExtraEnv           map[string]string
	MaxFrameBytes      int
	CloseOnFrameError  bool // Discard the connection after an unreadable incoming frame.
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

type closeAttempt struct {
	done chan struct{}
	err  error
}

// JsonRpcStdioTransport manages a single NDJSON JSON-RPC 2.0 child process over stdio.
type JsonRpcStdioTransport struct {
	cmd           *exec.Cmd
	stdin         *os.File
	stdinRaw      syscall.RawConn
	stdout        io.ReadCloser
	stderr        io.ReadCloser
	watchdog      *procWatchdog
	signalGroup   func(int, syscall.Signal) error
	pid           int
	pgid          int
	maxFrameBytes int
	closeGrace    time.Duration

	onNotification    func(method string, params json.RawMessage)
	onServerRequest   func(req IncomingRequest)
	onFrameError      func(err error)
	closeOnFrameError bool
	frameErr          error // Written by readLoop, observed after ioWG.Wait.
	onStderr          func(line string)
	onExit            func(err error)

	writeSem chan struct{}
	closing  atomic.Bool
	closeCh  chan struct{}

	pendingMu sync.Mutex
	pending   map[string]chan rpcResponse

	stateMu   sync.RWMutex
	exited    bool
	exitErr   error
	stderrBuf bytes.Buffer

	nextID atomic.Int64

	ioWG          sync.WaitGroup
	groupDone     chan struct{}
	doneCh        chan struct{}
	closeMu       sync.Mutex
	closeAttempt  *closeAttempt
	closeRequests chan *closeAttempt
}

// Start spawns the configured CLI process, invokes OnSpawned before any I/O,
// and starts the stdio read/stderr/wait loops. On ErrCloseFailed it returns
// the transport so callers can retry termination.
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

	t := &JsonRpcStdioTransport{
		cmd:               cmd,
		stdin:             stdin,
		stdinRaw:          stdinRaw,
		stdout:            stdout,
		stderr:            stderr,
		watchdog:          watchdog,
		signalGroup:       signalGroup,
		pid:               pid,
		pgid:              pgid,
		maxFrameBytes:     maxFrame,
		closeGrace:        closeGrace,
		onNotification:    cfg.OnNotification,
		onServerRequest:   cfg.OnServerRequest,
		onFrameError:      cfg.OnFrameError,
		closeOnFrameError: cfg.CloseOnFrameError,
		onStderr:          cfg.OnStderr,
		onExit:            cfg.OnExit,
		writeSem:          writeSem,
		closeCh:           make(chan struct{}),
		pending:           make(map[string]chan rpcResponse),
		doneCh:            make(chan struct{}),
		closeRequests:     make(chan *closeAttempt, 1),
		groupDone:         make(chan struct{}),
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

// ProcessStartError reports an exec failure from the watchdog after it exits.
func (t *JsonRpcStdioTransport) ProcessStartError() error {
	t.stateMu.RLock()
	defer t.stateMu.RUnlock()

	var exitErr *exec.ExitError
	if !errors.As(t.exitErr, &exitErr) || exitErr.ExitCode() != watchdogStartFailed {
		return nil
	}
	line := strings.TrimSpace(t.stderrBuf.String())
	quoted, ok := strings.CutPrefix(line, watchdogStartErrorPrefix)
	if !ok {
		return nil
	}
	message, err := strconv.Unquote(quoted)
	if err != nil {
		return nil
	}
	return fmt.Errorf("start CLI: %s", message)
}

// WriteFrame writes a single NDJSON frame to stdin while holding the write semaphore.
// If beforeWrite returns an error, zero bytes are written and (false, err) is returned.
func (t *JsonRpcStdioTransport) WriteFrame(ctx context.Context, frame []byte, beforeWrite func() error) (bool, error) {
	return t.writeFrame(ctx, frame, domain.DeliveryGuard{BeforeWrite: beforeWrite})
}

func (t *JsonRpcStdioTransport) writeFrame(ctx context.Context, frame []byte, guard domain.DeliveryGuard) (bool, error) {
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
	defer func() {
		if !stopWake() {
			<-woken
			_ = t.stdin.SetWriteDeadline(time.Time{})
		}
	}()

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
			// A later frame would be appended to an incomplete NDJSON record.
			t.closing.Store(true)
			t.startClose(false, false)
		}
		return totalWritten > 0, fmt.Errorf("write stdin frame: %w", attemptErr)
	}
	return true, nil
}

// RequestFrameSize measures the encoding used by Call, reserving room for
// the longest JSON-RPC request identifier and its terminating newline.
func RequestFrameSize(method string, params any) (int, error) {
	raw, err := marshalRequest(-1<<63, method, params)
	if err != nil {
		return 0, err
	}
	return len(raw) + 1, nil
}

func marshalRequest(id int64, method string, params any) ([]byte, error) {
	return json.Marshal(outgoingRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
}

// Call sends a JSON-RPC 2.0 request and waits for the correlated response.
func (t *JsonRpcStdioTransport) Call(ctx context.Context, method string, params any, beforeWrite func() error) CallResult {
	return t.CallGuarded(ctx, method, params, domain.DeliveryGuard{BeforeWrite: beforeWrite})
}

// CallGuarded sends a JSON-RPC request with write authorization checked for each syscall.
func (t *JsonRpcStdioTransport) CallGuarded(ctx context.Context, method string, params any, guard domain.DeliveryGuard) CallResult {
	pending, written, err := t.CallAsyncGuarded(ctx, method, params, guard)
	if err != nil {
		return CallResult{Written: written, Err: err}
	}
	return pending.Wait(ctx)
}

// PendingCall is a fully written JSON-RPC request awaiting its response.
// Wait must be called once to collect the response or release its pending slot.
type PendingCall struct {
	transport *JsonRpcStdioTransport
	idKey     string
	response  <-chan rpcResponse
}

// CallAsyncGuarded writes the complete request under guard. The write context
// applies only to stdin; callers choose the response lifetime when calling Wait.
// On error, written indicates whether any bytes reached stdin, as in CallGuarded.
func (t *JsonRpcStdioTransport) CallAsyncGuarded(ctx context.Context, method string, params any, guard domain.DeliveryGuard) (*PendingCall, bool, error) {
	id := t.nextID.Add(1)
	idKey := strconv.FormatInt(id, 10)
	raw, err := marshalRequest(id, method, params)
	if err != nil {
		return nil, false, fmt.Errorf("marshal request %s: %w", method, err)
	}
	if len(raw)+1 > t.maxFrameBytes {
		return nil, false, domain.ErrPayloadTooLarge
	}

	respCh := make(chan rpcResponse, 1)
	if !t.registerPending(idKey, respCh) {
		return nil, false, t.closedOrExitErr()
	}

	written, err := t.writeFrame(ctx, raw, guard)
	if err != nil {
		t.removePending(idKey)
		return nil, written, err
	}
	return &PendingCall{transport: t, idKey: idKey, response: respCh}, true, nil
}

// Wait receives the correlated response or abandons it when ctx is cancelled.
func (p *PendingCall) Wait(ctx context.Context) CallResult {
	select {
	case resp := <-p.response:
		if resp.transportErr != nil {
			return CallResult{Written: true, Err: resp.transportErr}
		}
		if resp.rpcErr != nil {
			return CallResult{Written: true, RPCError: resp.rpcErr, Err: resp.rpcErr}
		}
		return CallResult{Written: true, Result: resp.result}
	case <-ctx.Done():
		p.transport.removePending(p.idKey)
		return CallResult{Written: true, Err: ctx.Err()}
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
	return t.RespondGuarded(ctx, rawID, result, domain.DeliveryGuard{BeforeWrite: beforeWrite})
}

// RespondGuarded sends a JSON-RPC response with write authorization checked for each syscall.
func (t *JsonRpcStdioTransport) RespondGuarded(ctx context.Context, rawID json.RawMessage, result any, guard domain.DeliveryGuard) (bool, error) {
	raw, err := json.Marshal(outgoingResponse{
		JSONRPC: "2.0",
		ID:      rawID,
		Result:  result,
	})
	if err != nil {
		return false, fmt.Errorf("marshal response: %w", err)
	}
	return t.writeFrame(ctx, raw, guard)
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

func (t *JsonRpcStdioTransport) startClose(immediate, retry bool) *closeAttempt {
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

func (t *JsonRpcStdioTransport) runCloseSequence(attempt *closeAttempt, immediate bool) {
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

func (t *JsonRpcStdioTransport) finishCloseAttempt(attempt *closeAttempt, immediate bool) bool {
	attempt.err = t.terminateGroup(immediate)
	if attempt.err == nil {
		close(t.groupDone)
	}
	close(attempt.done)
	return attempt.err == nil
}

func (t *JsonRpcStdioTransport) terminateGroup(immediate bool) error {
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

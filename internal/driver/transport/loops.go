package transport

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/process"
)

func (t *JsonRpcStdioTransport) readLoop() {
	defer t.ioWG.Done()
	reader := bufio.NewReaderSize(t.stdout, 64*1024)

	for {
		line, err := ReadNDJSONFrame(reader, t.maxFrameBytes)
		if err != nil {
			if errors.Is(err, io.EOF) || (errors.Is(err, os.ErrDeadlineExceeded) && t.closing.Load()) {
				return
			}
			if t.reportFrameError(err) || !errors.Is(err, domain.ErrPayloadTooLarge) {
				return
			}
			continue
		}
		if len(line) != 0 {
			if err := t.dispatchFrame(line); err != nil && t.reportFrameError(err) {
				return
			}
		}
	}
}

func (t *JsonRpcStdioTransport) reportFrameError(err error) bool {
	if t.closeOnFrameError {
		// Treat unreadable input as a transport failure, even when the
		// incoming frame exceeded a size limit.
		t.frameErr = fmt.Errorf("%w: unreadable JSON-RPC response: %s", ErrTransportClosed, err.Error())
		t.closing.Store(true)
		t.startClose(true, false)
	}
	if t.onFrameError != nil {
		t.onFrameError(err)
	}
	return t.closeOnFrameError
}

func (t *JsonRpcStdioTransport) dispatchFrame(line []byte) error {
	var env rawEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return fmt.Errorf("decode json-rpc frame: %w", err)
	}

	idKey, hasID := NormalizeIDKey(env.ID)

	switch {
	case env.Method != "" && hasID:
		if t.onServerRequest != nil {
			rawID := append(json.RawMessage(nil), bytes.TrimSpace(env.ID)...)
			params := append(json.RawMessage(nil), env.Params...)
			t.onServerRequest(IncomingRequest{
				RawID:  rawID,
				IDKey:  idKey,
				Method: env.Method,
				Params: params,
			})
		}
	case env.Method != "":
		if t.onNotification != nil {
			params := append(json.RawMessage(nil), env.Params...)
			t.onNotification(env.Method, params)
		}
	case hasID:
		resp, err := env.response()
		if err != nil {
			if !t.closeOnFrameError {
				t.deliverResponse(idKey, rpcResponse{transportErr: err})
			}
			return err
		}
		t.deliverResponse(idKey, resp)
	default:
		return fmt.Errorf("unrecognized json-rpc frame")
	}
	return nil
}

func (t *JsonRpcStdioTransport) stderrLoop() {
	defer t.ioWG.Done()
	reader := bufio.NewReaderSize(t.stderr, 8*1024)

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			t.appendStderr(trimmed)
			if t.onStderr != nil {
				t.onStderr(trimmed)
			}
		}
		if err != nil {
			return
		}
	}
}

func (t *JsonRpcStdioTransport) appendStderr(line string) {
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	if t.stderrBuf.Len() > 0 {
		t.stderrBuf.WriteByte('\n')
	}
	t.stderrBuf.WriteString(line)
	if t.stderrBuf.Len() > maxStderrBytes {
		excess := t.stderrBuf.Len() - maxStderrBytes
		t.stderrBuf.Next(excess)
	}
}

func (t *JsonRpcStdioTransport) waitLoop() {
	// A descendant can close or inherit the CLI pipes independently of the
	// leader. Observe the actual child exit, preserving its PID until close.
	observeErr := process.WaitChildExit(t.pid)
	t.startClose(observeErr != nil, false)
	<-t.groupDone

	// Drain any buffered records. A process outside the group can still hold
	// an inherited pipe, so put a bound on how long an idle read can wait.
	deadline := time.Now().Add(defaultCloseGrace)
	if pipe, ok := t.stdout.(interface{ SetReadDeadline(time.Time) error }); ok {
		_ = pipe.SetReadDeadline(deadline)
	}
	if pipe, ok := t.stderr.(interface{ SetReadDeadline(time.Time) error }); ok {
		_ = pipe.SetReadDeadline(deadline)
	}
	t.ioWG.Wait()
	waitErr := errors.Join(t.cmd.Wait(), t.frameErr)
	t.watchdog.closeParent()

	t.stateMu.Lock()
	t.exited = true
	t.exitErr = waitErr
	t.stateMu.Unlock()

	failErr := waitErr
	if failErr == nil {
		failErr = ErrTransportClosed
	}
	t.failAllPending(failErr)
	close(t.doneCh)

	if t.onExit != nil {
		t.onExit(waitErr)
	}
}

func (t *JsonRpcStdioTransport) registerPending(idKey string, ch chan rpcResponse) bool {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	if t.closing.Load() || t.hasExited() {
		return false
	}
	t.pending[idKey] = ch
	return true
}

func (t *JsonRpcStdioTransport) removePending(idKey string) {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	delete(t.pending, idKey)
}

func (t *JsonRpcStdioTransport) deliverResponse(idKey string, resp rpcResponse) {
	t.pendingMu.Lock()
	ch, ok := t.pending[idKey]
	if ok {
		delete(t.pending, idKey)
	}
	t.pendingMu.Unlock()
	if ok {
		ch <- resp
	}
}

func (t *JsonRpcStdioTransport) failAllPending(err error) {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	for idKey, ch := range t.pending {
		ch <- rpcResponse{transportErr: err}
		delete(t.pending, idKey)
	}
}

func (t *JsonRpcStdioTransport) hasExited() bool {
	t.stateMu.RLock()
	defer t.stateMu.RUnlock()
	return t.exited
}

func (t *JsonRpcStdioTransport) closedOrExitErr() error {
	t.stateMu.RLock()
	exitErr := t.exitErr
	t.stateMu.RUnlock()
	if exitErr != nil {
		return fmt.Errorf("%w: %w", ErrTransportClosed, exitErr)
	}
	return ErrTransportClosed
}

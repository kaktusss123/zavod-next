package transport

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/process"
)

func (t *Stdio) readLoop() {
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
		if len(line) != 0 && t.onFrame != nil {
			if err := t.onFrame(line); err != nil && t.reportFrameError(err) {
				return
			}
		}
	}
}

func (t *Stdio) reportFrameError(err error) bool {
	if t.closeOnFrameError {
		// Treat unreadable input as a transport failure, even when the
		// incoming frame exceeded a size limit.
		t.frameErr = fmt.Errorf("%w: unreadable NDJSON frame: %s", ErrTransportClosed, err.Error())
		t.closing.Store(true)
		t.startClose(true, false)
	}
	if t.onFrameError != nil {
		t.onFrameError(err)
	}
	return t.closeOnFrameError
}

func (t *Stdio) stderrLoop() {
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

func (t *Stdio) appendStderr(line string) {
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

func (t *Stdio) waitLoop() {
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
	if t.onStopping != nil {
		t.onStopping(failErr)
	}
	close(t.doneCh)

	if t.onExit != nil {
		t.onExit(waitErr)
	}
}

func (t *Stdio) hasExited() bool {
	t.stateMu.RLock()
	defer t.stateMu.RUnlock()
	return t.exited
}

func (t *Stdio) closedOrExitErr() error {
	t.stateMu.RLock()
	exitErr := t.exitErr
	t.stateMu.RUnlock()
	if exitErr != nil {
		return fmt.Errorf("%w: %w", ErrTransportClosed, exitErr)
	}
	return ErrTransportClosed
}

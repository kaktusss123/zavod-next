package transport

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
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

const stderrTruncatedSuffix = "... [truncated]"

// stderrTail retains only the last maxStderrBytes of stderr in a fixed-capacity ring buffer.
type stderrTail struct {
	buf   []byte
	start int
	len   int
}

func (b *stderrTail) write(p []byte) {
	if len(p) == 0 {
		return
	}
	if b.buf == nil {
		b.buf = make([]byte, maxStderrBytes)
	}
	if len(p) >= maxStderrBytes {
		copy(b.buf, p[len(p)-maxStderrBytes:])
		b.start = 0
		b.len = maxStderrBytes
		return
	}
	end := (b.start + b.len) % maxStderrBytes
	first := copy(b.buf[end:], p)
	if first < len(p) {
		copy(b.buf, p[first:])
	}
	if b.len+len(p) <= maxStderrBytes {
		b.len += len(p)
	} else {
		b.start = (b.start + b.len + len(p) - maxStderrBytes) % maxStderrBytes
		b.len = maxStderrBytes
	}
}

func (b *stderrTail) String() string {
	if b.len == 0 {
		return ""
	}
	out := make([]byte, b.len)
	first := copy(out, b.buf[b.start:min(b.start+b.len, maxStderrBytes)])
	if first < b.len {
		copy(out[first:], b.buf[:b.len-first])
	}
	return string(out)
}

type stderrLineEmitter struct {
	limit     int
	emit      func(string)
	buf       []byte
	truncated bool
}

func (e *stderrLineEmitter) write(chunk []byte) {
	for len(chunk) > 0 {
		nl := bytes.IndexByte(chunk, '\n')
		var seg []byte
		if nl >= 0 {
			seg = chunk[:nl]
			chunk = chunk[nl+1:]
		} else {
			seg = chunk
			chunk = nil
		}

		// Strip a trailing CR immediately before LF so a line of exact length
		// e.limit terminated by CRLF is not marked truncated.
		if nl >= 0 {
			if len(seg) > 0 && seg[len(seg)-1] == '\r' {
				seg = seg[:len(seg)-1]
			} else if len(seg) == 0 && !e.truncated && len(e.buf) > 0 && e.buf[len(e.buf)-1] == '\r' {
				e.buf = e.buf[:len(e.buf)-1]
			}
		}

		if !e.truncated && len(seg) > 0 {
			if e.buf == nil {
				e.buf = make([]byte, 0, e.limit)
			}
			room := e.limit - len(e.buf)
			if len(seg) <= room {
				e.buf = append(e.buf, seg...)
			} else {
				if room > 0 {
					e.buf = append(e.buf, seg[:room]...)
				}
				e.truncated = true
			}
		}

		if nl >= 0 {
			e.flush()
		}
	}
}

func (e *stderrLineEmitter) flushEOF() {
	if len(e.buf) > 0 || e.truncated {
		e.flush()
	}
}

func (e *stderrLineEmitter) flush() {
	line := bytes.TrimRight(e.buf, "\r")
	if e.truncated {
		maxPrefix := max(0, e.limit-len(stderrTruncatedSuffix))
		if len(line) > maxPrefix {
			line = line[:maxPrefix]
		}
		e.emit(string(line) + stderrTruncatedSuffix)
	} else {
		e.emit(string(line))
	}
	e.buf = e.buf[:0]
	e.truncated = false
}

func (t *Stdio) stderrLoop() {
	defer t.ioWG.Done()

	var emitter *stderrLineEmitter
	if t.onStderr != nil {
		emitter = &stderrLineEmitter{limit: maxStderrBytes, emit: t.onStderr}
	}

	var buf [4096]byte
	for {
		n, err := t.stderr.Read(buf[:])
		if n > 0 {
			chunk := buf[:n]
			t.appendStderr(chunk)
			if emitter != nil {
				emitter.write(chunk)
			}
		}
		if err != nil {
			if emitter != nil {
				emitter.flushEOF()
			}
			return
		}
	}
}

func (t *Stdio) appendStderr(chunk []byte) {
	t.stateMu.Lock()
	t.stderrTail.write(chunk)
	t.stateMu.Unlock()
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

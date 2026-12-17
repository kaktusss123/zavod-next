package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type chunkedReader struct {
	chunks [][]byte
	idx    int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.idx >= len(c.chunks) {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[c.idx])
	c.chunks[c.idx] = c.chunks[c.idx][n:]
	if len(c.chunks[c.idx]) == 0 {
		c.idx++
	}
	return n, nil
}

func (c *chunkedReader) Close() error { return nil }

type stream8MiBReader struct {
	prefixRemaining int
	tail            []byte
	tailOff         int
}

func (r *stream8MiBReader) Read(p []byte) (int, error) {
	if r.prefixRemaining > 0 {
		n := min(len(p), r.prefixRemaining)
		for i := range n {
			p[i] = 'A'
		}
		r.prefixRemaining -= n
		return n, nil
	}
	if r.tailOff < len(r.tail) {
		n := copy(p, r.tail[r.tailOff:])
		r.tailOff += n
		return n, nil
	}
	return 0, io.EOF
}

func (r *stream8MiBReader) Close() error { return nil }

func runStderrLoop(r io.ReadCloser, onStderr func(string)) *Stdio {
	tr := &Stdio{
		stderr:   r,
		onStderr: onStderr,
	}
	tr.ioWG.Add(1)
	tr.stderrLoop()
	tr.ioWG.Wait()
	return tr
}

func TestStderrLoopBoundsMemoryOn8MiBLineWithoutNewline(t *testing.T) {
	tail := make([]byte, maxStderrBytes)
	for i := range tail {
		tail[i] = byte('a' + (i % 26))
	}
	wantTail := string(tail)

	t.Run("without_callback", func(t *testing.T) {
		src := &stream8MiBReader{
			prefixRemaining: 8 << 20,
			tail:            tail,
		}
		tr := runStderrLoop(src, nil)

		if got := cap(tr.stderrTail.buf); got != maxStderrBytes {
			t.Fatalf("stderrTail backing capacity = %d, want %d", got, maxStderrBytes)
		}
		if got := tr.RecentStderr(); got != wantTail {
			t.Fatalf("RecentStderr len=%d mismatch (prefix=%q suffix=%q)", len(got), got[:min(16, len(got))], got[max(0, len(got)-16):])
		}
	})

	t.Run("with_callback_truncation_and_subsequent_lines", func(t *testing.T) {
		after := "\nsecond line\r\nthird line"
		src := &stream8MiBReader{
			prefixRemaining: 8 << 20,
			tail:            append(append([]byte(nil), tail...), after...),
		}
		var lines []string
		tr := runStderrLoop(src, func(line string) {
			lines = append(lines, line)
		})

		if got := cap(tr.stderrTail.buf); got != maxStderrBytes {
			t.Fatalf("stderrTail backing capacity = %d, want %d", got, maxStderrBytes)
		}
		if len(lines) != 3 {
			t.Fatalf("OnStderr emitted %d lines, want 3: %q", len(lines), lines)
		}
		wantTruncated := strings.Repeat("A", maxStderrBytes-len(stderrTruncatedSuffix)) + stderrTruncatedSuffix
		if lines[0] != wantTruncated {
			t.Fatalf("truncated line len=%d suffix=%q, want len=%d suffix=%q",
				len(lines[0]), lines[0][max(0, len(lines[0])-24):], len(wantTruncated), stderrTruncatedSuffix)
		}
		if lines[1] != "second line" || lines[2] != "third line" {
			t.Fatalf("subsequent lines = %q, want [\"second line\" \"third line\"]", lines[1:])
		}
		// Tail must contain the exact last maxStderrBytes of the stream.
		combinedTail := append(append([]byte(nil), tail...), after...)
		wantRecent := strings.TrimSpace(string(combinedTail[len(combinedTail)-maxStderrBytes:]))
		if got := tr.RecentStderr(); got != wantRecent {
			t.Fatalf("RecentStderr len=%d mismatch after subsequent lines", len(got))
		}
	})

	t.Run("with_callback_oversized_eof_without_newline", func(t *testing.T) {
		src := &stream8MiBReader{
			prefixRemaining: 8 << 20,
			tail:            tail,
		}
		var lines []string
		tr := runStderrLoop(src, func(line string) {
			lines = append(lines, line)
		})

		if got := cap(tr.stderrTail.buf); got != maxStderrBytes {
			t.Fatalf("stderrTail backing capacity = %d, want %d", got, maxStderrBytes)
		}
		if len(lines) != 1 {
			t.Fatalf("OnStderr emitted %d lines, want 1", len(lines))
		}
		wantTruncated := strings.Repeat("A", maxStderrBytes-len(stderrTruncatedSuffix)) + stderrTruncatedSuffix
		if lines[0] != wantTruncated {
			t.Fatalf("unterminated oversized line len=%d, want len=%d with truncation marker", len(lines[0]), len(wantTruncated))
		}
		if got := tr.RecentStderr(); got != wantTail {
			t.Fatalf("RecentStderr mismatch on unterminated 8 MiB stream")
		}
	})
}

func TestStderrLoopEdgeCasesAndFormatting(t *testing.T) {
	t.Run("empty_input", func(t *testing.T) {
		var lines []string
		tr := runStderrLoop(io.NopCloser(bytes.NewReader(nil)), func(line string) {
			lines = append(lines, line)
		})
		if tr.stderrTail.buf != nil {
			t.Fatalf("expected nil stderrTail buffer on empty input, got cap=%d", cap(tr.stderrTail.buf))
		}
		if got := tr.RecentStderr(); got != "" {
			t.Fatalf("RecentStderr() = %q, want empty", got)
		}
		if len(lines) != 0 {
			t.Fatalf("OnStderr emitted %q on empty input, want none", lines)
		}
	})

	t.Run("normal_lines_crlf_split_and_eof_without_newline", func(t *testing.T) {
		src := &chunkedReader{
			chunks: [][]byte{
				[]byte("first\r"),
				[]byte("\nsecond\n"),
				[]byte("third\r\n"),
				[]byte("unterminated"),
			},
		}
		var lines []string
		tr := runStderrLoop(src, func(line string) {
			lines = append(lines, line)
		})

		wantLines := []string{"first", "second", "third", "unterminated"}
		if !slices.Equal(lines, wantLines) {
			t.Fatalf("OnStderr lines = %q, want %q", lines, wantLines)
		}
		if got := tr.RecentStderr(); !strings.Contains(got, "first") || !strings.HasSuffix(got, "unterminated") {
			t.Fatalf("RecentStderr() = %q, want full content ending in unterminated", got)
		}
	})

	t.Run("exact_limit_line_not_truncated", func(t *testing.T) {
		exact := strings.Repeat("x", maxStderrBytes)
		var lines []string
		runStderrLoop(io.NopCloser(strings.NewReader(exact+"\r\nnext\n")), func(line string) {
			lines = append(lines, line)
		})
		if len(lines) != 2 || lines[0] != exact || lines[1] != "next" {
			t.Fatalf("exact-limit line was altered: len(lines)=%d len(lines[0])=%d lines[1]=%q", len(lines), len(lines[0]), lines[1])
		}
	})

	t.Run("emitter_backing_array_never_exceeds_limit", func(t *testing.T) {
		var got []string
		em := stderrLineEmitter{
			limit: maxStderrBytes,
			emit:  func(s string) { got = append(got, s) },
		}
		chunk := bytes.Repeat([]byte("z"), 4096)
		for range 2048 {
			em.write(chunk)
		}
		em.write([]byte("\nok\n"))
		if cap(em.buf) != maxStderrBytes {
			t.Fatalf("emitter buffer cap = %d, want %d", cap(em.buf), maxStderrBytes)
		}
		if len(got) != 2 || !strings.HasSuffix(got[0], stderrTruncatedSuffix) || len(got[0]) > maxStderrBytes || got[1] != "ok" {
			t.Fatalf("unexpected emitter output: count=%d firstLen=%d second=%q", len(got), len(got[0]), got[1])
		}
	})
}

func TestProcessStartErrorWithBoundedStderrTail(t *testing.T) {
	t.Run("missing_binary_reports_missing_executable", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist-cli")
		tr, err := StartStdio(t.Context(), Config{
			Binary:     missing,
			CloseGrace: 25 * time.Millisecond,
		}, nil)
		if err != nil {
			t.Fatalf("StartStdio: %v", err)
		}
		select {
		case <-tr.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for missing binary exit")
		}
		startErr := tr.ProcessStartError()
		if !errors.Is(startErr, errMissingExecutable) {
			t.Fatalf("ProcessStartError() = %v, want errMissingExecutable (stderr=%q)", startErr, tr.RecentStderr())
		}
	})

	t.Run("watchdog_prefix_parsed_directly", func(t *testing.T) {
		cmd := exec.Command("sh", "-c", "exit 127")
		exitErr := cmd.Run()
		if exitErr == nil {
			t.Fatal("expected non-zero exit error")
		}
		tr := runStderrLoop(io.NopCloser(strings.NewReader(watchdogStartErrorPrefix+`"permission denied"`+"\r\n")), nil)
		tr.stateMu.Lock()
		tr.exitErr = exitErr
		tr.stateMu.Unlock()

		startErr := tr.ProcessStartError()
		if startErr == nil || !strings.Contains(startErr.Error(), "permission denied") {
			t.Fatalf("ProcessStartError() = %v, want permission denied", startErr)
		}
	})
}

func TestStderrLoopLiveSubprocess8MiBStream(t *testing.T) {
	script := filepath.Join(t.TempDir(), "emit-stderr.sh")
	body := `#!/bin/sh
dd if=/dev/zero bs=4096 count=2048 2>/dev/null | tr '\0' 'Q' >&2
printf 'TAIL_MARKER_END' >&2
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var lines []string
	tr, err := StartStdio(context.Background(), Config{
		Binary:     script,
		CloseGrace: 50 * time.Millisecond,
		OnStderr: func(line string) {
			mu.Lock()
			lines = append(lines, line)
			mu.Unlock()
		},
	}, nil)
	if err != nil {
		t.Fatalf("StartStdio: %v", err)
	}
	select {
	case <-tr.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for stderr subprocess")
	}

	recent := tr.RecentStderr()
	if len(recent) != maxStderrBytes {
		t.Fatalf("RecentStderr len = %d, want %d", len(recent), maxStderrBytes)
	}
	if !strings.HasSuffix(recent, "TAIL_MARKER_END") {
		t.Fatalf("RecentStderr suffix = %q, want TAIL_MARKER_END", recent[len(recent)-32:])
	}
	if got := cap(tr.stderrTail.buf); got != maxStderrBytes {
		t.Fatalf("stderrTail backing cap = %d, want %d", got, maxStderrBytes)
	}

	mu.Lock()
	gotLines := append([]string(nil), lines...)
	mu.Unlock()
	if len(gotLines) != 1 || !strings.HasSuffix(gotLines[0], stderrTruncatedSuffix) || len(gotLines[0]) > maxStderrBytes {
		t.Fatalf("OnStderr = %d lines (first len=%d), want 1 truncated line <= %d", len(gotLines), len(gotLines[0]), maxStderrBytes)
	}
}

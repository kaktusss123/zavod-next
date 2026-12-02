package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestWriteRetriesGuardAfterFullPipe(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()

	raw, err := pollableStdin(writer)
	if err != nil {
		t.Fatal(err)
	}
	filler := bytes.Repeat([]byte{'x'}, 4096)
	filled := 0
	var fillErr error
	if err := raw.Control(func(fd uintptr) {
		for filled < DefaultMaxFrameBytes {
			n, err := unix.Write(int(fd), filler)
			if err == unix.EAGAIN && len(filler) > 1 {
				filler = filler[:1]
				continue
			}
			if err != nil {
				fillErr = err
				return
			}
			filled += n
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(fillErr, unix.EAGAIN) || filled == 0 {
		t.Fatalf("failed to fill the pipe: %d bytes, %v", filled, fillErr)
	}

	groupDone := make(chan struct{})
	close(groupDone) // This transport has no child process.
	tr := &JsonRpcStdioTransport{
		stdin:         writer,
		stdinRaw:      raw,
		maxFrameBytes: DefaultMaxFrameBytes,
		writeSem:      make(chan struct{}, 1),
		groupDone:     groupDone,
	}
	tr.writeSem <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := reader.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}

	firstAttempt := make(chan struct{})
	reportAttempt := sync.OnceFunc(func() { close(firstAttempt) })
	var revoked atomic.Bool
	type writeResult struct {
		written bool
		err     error
	}
	done := make(chan writeResult, 1)
	go func() {
		written, err := tr.writeFrame(ctx, []byte(`{"user":"revoked"}`), domain.DeliveryGuard{
			WithWriteAttempt: func(write func()) error {
				if revoked.Load() {
					return domain.ErrLaunchSuperseded
				}
				write()
				reportAttempt()
				return nil
			},
		})
		done <- writeResult{written, err}
	}()

	select {
	case <-firstAttempt:
	case <-ctx.Done():
		t.Fatal("no nonblocking attempt on the full pipe")
	}
	revoked.Store(true)

	padding := make([]byte, filled)
	if _, err := io.ReadFull(reader, padding); err != nil {
		t.Fatalf("read pipe padding: %v", err)
	}
	if !bytes.Equal(padding, bytes.Repeat([]byte{'x'}, filled)) {
		t.Fatal("write changed bytes queued before revocation")
	}
	select {
	case result := <-done:
		if result.written || !errors.Is(result.err, domain.ErrLaunchSuperseded) {
			t.Fatalf("revoked write = %+v, want zero bytes and superseded", result)
		}
	case <-ctx.Done():
		t.Fatal("writer failed to recheck authorization after pipe became writable")
	}

	control := []byte("{\"service\":true}\n")
	if written, err := tr.WriteFrame(ctx, control, nil); !written || err != nil {
		t.Fatalf("service write = %t, %v", written, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(rawBytes, control) {
		t.Fatalf("pipe after revocation = %q, %v; want only %q", rawBytes, err, control)
	}
}

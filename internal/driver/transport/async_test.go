package transport_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestCallAsyncGuardedSeparatesWriteAndResponse(t *testing.T) {
	cfg := helperConfig("echo_rpc", nil)
	tr, err := transport.Start(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tr.Close(t.Context()) }()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	checks, attempts, starts := 0, 0, 0
	authorized := false
	guard := domain.DeliveryGuard{
		BeforeWrite: func() error { checks++; return nil },
		WithWriteAttempt: func(write func()) error {
			attempts++
			authorized = true
			write()
			authorized = false
			return nil
		},
		OnWriteStart: func() {
			if !authorized {
				t.Error("write start observed outside the guard")
			}
			starts++
		},
	}
	call, written, err := tr.CallAsyncGuarded(ctx, "async", strings.Repeat("x", 128<<10), guard)
	cancel()
	if !written || err != nil || call == nil || checks != 1 || attempts < 2 || starts != 1 {
		t.Fatalf("unexpected async write: call=%v written=%v err=%v checks=%d attempts=%d starts=%d",
			call, written, err, checks, attempts, starts)
	}
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	result := call.Wait(waitCtx)
	if !result.Written || result.Err != nil || string(result.Result) != `{"echoMethod":"async"}` {
		t.Fatalf("unexpected result %+v", result)
	}

	block := domain.DeliveryGuard{
		WithWriteAttempt: func(func()) error { return domain.ErrForbidden },
		OnWriteStart:     func() { t.Error("denied write was started") },
	}
	call, written, err = tr.CallAsyncGuarded(t.Context(), "refused", nil, block)
	if written || call != nil || !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unexpected refusal: call=%v written=%v err=%v", call, written, err)
	}
}

func TestCallAsyncGuardedReturnsBeforeReplyAndUnblocksOnClose(t *testing.T) {
	cfg := helperConfig("record_stdin", map[string]string{"ZAVOD_TEST_STDIN_LOG": t.TempDir() + "/stdin.log"})
	tr, err := transport.Start(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tr.Close(t.Context()) }()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	call, written, err := tr.CallAsyncGuarded(ctx, "never-replies", nil, domain.DeliveryGuard{})
	if !written || err != nil || call == nil {
		t.Fatalf("request did not return after stdin write: written=%v err=%v", written, err)
	}
	if err := tr.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancelWait()
	res := call.Wait(waitCtx)
	if !res.Written || res.Err == nil || errors.Is(res.Err, context.DeadlineExceeded) {
		t.Fatalf("pending response was not settled by close: %+v", res)
	}
}

func waitForTestFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func TestPendingCallWaitOrObserveNormalLateExpiryAndClose(t *testing.T) {
	t.Run("NormalPathSkipsLateCallback", func(t *testing.T) {
		tr, err := transport.Start(t.Context(), helperConfig("echo_rpc", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tr.Close(t.Context()) }()

		call, written, err := tr.CallAsyncGuarded(t.Context(), "normal", nil, domain.DeliveryGuard{})
		if !written || err != nil {
			t.Fatalf("CallAsyncGuarded: written=%v err=%v", written, err)
		}
		var lateCalls atomic.Int32
		res, observing := call.WaitOrObserve(t.Context(), nil, time.Second, func(transport.CallResult) {
			lateCalls.Add(1)
		})
		if observing {
			t.Fatal("normal path reported late observation")
		}
		if !res.Written || res.Err != nil || string(res.Result) != `{"echoMethod":"normal"}` {
			t.Fatalf("unexpected normal result: %+v", res)
		}
		if got := lateCalls.Load(); got != 0 {
			t.Fatalf("normal path invoked late callback %d times", got)
		}
	})

	t.Run("LateReplyDeliveredOnceAfterCancel", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "marker")
		release := filepath.Join(dir, "release")
		tr, err := transport.Start(t.Context(), helperConfig("delayed_rpc", map[string]string{
			"ZAVOD_TEST_MARKER_FILE":  marker,
			"ZAVOD_TEST_RELEASE_FILE": release,
		}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tr.Close(t.Context()) }()

		callCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		call, written, err := tr.CallAsyncGuarded(callCtx, "delay", nil, domain.DeliveryGuard{})
		if !written || err != nil {
			t.Fatalf("CallAsyncGuarded: written=%v err=%v", written, err)
		}
		waitForTestFile(t, marker, 2*time.Second)

		lateCh := make(chan transport.CallResult, 2)
		var lateCalls atomic.Int32
		cancel()
		res, observing := call.WaitOrObserve(callCtx, nil, 2*time.Second, func(late transport.CallResult) {
			lateCalls.Add(1)
			lateCh <- late
		})
		if !observing || !res.Written || !errors.Is(res.Err, context.Canceled) {
			t.Fatalf("expected observing=true and context.Canceled after cancel, got observing=%v res=%+v", observing, res)
		}
		if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case late := <-lateCh:
			if !late.Written || late.Err != nil || string(late.Result) != `{"echoMethod":"delay"}` {
				t.Fatalf("unexpected late result: %+v", late)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for late callback")
		}
		if got := lateCalls.Load(); got != 1 {
			t.Fatalf("expected 1 late callback, got %d", got)
		}
	})

	t.Run("ExpiryRemovesPendingWithoutDuplicate", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "marker")
		release := filepath.Join(dir, "release")
		tr, err := transport.Start(t.Context(), helperConfig("delayed_rpc", map[string]string{
			"ZAVOD_TEST_MARKER_FILE":  marker,
			"ZAVOD_TEST_RELEASE_FILE": release,
		}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tr.Close(t.Context()) }()

		callCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		call, written, err := tr.CallAsyncGuarded(callCtx, "delay", nil, domain.DeliveryGuard{})
		if !written || err != nil {
			t.Fatalf("CallAsyncGuarded: written=%v err=%v", written, err)
		}
		waitForTestFile(t, marker, 2*time.Second)

		lateCh := make(chan transport.CallResult, 2)
		var lateCalls atomic.Int32
		cancel()
		res, observing := call.WaitOrObserve(callCtx, nil, 30*time.Millisecond, func(late transport.CallResult) {
			lateCalls.Add(1)
			lateCh <- late
		})
		if !observing || !res.Written || !errors.Is(res.Err, context.Canceled) {
			t.Fatalf("expected observing=true and context.Canceled, got observing=%v res=%+v", observing, res)
		}

		select {
		case late := <-lateCh:
			if !late.Written || !errors.Is(late.Err, context.DeadlineExceeded) {
				t.Fatalf("expected DeadlineExceeded on late timeout expiry, got %+v", late)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for late timeout expiry")
		}

		// Release the delayed response and issue a follow-up RPC to drain stdout
		// past the dropped response deterministically.
		if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		ping := tr.Call(t.Context(), "ping", nil, nil)
		if ping.Err != nil || string(ping.Result) != `{"echoMethod":"ping"}` {
			t.Fatalf("follow-up ping failed: %+v", ping)
		}
		if got := lateCalls.Load(); got != 1 {
			t.Fatalf("expired pending call invoked callback %d times, want 1", got)
		}
	})

	t.Run("CloseUnblocksObserverBeforeTimeout", func(t *testing.T) {
		dir := t.TempDir()
		tr, err := transport.Start(t.Context(), helperConfig("record_stdin", map[string]string{
			"ZAVOD_TEST_STDIN_LOG": filepath.Join(dir, "stdin.log"),
		}))
		if err != nil {
			t.Fatal(err)
		}

		callCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		call, written, err := tr.CallAsyncGuarded(callCtx, "never-replies", nil, domain.DeliveryGuard{})
		if !written || err != nil {
			t.Fatalf("CallAsyncGuarded: written=%v err=%v", written, err)
		}

		lateCh := make(chan transport.CallResult, 2)
		var lateCalls atomic.Int32
		cancel()
		res, observing := call.WaitOrObserve(callCtx, nil, 5*time.Second, func(late transport.CallResult) {
			lateCalls.Add(1)
			lateCh <- late
		})
		if !observing || !res.Written || !errors.Is(res.Err, context.Canceled) {
			t.Fatalf("expected observing=true and context.Canceled, got observing=%v res=%+v", observing, res)
		}

		closeCtx, closeCancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer closeCancel()
		if err := tr.Close(closeCtx); err != nil {
			t.Fatalf("Close blocked or failed: %v", err)
		}

		select {
		case late := <-lateCh:
			if !late.Written || late.Err == nil || errors.Is(late.Err, context.DeadlineExceeded) {
				t.Fatalf("expected transport close error on exit, got %+v", late)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("late observer did not exit promptly on transport close")
		}
		if got := lateCalls.Load(); got != 1 {
			t.Fatalf("expected 1 late callback on close, got %d", got)
		}
	})

	t.Run("WaitPreservesDeliveredReplyOnCancelAndExit", func(t *testing.T) {
		tr, err := transport.Start(t.Context(), helperConfig("delayed_rpc", map[string]string{
			"ZAVOD_TEST_EXIT_AFTER_REPLY": "1",
		}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tr.Close(t.Context()) }()

		call, written, err := tr.CallAsyncGuarded(t.Context(), "delay", nil, domain.DeliveryGuard{})
		if !written || err != nil {
			t.Fatalf("CallAsyncGuarded: written=%v err=%v", written, err)
		}
		// Under -race, both the helper and watchdog run the instrumented test binary
		// and exit sequentially with ~1s race-runtime teardown each.
		select {
		case <-tr.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for helper exit after reply")
		}

		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		res := call.Wait(canceledCtx)
		if !res.Written || res.Err != nil || string(res.Result) != `{"echoMethod":"delay"}` {
			t.Fatalf("expected delivered reply despite cancel and exit, got %+v", res)
		}
	})

	t.Run("LateObserverPreservesReplyWhenProcessExitsAfterReply", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "marker")
		release := filepath.Join(dir, "release")
		tr, err := transport.Start(t.Context(), helperConfig("delayed_rpc", map[string]string{
			"ZAVOD_TEST_MARKER_FILE":      marker,
			"ZAVOD_TEST_RELEASE_FILE":     release,
			"ZAVOD_TEST_EXIT_AFTER_REPLY": "1",
		}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tr.Close(t.Context()) }()

		callCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		call, written, err := tr.CallAsyncGuarded(callCtx, "delay", nil, domain.DeliveryGuard{})
		if !written || err != nil {
			t.Fatalf("CallAsyncGuarded: written=%v err=%v", written, err)
		}
		waitForTestFile(t, marker, 2*time.Second)

		lateCh := make(chan transport.CallResult, 2)
		var lateCalls atomic.Int32
		cancel()
		res, observing := call.WaitOrObserve(callCtx, nil, 2*time.Second, func(late transport.CallResult) {
			lateCalls.Add(1)
			lateCh <- late
		})
		if !observing || !res.Written || !errors.Is(res.Err, context.Canceled) {
			t.Fatalf("expected observing=true and context.Canceled, got observing=%v res=%+v", observing, res)
		}
		if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case late := <-lateCh:
			if !late.Written || late.Err != nil || string(late.Result) != `{"echoMethod":"delay"}` {
				t.Fatalf("expected proven reply before exit, got %+v", late)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for late callback")
		}
		if got := lateCalls.Load(); got != 1 {
			t.Fatalf("expected 1 late callback, got %d", got)
		}
	})

	t.Run("AfterDoneDefersTimerUntilClosed", func(t *testing.T) {
		for _, closeSignal := range []bool{false, true} {
			name := "ReplyWhileOpen"
			if closeSignal {
				name = "ExpireAfterClosed"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				marker := filepath.Join(dir, "marker")
				release := filepath.Join(dir, "release")
				tr, err := transport.Start(t.Context(), helperConfig("delayed_rpc", map[string]string{
					"ZAVOD_TEST_MARKER_FILE":  marker,
					"ZAVOD_TEST_RELEASE_FILE": release,
				}))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tr.Close(t.Context()) }()

				callCtx, cancel := context.WithCancel(t.Context())
				defer cancel()
				call, written, err := tr.CallAsyncGuarded(callCtx, "delay", nil, domain.DeliveryGuard{})
				if !written || err != nil {
					t.Fatalf("CallAsyncGuarded: written=%v err=%v", written, err)
				}
				waitForTestFile(t, marker, 2*time.Second)

				afterDone := make(chan struct{})
				lateCh := make(chan transport.CallResult, 2)
				cancel()
				res, observing := call.WaitOrObserve(callCtx, afterDone, 30*time.Millisecond, func(late transport.CallResult) {
					lateCh <- late
				})
				if !observing || !res.Written || !errors.Is(res.Err, context.Canceled) {
					t.Fatalf("expected observing=true and context.Canceled, got observing=%v res=%+v", observing, res)
				}

				// Hold longer than lateTimeout while afterDone remains open.
				select {
				case late := <-lateCh:
					t.Fatalf("observer expired while afterDone was open: %+v", late)
				case <-time.After(70 * time.Millisecond):
				}

				if !closeSignal {
					if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
						t.Fatal(err)
					}
					select {
					case late := <-lateCh:
						if !late.Written || late.Err != nil || string(late.Result) != `{"echoMethod":"delay"}` {
							t.Fatalf("unexpected late result while afterDone open: %+v", late)
						}
					case <-time.After(2 * time.Second):
						t.Fatal("timed out waiting for late reply while afterDone open")
					}
					return
				}

				close(afterDone)
				select {
				case late := <-lateCh:
					if !late.Written || !errors.Is(late.Err, context.DeadlineExceeded) {
						t.Fatalf("expected DeadlineExceeded after afterDone closed, got %+v", late)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for expiry after afterDone closed")
				}
			})
		}
	})
}

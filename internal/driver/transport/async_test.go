package transport_test

import (
	"context"
	"errors"
	"strings"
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

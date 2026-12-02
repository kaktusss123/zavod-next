package integration_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestShutdownOwnsDeletedRuntime(t *testing.T) {
	closeErr := errors.New("process group still running")
	for _, tc := range []struct {
		name        string
		stopFirst   bool
		pauseLaunch bool
		retryErr    error
	}{
		{name: "delete retries on shutdown"},
		{name: "delete during stop retries on shutdown", stopFirst: true},
		{name: "delete during launch retries on shutdown", pauseLaunch: true},
		{name: "shutdown error preserves lease until late exit", retryErr: closeErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			drv := newScriptedDriver("codex")
			leaseRecorded := make(chan struct{})
			closeStarted := make(chan struct{})
			releaseClose := make(chan struct{})
			var closeCalls atomic.Int32
			drv.onClose = func(_ *scriptedSession, ctx context.Context) error {
				if closeCalls.Add(1) == 1 {
					close(closeStarted)
					select {
					case <-releaseClose:
						return closeErr
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return tc.retryErr
			}
			st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, func(ctx context.Context, point engine.FailpointPoint, _ string) error {
				if tc.pauseLaunch && point == engine.FailpointAfterRecordLease {
					close(leaseRecorded)
					<-ctx.Done()
				}
				return nil
			})
			defer func() {
				cancel()
				_ = st.Close()
			}()
			res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: drv.Name()})
			if err != nil {
				t.Fatal(err)
			}
			id := res.Session.ID
			submitted := make(chan error, 1)
			go func() {
				_, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
					SessionID: id, CommandID: "send", Mode: domain.InputModeSend, Text: "hello",
				})
				submitted <- err
			}()
			ready := submitted
			if tc.pauseLaunch {
				ready = nil
			}
			select {
			case err := <-ready:
				if err != nil {
					t.Fatal(err)
				}
			case <-leaseRecorded:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.stopFirst {
				if err := eng.StopSession(ctx, id); err != nil {
					t.Fatal(err)
				}
				select {
				case <-closeStarted:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if err := eng.DeleteSession(ctx, id); err != nil {
				t.Fatal(err)
			}
			if _, err := eng.SubscribeSession(ctx, id, "", 0); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("SubscribeSession after Delete = %v, want not found", err)
			}
			leases, err := st.ListStaleLeases(ctx)
			if err != nil || len(leases) != 1 || leases[0].SessionID != id {
				t.Fatalf("lease during Close = %+v, %v", leases, err)
			}
			launchID := leases[0].LaunchAttemptID

			close(releaseClose)
			if err := eng.Shutdown(ctx); !errors.Is(err, tc.retryErr) {
				t.Fatalf("Shutdown = %v, want %v", err, tc.retryErr)
			}
			if tc.pauseLaunch {
				select {
				case err := <-submitted:
					if !errors.Is(err, domain.ErrLaunchSuperseded) {
						t.Fatalf("SubmitInput during Delete = %v, want launch superseded", err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if got := closeCalls.Load(); got != 2 {
				t.Fatalf("Close calls after Shutdown = %d, want 2", got)
			}
			if tc.retryErr != nil {
				if leases, err := st.ListStaleLeases(ctx); err != nil || len(leases) != 1 || leases[0].LaunchAttemptID != launchID {
					t.Fatalf("lease after unsuccessful Shutdown = %+v, %v", leases, err)
				}
				drv.latestSession(id).sink.OnProcessExit(ctx, launchID, nil)
				if err := eng.Shutdown(ctx); err != nil {
					t.Fatalf("Shutdown after late exit: %v", err)
				}
				if got := closeCalls.Load(); got != 2 {
					t.Fatalf("Close called after confirmed late exit, got %d calls", got)
				}
			}
			if leases, err := st.ListStaleLeases(ctx); err != nil || len(leases) != 0 {
				t.Fatalf("lease after confirmed exit = %+v, %v", leases, err)
			}
		})
	}
}

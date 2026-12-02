//go:build linux || darwin

package transport

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestCloseRetriesUnconfirmedGroupAndObservesLateExit(t *testing.T) {
	for _, tc := range []struct {
		name        string
		lateExit    bool
		retryResult error
	}{
		{name: "retry succeeds"},
		{name: "retry fails until group exits", lateExit: true, retryResult: syscall.EPERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := filepath.Join(t.TempDir(), "release")
			ready := make(chan struct{})
			var kills atomic.Int32
			tr, err := Start(context.Background(), Config{
				Binary: "sh",
				Args: []string{"-c", `
					trap '' TERM
					printf '%s\n' '{"method":"ready"}'
					while [ ! -e "$1" ]; do sleep 0.02; done
				`, "sh", release},
				CloseGrace: 20 * time.Millisecond,
				OnNotification: func(string, json.RawMessage) {
					close(ready)
				},
				signalGroup: func(pgid int, sig syscall.Signal) error {
					if sig == syscall.SIGKILL && (kills.Add(1) == 1 || tc.lateExit) {
						return syscall.EPERM
					}
					return signalProcessGroup(pgid, sig)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.WriteFile(release, nil, 0o600)
				select {
				case <-tr.Done():
				case <-time.After(5 * time.Second):
					t.Error("transport did not reap its group leader")
				}
			})

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal("TERM-resistant CLI did not start")
			}
			if err := tr.Close(ctx); !errors.Is(err, syscall.EPERM) {
				t.Fatalf("first Close = %v, want EPERM", err)
			}
			select {
			case <-tr.Done():
				t.Fatal("unconfirmed group allowed leader reap")
			case <-time.After(2 * closeRetryDelay):
			}
			if got := kills.Load(); got != 1 {
				t.Fatalf("attempts without another Close = %d, want 1", got)
			}
			if err := tr.Close(ctx); !errors.Is(err, tc.retryResult) {
				t.Fatalf("retry Close = %v, want %v", err, tc.retryResult)
			}
			if tc.lateExit {
				select {
				case <-tr.Done():
					t.Fatal("second signal failure allowed leader reap")
				default:
				}
				if err := os.WriteFile(release, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-tr.Done():
			case <-ctx.Done():
				t.Fatal("confirmed group exit did not reap the leader")
			}
			if err := tr.Close(ctx); err != nil {
				t.Fatalf("Close after confirmed exit = %v", err)
			}
			if got := kills.Load(); got != 2 {
				t.Fatalf("attempts after reap = %d, want 2", got)
			}
		})
	}
}

func TestSpawnCallbackFailureReturnsTransportIfGroupIsUnconfirmed(t *testing.T) {
	recordErr := errors.New("lease write failed")
	var kills atomic.Int32
	tr, err := Start(context.Background(), Config{
		Binary: "sleep",
		Args:   []string{"30"},
		OnSpawned: func(domain.RuntimeLease) error {
			return recordErr
		},
		signalGroup: func(pgid int, sig syscall.Signal) error {
			if sig == syscall.SIGKILL && kills.Add(1) == 1 {
				return syscall.EPERM
			}
			return signalProcessGroup(pgid, sig)
		},
	})
	if tr == nil || !errors.Is(err, domain.ErrCloseFailed) || !errors.Is(err, recordErr) {
		t.Fatalf("Start = %v, %v, want usable transport and wrapped callback/close failure", tr != nil, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tr.Close(ctx); err != nil {
		t.Fatalf("retry Close = %v", err)
	}
	if got := kills.Load(); got != 2 {
		t.Fatalf("SIGKILL attempts = %d, want 2", got)
	}
}

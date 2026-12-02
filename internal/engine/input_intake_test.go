package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

func TestStopSupersedesDirectInputDuringUploadResolution(t *testing.T) {
	for _, mode := range []domain.InputMode{domain.InputModeSend, domain.InputModeSteer} {
		t.Run(string(mode), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			st := newMockStore("node", "epoch")
			resolving := make(chan struct{})
			unblock := make(chan struct{})
			release := sync.OnceFunc(func() { close(unblock) })
			defer release()

			ws := &mockWorkspace{resolveHook: func(ctx context.Context, _, id string) (domain.AttachmentRef, []byte, error) {
				close(resolving)
				select {
				case <-unblock:
					return domain.AttachmentRef{ID: id, RelativePath: "uploads/file.txt", SizeBytes: 4}, []byte("file"), nil
				case <-ctx.Done():
					return domain.AttachmentRef{}, nil, ctx.Err()
				}
			}}
			launches := make(chan domain.DriverEventSink, 3)
			writes := make(chan string, 5)
			record := func(_ context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
				if err := guard.BeforeWrite(); err != nil {
					return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
				}
				writes <- input.Text
				return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
			}
			driver := &mockDriver{
				name: "codex",
				caps: domain.Capabilities{SupportsSteer: true},
				onStart: func(_ context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
					ds := newMockDriverSession(3210+int(spec.LaunchAttemptID), "native", sink)
					if err := onSpawned(domain.RuntimeLease{PID: ds.PID(), PGID: ds.PGID()}); err != nil {
						return nil, err
					}
					ds.sendHook, ds.steerHook = record, record
					launches <- sink
					return ds, nil
				},
			}
			eng, err := engine.New(engine.Config{Store: st, Workspace: ws, Drivers: map[string]domain.HarnessDriver{"codex": driver}})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Shutdown(ctx) }()
			sess := createTestSession(t, eng, "codex")
			submitSend := func(id string) {
				t.Helper()
				out, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
					SessionID: sess.ID, CommandID: id, Mode: domain.InputModeSend, Text: id,
				})
				if err != nil || out.DeliveryState != domain.DeliveryStateDelivered {
					t.Fatalf("%s send: %+v %v", id, out, err)
				}
				if got := <-writes; got != id {
					t.Fatalf("wrote %q, want %q", got, id)
				}
			}
			if mode == domain.InputModeSteer {
				submitSend("original")
				<-launches
			}

			stale := domain.SubmitInputCmd{
				SessionID: sess.ID, CommandID: "stale", Mode: mode, Text: "stale",
				Attachments: []domain.AttachmentRef{{ID: "upload"}},
			}
			result := make(chan error, 1)
			go func() {
				_, err := eng.SubmitInput(ctx, stale)
				result <- err
			}()
			select {
			case <-resolving:
			case <-ctx.Done():
				t.Fatal("input never reached upload resolution")
			}
			if err := eng.StopSession(ctx, sess.ID); err != nil {
				t.Fatal(err)
			}
			if err := eng.ResumeQueue(ctx, sess.ID); err != nil {
				t.Fatal(err)
			}
			submitSend("replacement")
			replacementSink := <-launches
			if mode == domain.InputModeSend {
				emitTurnCompleted(t, replacementSink, sess.ID)
			}
			release()

			if err := <-result; !errors.Is(err, domain.ErrLaunchSuperseded) {
				t.Errorf("stale %s returned %v, want launch superseded", mode, err)
			}
			select {
			case got := <-writes:
				t.Errorf("driver wrote stale input: %q", got)
			default:
			}
			hash, err := stale.RequestBodyHash()
			if err != nil {
				t.Fatal(err)
			}
			if replay, err := st.LookupInputReplay(ctx, stale, hash); err != nil || replay != nil {
				t.Fatalf("stale command receipt: %+v, %v", replay, err)
			}
		})
	}
}

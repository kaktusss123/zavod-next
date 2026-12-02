package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const closeFallbackTimeout = 2 * time.Second

// ensureDriverSession returns a live DriverSession for rt, launching/resuming one if needed.
// Never holds rt.mu during Store or HarnessDriver I/O.
func (e *Engine) ensureDriverSession(ctx context.Context, rt *sessionRuntime, sess domain.Session) (domain.DriverSession, int64, error) {
	for {
		if e.isShuttingDown() {
			return nil, 0, domain.ErrLaunchSuperseded
		}

		rt.mu.Lock()
		if rt.deleted {
			rt.mu.Unlock()
			return nil, 0, domain.ErrNotFound
		}
		if rt.stopping {
			rt.mu.Unlock()
			return nil, 0, domain.ErrLaunchSuperseded
		}
		if rt.driverSession != nil && !rt.launching && rt.activeLaunchID > 0 {
			ds := rt.driverSession
			launchID := rt.activeLaunchID
			rt.mu.Unlock()
			return ds, launchID, nil
		}
		if rt.launching {
			waitCh := rt.launchDone
			rt.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			}
		}

		rt.launching = true
		launchDone := make(chan struct{})
		rt.launchDone = launchDone
		rt.mu.Unlock()

		ds, launchID, err := e.launchDriverSession(ctx, rt, sess)

		rt.mu.Lock()
		rt.launching = false
		rt.launchDone = nil
		// If StopSession arrived while launching and no driver session attached, finish stopping cleanly.
		finishStop := err != nil && rt.stopping && rt.driverSession == nil && rt.activeLaunchID == 0 && !rt.deleted
		if finishStop {
			rt.stopping = false
			rt.status = domain.SessionStatusInterrupted
		}
		rt.mu.Unlock()
		close(launchDone)

		if finishStop {
			if updated, ev, uErr := e.store.UpdateSessionRuntime(context.Background(), sess.ID, domain.SessionStatusInterrupted, nil); uErr == nil {
				e.publishSessionAndShell(context.Background(), ev, &updated)
			}
		}

		return ds, launchID, err
	}
}

func (e *Engine) launchDriverSession(ctx context.Context, rt *sessionRuntime, sess domain.Session) (domain.DriverSession, int64, error) {
	drv, ok := e.drivers[sess.Harness]
	if !ok {
		return nil, 0, fmt.Errorf("%w: unknown harness %q", domain.ErrUnsupportedCapability, sess.Harness)
	}

	freshSess, err := e.store.GetSession(ctx, sess.ID)
	if err != nil {
		return nil, 0, err
	}
	if freshSess.DeletedAt != nil {
		rt.mu.Lock()
		rt.deleted = true
		rt.mu.Unlock()
		return nil, 0, domain.ErrNotFound
	}

	projects, err := e.store.ListProjects(ctx, sess.ID)
	if err != nil {
		return nil, 0, err
	}

	res, err := e.store.ReserveLaunch(ctx, sess.ID)
	if err != nil {
		return nil, 0, err
	}

	rt.mu.Lock()
	if rt.deleted || rt.stopping {
		rt.mu.Unlock()
		return nil, 0, domain.ErrLaunchSuperseded
	}
	rt.activeLaunchID = res.LaunchAttemptID
	rt.mu.Unlock()

	if err := e.hitFailpoint(ctx, FailpointAfterReserveLaunch, sess.ID); err != nil {
		return nil, 0, err
	}

	spec := domain.LaunchSpec{
		SessionID:       freshSess.ID,
		LaunchAttemptID: res.LaunchAttemptID,
		Harness:         freshSess.Harness,
		NativeSessionID: freshSess.NativeSessionID,
		WorkspaceDir:    freshSess.WorkspaceDir,
		ModelID:         freshSess.ModelID,
		ThinkingLevel:   freshSess.ThinkingLevel,
		PermissionMode:  freshSess.PermissionMode,
		Projects:        projects,
	}

	sink := newDriverSink(e, rt, res.LaunchAttemptID)

	onSpawned := func(lease domain.RuntimeLease) error {
		lease.SessionID = res.SessionID
		lease.LaunchAttemptID = res.LaunchAttemptID

		rt.mu.Lock()
		supersededBefore := rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID
		rt.mu.Unlock()
		if supersededBefore {
			return domain.ErrLaunchSuperseded
		}

		stillValid, recErr := e.store.RecordRuntimeLease(ctx, res, lease)
		if recErr != nil {
			return recErr
		}
		if !stillValid {
			return domain.ErrLaunchSuperseded
		}

		rt.mu.Lock()
		supersededAfter := rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID
		rt.mu.Unlock()
		if supersededAfter {
			_ = e.store.ClearRuntimeLease(context.Background(), res.SessionID, res.LaunchAttemptID)
			return domain.ErrLaunchSuperseded
		}

		return e.hitFailpoint(ctx, FailpointAfterRecordLease, sess.ID)
	}

	ds, err := drv.Start(ctx, spec, onSpawned, sink)
	if err != nil {
		if ds != nil {
			_ = ds.Close(context.Background())
		}
		_ = e.store.ClearRuntimeLease(context.Background(), res.SessionID, res.LaunchAttemptID)
		return nil, 0, err
	}

	rt.mu.Lock()
	if rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID {
		rt.mu.Unlock()
		_ = ds.Close(context.Background())
		_ = e.store.ClearRuntimeLease(context.Background(), res.SessionID, res.LaunchAttemptID)
		return nil, 0, domain.ErrLaunchSuperseded
	}
	rt.driverSession = ds
	rt.sandboxRestartRequired = false
	rt.mu.Unlock()

	if nativeID := ds.NativeSessionID(); nativeID != "" && nativeID != freshSess.NativeSessionID {
		if updated, ev, uErr := e.store.UpdateSessionRuntime(ctx, freshSess.ID, freshSess.Status, &nativeID); uErr == nil {
			e.publishSessionAndShell(ctx, ev, &updated)
		}
	}

	return ds, res.LaunchAttemptID, nil
}

// StopSession immediately pauses the queue, revokes activeLaunchID in SQLite and memory,
// publishes the committed event, and asynchronously interrupts/closes the driver process
// without ever blocking on an in-flight SendInput.
func (e *Engine) StopSession(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	ev, err := e.store.RevokeLaunchAndPause(ctx, sessionID)
	if err != nil {
		return err
	}

	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	oldLaunchID := rt.activeLaunchID
	ds := rt.driverSession
	wasLaunching := rt.launching

	rt.initialized = true
	rt.activeLaunchID = 0
	rt.driverSession = nil
	rt.sandboxRestartRequired = false
	rt.queuePaused = true
	rt.turnActive = false
	if ds != nil || wasLaunching {
		rt.stopping = true
		rt.status = domain.SessionStatusStopping
	} else {
		rt.stopping = false
		rt.status = domain.SessionStatusInterrupted
	}
	rt.mu.Unlock()

	e.publishSessionAndShell(ctx, ev, nil)

	if ds != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.stopDriverAsync(sessionID, rt, ds, oldLaunchID)
		}()
	}

	return nil
}

func (e *Engine) stopDriverAsync(sessionID string, rt *sessionRuntime, ds domain.DriverSession, oldLaunchID int64) {
	stopCtx, cancelStop := context.WithTimeout(e.baseCtx, e.cfg.StopGraceTimeout)
	_ = ds.StopTurn(stopCtx)
	cancelStop()

	closeCtx, cancelClose := context.WithTimeout(e.baseCtx, closeFallbackTimeout)
	_ = ds.Close(closeCtx)
	cancelClose()

	if oldLaunchID > 0 {
		_ = e.store.ClearRuntimeLease(context.Background(), sessionID, oldLaunchID)
	}

	rt.mu.Lock()
	stillStopping := rt.stopping && !rt.deleted && rt.activeLaunchID == 0
	shouldDispatch := false
	if stillStopping {
		rt.stopping = false
		rt.status = domain.SessionStatusInterrupted
		shouldDispatch = !rt.queuePaused
	}
	rt.mu.Unlock()

	if stillStopping && !e.isShuttingDown() {
		if updated, ev, err := e.store.UpdateSessionRuntime(context.Background(), sessionID, domain.SessionStatusInterrupted, nil); err == nil {
			e.publishSessionAndShell(context.Background(), ev, &updated)
		}
		if shouldDispatch {
			e.triggerQueueDispatch(sessionID)
		}
	}
}

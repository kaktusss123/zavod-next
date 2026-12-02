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
		if rt.stopDone != nil {
			waitCh := rt.stopDone
			rt.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			}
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
			finCtx, cancelFin := newFinalizationContext()
			_, _, _ = e.updateSessionRuntimeAndPublish(finCtx, sess.ID, domain.SessionStatusInterrupted, nil)
			cancelFin()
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
			return domain.ErrLaunchSuperseded
		}

		return e.hitFailpoint(ctx, FailpointAfterRecordLease, sess.ID)
	}

	ds, err := drv.Start(ctx, spec, onSpawned, sink)
	if err != nil {
		var closeErr error
		if ds != nil {
			closeCtx, cancelClose := context.WithTimeout(context.Background(), closeFallbackTimeout)
			closeErr = ds.Close(closeCtx)
			cancelClose()
		}
		if closeErr == nil {
			finCtx, cancelFin := newFinalizationContext()
			_ = e.store.ClearRuntimeLease(finCtx, res.SessionID, res.LaunchAttemptID)
			cancelFin()
		}
		return nil, 0, err
	}

	rt.mu.Lock()
	if rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID {
		rt.mu.Unlock()
		closeCtx, cancelClose := context.WithTimeout(context.Background(), closeFallbackTimeout)
		closeErr := ds.Close(closeCtx)
		cancelClose()
		if closeErr == nil {
			finCtx, cancelFin := newFinalizationContext()
			_ = e.store.ClearRuntimeLease(finCtx, res.SessionID, res.LaunchAttemptID)
			cancelFin()
		}
		return nil, 0, domain.ErrLaunchSuperseded
	}
	rt.driverSession = ds
	rt.sandboxRestartRequired = false
	rt.mu.Unlock()

	if nativeID := ds.NativeSessionID(); nativeID != "" && nativeID != freshSess.NativeSessionID {
		_, _, _ = e.updateSessionRuntimeAndPublish(ctx, freshSess.ID, freshSess.Status, &nativeID)
	}

	return ds, res.LaunchAttemptID, nil
}

func nonBlockingStopStatus(prev domain.SessionStatus) domain.SessionStatus {
	switch prev {
	case domain.SessionStatusIdle, domain.SessionStatusInterrupted, domain.SessionStatusError:
		return prev
	default:
		return domain.SessionStatusInterrupted
	}
}

// StopSession immediately pauses the queue, revokes activeLaunchID in SQLite and memory,
// publishes the committed event, and asynchronously interrupts/closes the driver process
// without ever blocking on an in-flight SendInput.
func (e *Engine) StopSession(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	prevSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}

	e.commitPublishMu.Lock()
	ev, err := e.store.RevokeLaunchAndPause(ctx, sessionID)
	if err != nil {
		e.commitPublishMu.Unlock()
		return err
	}

	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	rt.syncFromStoreLocked(prevSess)
	oldLaunchID := rt.activeLaunchID
	ds := rt.driverSession
	wasLaunching := rt.launching
	existingStopDone := rt.stopDone

	rt.initialized = true
	rt.activeLaunchID = 0
	rt.driverSession = nil
	rt.sandboxRestartRequired = false
	rt.queuePaused = true
	rt.turnActive = false
	rt.stopGen++

	var stopDone chan struct{}
	var finalizeStatus domain.SessionStatus
	switch {
	case ds != nil:
		stopDone = make(chan struct{})
		rt.stopDone = stopDone
		rt.stopping = true
		rt.status = domain.SessionStatusStopping
	case wasLaunching || existingStopDone != nil:
		rt.stopping = true
		rt.status = domain.SessionStatusStopping
	default:
		rt.stopping = false
		finalizeStatus = nonBlockingStopStatus(prevSess.Status)
		rt.status = finalizeStatus
	}
	rt.mu.Unlock()

	finCtx, cancelFin := newFinalizationContext()
	e.publishSessionAndShell(finCtx, ev, nil)
	if finalizeStatus != "" {
		if curSess, gErr := e.store.GetSession(finCtx, sessionID); gErr == nil && curSess.Status != finalizeStatus {
			if updated, finEv, uErr := e.store.UpdateSessionRuntime(finCtx, sessionID, finalizeStatus, nil); uErr == nil {
				e.publishSessionAndShell(finCtx, finEv, &updated)
			}
		}
	}
	cancelFin()
	e.commitPublishMu.Unlock()

	if ds != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.stopDriverAsync(sessionID, rt, ds, oldLaunchID, stopDone)
		}()
	}

	return nil
}

func (e *Engine) stopDriverAsync(sessionID string, rt *sessionRuntime, ds domain.DriverSession, oldLaunchID int64, stopDone chan struct{}) {
	stopCtx, cancelStop := context.WithTimeout(e.baseCtx, e.cfg.StopGraceTimeout)
	_ = ds.StopTurn(stopCtx)
	cancelStop()

	closeCtx, cancelClose := context.WithTimeout(context.Background(), closeFallbackTimeout)
	closeErr := ds.Close(closeCtx)
	cancelClose()

	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	if closeErr == nil {
		if oldLaunchID > 0 {
			_ = e.store.ClearRuntimeLease(finCtx, sessionID, oldLaunchID)
		}
	} else {
		e.cfg.Logger.Warn("driver close failed; keeping runtime lease for recovery",
			"sessionId", sessionID, "launchId", oldLaunchID, "err", closeErr)
	}

	var shouldDispatch bool
	for {
		rt.mu.Lock()
		gen := rt.stopGen
		stillStopping := rt.stopping && !rt.deleted && rt.activeLaunchID == 0
		rt.mu.Unlock()

		if stillStopping && !e.isShuttingDown() {
			_, _, _ = e.updateSessionRuntimeAndPublish(finCtx, sessionID, domain.SessionStatusInterrupted, nil)
		}

		rt.mu.Lock()
		if stillStopping && !rt.deleted && rt.activeLaunchID == 0 && rt.stopGen != gen && !e.isShuttingDown() {
			rt.mu.Unlock()
			continue
		}
		if rt.stopDone == stopDone {
			rt.stopDone = nil
		}
		if rt.stopping && !rt.deleted && rt.activeLaunchID == 0 {
			rt.stopping = false
			rt.status = domain.SessionStatusInterrupted
			shouldDispatch = !rt.queuePaused
		}
		rt.mu.Unlock()
		break
	}

	close(stopDone)

	if shouldDispatch && !e.isShuttingDown() {
		e.triggerQueueDispatch(sessionID)
	}
}

package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const closeFallbackTimeout = 2 * time.Second

// ensureDriverSession returns a live DriverSession for rt, launching/resuming one if needed.
// Never holds rt.mu during Store or HarnessDriver I/O.
func (e *Engine) ensureDriverSession(ctx context.Context, rt *sessionRuntime, sess domain.Session, stopGen uint64, preWriteAttemptID string) (domain.DriverSession, int64, error) {
	for {
		if e.isShuttingDown() {
			return nil, 0, domain.ErrLaunchSuperseded
		}

		rt.mu.Lock()
		if rt.deleted {
			rt.mu.Unlock()
			return nil, 0, domain.ErrNotFound
		}
		if rt.stopGen != stopGen {
			rt.mu.Unlock()
			return nil, 0, domain.ErrLaunchSuperseded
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
		if rt.unconfirmedExit {
			unconfirmedLaunchID := rt.unconfirmedLaunchID
			rt.mu.Unlock()
			return nil, 0, fmt.Errorf("%w: previous process exit unconfirmed (launch=%d)", domain.ErrConflict, unconfirmedLaunchID)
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

		if !e.admitWorker() {
			rt.mu.Unlock()
			return nil, 0, domain.ErrLaunchSuperseded
		}
		defer e.wg.Done()
		rt.launching = true
		launchDone := make(chan struct{})
		rt.launchDone = launchDone
		rt.mu.Unlock()

		launchCtx, cancelLaunch := context.WithCancel(ctx)
		stopCancel := context.AfterFunc(e.baseCtx, cancelLaunch)
		ds, launchID, err := e.launchDriverSession(launchCtx, rt, sess, stopGen, preWriteAttemptID)
		stopCancel()
		cancelLaunch()

		e.commitPublishMu.Lock()
		rt.mu.Lock()
		rt.launching = false
		rt.launchDone = nil
		// If StopSession arrived while launching and no driver session attached, finish stopping cleanly,
		// unless launch failed with an unconfirmed exit (which owns Error status and blocks new launches).
		finishStop := err != nil && rt.stopping && rt.driverSession == nil && rt.activeLaunchID == 0 && !rt.deleted && !rt.unconfirmedExit
		shouldDispatch := finishStop && !rt.queuePaused
		if finishStop {
			rt.stopping = false
			rt.status = domain.SessionStatusInterrupted
		} else if err != nil && rt.unconfirmedExit {
			rt.stopping = false
		}
		rt.mu.Unlock()
		close(launchDone)

		if finishStop {
			finCtx, cancelFin := newFinalizationContext()
			_, _, _ = e.updateSessionRuntimeLocked(finCtx, sess.ID, domain.SessionStatusInterrupted)
			cancelFin()
		}

		e.forgetDeletedRuntime(rt)
		e.commitPublishMu.Unlock()
		if shouldDispatch {
			e.triggerQueueDispatch(sess.ID)
		}
		return ds, launchID, err
	}
}

func (e *Engine) launchDriverSession(ctx context.Context, rt *sessionRuntime, sess domain.Session, stopGen uint64, preWriteAttemptID string) (domain.DriverSession, int64, error) {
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

	var allowMissingNativeSession bool
	if freshSess.NativeSessionID != "" {
		allowMissingNativeSession, err = e.store.CanReplaceMissingNativeSession(ctx, sess.ID, preWriteAttemptID)
		if err != nil {
			return nil, 0, err
		}
	}

	e.commitPublishMu.Lock()
	rt.mu.Lock()
	superseded := rt.deleted || rt.stopping || rt.stopGen != stopGen || e.isShuttingDown()
	rt.mu.Unlock()
	if superseded {
		e.commitPublishMu.Unlock()
		return nil, 0, domain.ErrLaunchSuperseded
	}

	// Attach and Detach share this lock. The roots and the new generation
	// become visible together, so later mutations mark this launch stale.
	projects, err := e.store.ListProjects(ctx, sess.ID)
	if err != nil {
		e.commitPublishMu.Unlock()
		return nil, 0, err
	}
	res, err := e.store.ReserveLaunch(ctx, sess.ID)
	if err != nil {
		e.commitPublishMu.Unlock()
		return nil, 0, err
	}
	rt.mu.Lock()
	rt.activeLaunchID = res.LaunchAttemptID
	rt.mu.Unlock()
	e.commitPublishMu.Unlock()

	if err := e.hitFailpoint(ctx, FailpointAfterReserveLaunch, sess.ID); err != nil {
		e.cleanupFailedLaunch(rt, res.LaunchAttemptID, nil, err)
		return nil, 0, err
	}

	spec := domain.LaunchSpec{
		SessionID:                 freshSess.ID,
		LaunchAttemptID:           res.LaunchAttemptID,
		Harness:                   freshSess.Harness,
		NativeSessionID:           freshSess.NativeSessionID,
		AllowMissingNativeSession: allowMissingNativeSession,
		WorkspaceDir:              freshSess.WorkspaceDir,
		ModelID:                   freshSess.ModelID,
		ThinkingLevel:             freshSess.ThinkingLevel,
		PermissionMode:            freshSess.PermissionMode,
		Projects:                  projects,
	}

	sink := newDriverSink(e, rt, res.LaunchAttemptID)

	onSpawned := func(lease domain.RuntimeLease) error {
		lease.SessionID = res.SessionID
		lease.LaunchAttemptID = res.LaunchAttemptID

		rt.mu.Lock()
		supersededBefore := rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID || e.isShuttingDown()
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
		supersededAfter := rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID || e.isShuttingDown()
		rt.mu.Unlock()
		if supersededAfter {
			return domain.ErrLaunchSuperseded
		}

		return e.hitFailpoint(ctx, FailpointAfterRecordLease, sess.ID)
	}

	ds, err := drv.Start(ctx, spec, onSpawned, sink)
	if err != nil {
		e.cleanupFailedLaunch(rt, res.LaunchAttemptID, ds, err)
		return nil, 0, err
	}

	nativeID := ds.NativeSessionID()
	e.commitPublishMu.Lock()
	rt.mu.Lock()
	superseded = rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID || e.isShuttingDown()
	status := rt.status
	rt.mu.Unlock()
	if superseded {
		err = domain.ErrLaunchSuperseded
	} else if nativeID != "" && nativeID != freshSess.NativeSessionID {
		// Commit the native ID before any turn can write to the new process.
		var updated domain.Session
		var event domain.StreamEvent
		updated, event, err = e.store.RecordOpenedNativeSession(ctx, sess.ID, status, nativeID)
		if err == nil {
			e.publishSessionAndShell(ctx, event, &updated)
		}
	}
	if err == nil {
		rt.mu.Lock()
		rt.driverSession = ds
		rt.mu.Unlock()
	}
	e.commitPublishMu.Unlock()
	if err != nil {
		e.cleanupFailedLaunch(rt, res.LaunchAttemptID, ds, err)
		return nil, 0, err
	}
	return ds, res.LaunchAttemptID, nil
}

func (e *Engine) cleanupFailedLaunch(rt *sessionRuntime, launchID int64, ds domain.DriverSession, launchErr error) {
	var closeErr error
	switch {
	case errors.Is(launchErr, domain.ErrCloseFailed):
		closeErr = launchErr
	case ds != nil:
		ctx, cancel := context.WithTimeout(context.Background(), closeFallbackTimeout)
		closeErr = ds.Close(ctx)
		cancel()
	}
	if closeErr != nil {
		e.markUnconfirmedExit(rt, launchID, ds, closeErr)
		return
	}

	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.mu.Lock()
	req := domain.RuntimeFinalization{
		SessionID: rt.sessionID, DialogIDs: rt.dialogIDsLocked(launchID), ConfirmedLaunch: launchID,
	}
	if !rt.deleted {
		if rt.status == domain.SessionStatusWaitingInput {
			req.Status = domain.SessionStatusInterrupted
		} else if rt.sandboxRestartRequired {
			req.Status = rt.status
		}
	}
	rt.mu.Unlock()
	if err := e.finalizeRuntimeLocked(finCtx, req); err != nil {
		return
	}
	rt.mu.Lock()
	if rt.activeLaunchID == launchID {
		rt.activeLaunchID = 0
	}
	rt.clearDialogsLocked(launchID)
	rt.sandboxRestartRequired = false
	if req.Status != "" {
		rt.status = req.Status
	}
	rt.mu.Unlock()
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
	_, _, err := e.retireSessionProcess(ctx, sessionID, false)
	return err
}

func (e *Engine) retireSessionProcess(ctx context.Context, sessionID string, restart bool) (*sessionRuntime, uint64, error) {
	if sessionID == "" {
		return nil, 0, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if e.isShuttingDown() {
		return nil, 0, domain.ErrLaunchSuperseded
	}
	prevSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, 0, err
	}

	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	rt.syncFromStoreLocked(prevSess)
	// Close the write guard before writing the revocation to SQLite.
	if restart && rt.restarting {
		rt.mu.Unlock()
		return nil, 0, fmt.Errorf("%w: session restart in progress", domain.ErrConflict)
	}
	wasStopping, wasRestarting := rt.stopping, rt.restarting
	rt.stopping = true
	rt.restarting = restart
	rt.stopGen++
	stopGen := rt.stopGen
	revokedLaunchID := rt.activeLaunchID
	dialogIDs := rt.dialogIDsLocked(revokedLaunchID)
	rt.mu.Unlock()

	events, err := e.store.RevokeLaunch(ctx, sessionID, dialogIDs, !restart)
	if err != nil {
		rt.mu.Lock()
		rt.stopping = wasStopping
		rt.restarting = wasRestarting
		rt.stopGen--
		rt.mu.Unlock()
		return nil, 0, err
	}

	rt.mu.Lock()
	oldLaunchID := rt.activeLaunchID
	ds := rt.driverSession
	wasLaunching := rt.launching
	existingStopDone := rt.stopDone
	if ds == nil && rt.unconfirmedExit && rt.unconfirmedDS != nil {
		ds = rt.unconfirmedDS
		oldLaunchID = rt.unconfirmedLaunchID
		rt.unconfirmedDS = nil
	}

	rt.initialized = true
	rt.activeLaunchID = 0
	rt.driverSession = nil
	rt.clearDialogsLocked(revokedLaunchID)
	rt.queuePaused = rt.queuePaused || !restart
	if ds != nil {
		rt.rememberClosingTurnLocked(oldLaunchID)
	}
	rt.turnActive = false
	rt.turnID = ""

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
	case rt.unconfirmedExit:
		rt.stopping = false
		finalizeStatus = domain.SessionStatusError
		rt.status = finalizeStatus
	default:
		rt.stopping = false
		finalizeStatus = nonBlockingStopStatus(prevSess.Status)
		rt.status = finalizeStatus
	}
	rt.mu.Unlock()

	finCtx, cancelFin := newFinalizationContext()
	for _, ev := range events {
		e.publishSessionAndShell(finCtx, ev, nil)
	}
	if finalizeStatus != "" {
		if curSess, gErr := e.store.GetSession(finCtx, sessionID); gErr == nil && curSess.Status != finalizeStatus {
			if updated, finEv, uErr := e.store.UpdateSessionRuntime(finCtx, sessionID, finalizeStatus, nil); uErr == nil {
				e.publishSessionAndShell(finCtx, finEv, &updated)
			}
		}
	}
	cancelFin()
	if ds != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.stopDriverAsync(sessionID, rt, ds, oldLaunchID, stopDone)
		}()
	}

	return rt, stopGen, nil
}

func (e *Engine) markUnconfirmedExit(rt *sessionRuntime, launchID int64, ds domain.DriverSession, closeErr error) {
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.mu.Lock()
	if rt.activeLaunchID == launchID {
		rt.activeLaunchID = 0
	}
	if rt.exitedLaunchID == launchID {
		rt.mu.Unlock()
		_ = e.store.ClearRuntimeLease(finCtx, rt.sessionID, launchID)
		return
	}
	rt.unconfirmedExit = true
	rt.unconfirmedLaunchID = launchID
	rt.unconfirmedDS = ds
	rt.stopping = false
	req := domain.RuntimeFinalization{
		SessionID: rt.sessionID, DialogIDs: rt.dialogIDsLocked(launchID),
	}
	if !rt.deleted && !e.isShuttingDown() {
		req.Status = domain.SessionStatusError
	}
	rt.mu.Unlock()

	e.cfg.Logger.Warn("driver close failed after launch error; keeping runtime lease until exit",
		"sessionId", rt.sessionID, "launchId", launchID, "err", closeErr)
	if err := e.finalizeRuntimeLocked(finCtx, req); err == nil {
		rt.mu.Lock()
		rt.clearDialogsLocked(launchID)
		if req.Status != "" {
			rt.status = req.Status
		}
		rt.mu.Unlock()
	}
}

func (e *Engine) stopDriverAsync(sessionID string, rt *sessionRuntime, ds domain.DriverSession, oldLaunchID int64, stopDone chan struct{}) {
	stopCtx, cancelStop := context.WithTimeout(e.baseCtx, e.cfg.StopGraceTimeout)
	stopTurnDone := make(chan struct{})
	go func() {
		defer close(stopTurnDone)
		_ = ds.StopTurn(stopCtx)
	}()
	select {
	case <-stopTurnDone:
	case <-stopCtx.Done():
	}
	cancelStop()

	closeCtx, cancelClose := context.WithTimeout(context.Background(), closeFallbackTimeout)
	closeErr := ds.Close(closeCtx)
	cancelClose()

	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	e.commitPublishMu.Lock()
	rt.mu.Lock()
	exitUnconfirmed := closeErr != nil && rt.exitedLaunchID != oldLaunchID
	var nextStatus domain.SessionStatus
	var shouldDispatch bool
	if exitUnconfirmed {
		e.cfg.Logger.Warn("driver close failed; keeping runtime lease until exit",
			"sessionId", sessionID, "launchId", oldLaunchID, "err", closeErr)
		rt.unconfirmedExit = true
		rt.unconfirmedLaunchID = oldLaunchID
		rt.unconfirmedDS = ds
		if !rt.deleted && rt.activeLaunchID == 0 {
			nextStatus = domain.SessionStatusError
		}
	} else {
		if rt.unconfirmedLaunchID == oldLaunchID {
			rt.unconfirmedExit = false
			rt.unconfirmedLaunchID = 0
			rt.unconfirmedDS = nil
		}
		if rt.stopping && !rt.deleted && rt.activeLaunchID == 0 {
			nextStatus = domain.SessionStatusInterrupted
			shouldDispatch = !rt.queuePaused
		}
	}
	// Keep the stop barrier installed until the retiring generation is settled.
	req := rt.closingFinalizationLocked(oldLaunchID, nextStatus, !exitUnconfirmed)
	rt.mu.Unlock()

	finErr := e.finalizeRuntimeLocked(finCtx, req)
	rt.mu.Lock()
	if finErr == nil {
		rt.clearClosingLocked(oldLaunchID, req)
	} else {
		// Keep the generation isolated if SQLite still holds its lease or pending state.
		rt.unconfirmedExit = true
		rt.unconfirmedLaunchID = oldLaunchID
		rt.unconfirmedDS = ds
	}
	rt.stopping = false
	if rt.stopDone == stopDone {
		rt.stopDone = nil
	}
	rt.mu.Unlock()
	e.forgetDeletedRuntime(rt)
	close(stopDone)
	e.commitPublishMu.Unlock()

	if finErr == nil && shouldDispatch {
		e.triggerQueueDispatch(sessionID)
	}
}

func (rt *sessionRuntime) rememberClosingTurnLocked(launchID int64) {
	rt.closingLaunchID = launchID
	if rt.turnActive && rt.turnID == rt.recordedTurnID {
		rt.closingTurnID = rt.turnID
	}
}

func (rt *sessionRuntime) closingFinalizationLocked(launchID int64, status domain.SessionStatus, confirmed bool) domain.RuntimeFinalization {
	req := domain.RuntimeFinalization{
		SessionID: rt.sessionID,
		DialogIDs: rt.dialogIDsLocked(launchID),
		Status:    status,
	}
	if confirmed {
		req.ConfirmedLaunch = launchID
		if !rt.deleted && rt.closingLaunchID == launchID {
			req.Terminal = runtimeTerminal(rt.closingTurnID, status, nil)
		}
	}
	return req
}

func (rt *sessionRuntime) clearClosingLocked(launchID int64, req domain.RuntimeFinalization) {
	rt.clearDialogsLocked(launchID)
	if req.ConfirmedLaunch != 0 {
		if rt.closingLaunchID == launchID {
			rt.closingLaunchID = 0
			rt.closingTurnID = ""
		}
		rt.sandboxRestartRequired = false
	}
	if req.Status != "" {
		rt.status = req.Status
	}
}

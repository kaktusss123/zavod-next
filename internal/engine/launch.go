package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const closeFallbackTimeout = 2 * time.Second

// ensureDriverSession returns a live DriverSession for rt, launching/resuming one if needed.
// Never holds rt.mu during Store or HarnessDriver I/O.
func (e *Engine) ensureDriverSession(ctx context.Context, rt *sessionRuntime, sess domain.Session, stopGen uint64, preWriteAttemptID string) (domain.DriverSession, int64, error) {
	for {
		if e.isAdmissionClosed() {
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
			if driverNeedsRestart(rt.driverSession) {
				rt.mu.Unlock()
				return nil, 0, errProcessRestartRequired()
			}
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
		rt.lockWriteState()
		rt.deleted = true
		rt.unlockWriteState()
		return nil, 0, domain.ErrNotFound
	}

	// Inbox sessions are created in the same transaction as their first
	// message. Their directory is materialized on the first launch.
	if freshSess.Background || freshSess.Analysis != nil && freshSess.Analysis.Fresh {
		dir, err := e.workspace.EnsureSessionDir(freshSess.ID)
		if err != nil || dir != freshSess.WorkspaceDir {
			return nil, 0, domain.ErrForbidden
		}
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
	superseded := rt.deleted || rt.stopping || rt.stopGen != stopGen || e.isAdmissionClosed()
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
	rt.lockWriteState()
	rt.activeLaunchID = res.LaunchAttemptID
	rt.unlockWriteState()
	e.commitPublishMu.Unlock()

	if err := e.hitFailpoint(ctx, FailpointAfterReserveLaunch, sess.ID); err != nil {
		e.cleanupFailedLaunch(rt, res.LaunchAttemptID, nil, err)
		return nil, 0, err
	}

	// Retry the advisory files before the CLI can read them. The reserved
	// launch continues to use the project roots read above.
	e.syncAgentManifest(sess.ID)

	spec := domain.LaunchSpec{
		Analysis:                  freshSess.Analysis,
		SessionID:                 freshSess.ID,
		LaunchAttemptID:           res.LaunchAttemptID,
		Harness:                   freshSess.Harness,
		NativeSessionID:           freshSess.NativeSessionID,
		AllowMissingNativeSession: allowMissingNativeSession,
		WorkspaceDir:              freshSess.WorkspaceDir,
		ModelID:                   freshSess.ModelID,
		ThinkingLevel:             freshSess.ThinkingLevel,
		ServiceTier:               freshSess.ServiceTier,
		PermissionMode:            freshSess.PermissionMode,
		Projects:                  projects,
	}

	sink := newDriverSink(e, rt, res.LaunchAttemptID)

	onSpawned := func(lease domain.RuntimeLease) error {
		lease.SessionID = res.SessionID
		lease.LaunchAttemptID = res.LaunchAttemptID

		rt.mu.Lock()
		supersededBefore := rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID || e.isAdmissionClosed()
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
		supersededAfter := rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID || e.isAdmissionClosed()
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
	superseded = rt.deleted || rt.stopping || rt.activeLaunchID != res.LaunchAttemptID || e.isAdmissionClosed()
	status := rt.status
	rt.mu.Unlock()
	if superseded {
		err = domain.ErrLaunchSuperseded
	} else if nativeID != "" && nativeID != freshSess.NativeSessionID {
		// Commit the native ID before any turn can write to the new process.
		var event domain.StreamEvent
		_, event, err = e.store.RecordOpenedNativeSession(ctx, sess.ID, status, nativeID)
		if err == nil {
			e.publishSessionAndShell(event)
		}
	}
	if err == nil {
		rt.mu.Lock()
		rt.driverSession = ds
		rt.idleSince = time.Now()
		rt.archiveRelease = freshSess.ArchivedAt != nil
		rt.mu.Unlock()
	}
	e.commitPublishMu.Unlock()
	if err != nil {
		e.cleanupFailedLaunch(rt, res.LaunchAttemptID, ds, err)
		return nil, 0, err
	}
	if _, ok := ds.(domain.LivePermissionModeSession); ok {
		if latest, gErr := e.store.GetSession(ctx, sess.ID); gErr == nil {
			if nextMode := strings.TrimSpace(latest.PermissionMode); nextMode != "" && nextMode != strings.TrimSpace(spec.PermissionMode) {
				e.syncLivePermissionMode(ctx, rt, ds)
			}
		}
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
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.lockWriteState()
	confirmed := closeErr == nil || rt.exitedLaunchID == launchID
	req := rt.closingFinalizationLocked(launchID, "", confirmed)
	if !confirmed {
		if rt.activeLaunchID == launchID {
			rt.activeLaunchID = 0
		}
		rt.unconfirmedExit = true
		rt.unconfirmedLaunchID = launchID
		rt.unconfirmedDS = ds
		rt.stopping = false
		if !rt.deleted && !e.isShuttingDown() {
			req.Status = domain.SessionStatusError
		}
	} else if !rt.deleted {
		if rt.status == domain.SessionStatusWaitingInput {
			req.Status = domain.SessionStatusInterrupted
		} else if rt.sandboxRestartRequired {
			req.Status = rt.status
		}
	}
	rt.unlockWriteState()
	if !confirmed {
		e.cfg.Logger.Warn("driver close failed after launch error; keeping runtime lease until exit",
			"sessionId", rt.sessionID, "launchId", launchID, "err", closeErr)
	}
	if err := e.finalizeRuntimeLocked(finCtx, req); err != nil {
		return
	}
	rt.lockWriteState()
	if rt.activeLaunchID == launchID {
		rt.activeLaunchID = 0
	}
	rt.clearClosingLocked(launchID, req)
	rt.unlockWriteState()
}

func nonBlockingStopStatus(prev domain.SessionStatus) domain.SessionStatus {
	switch prev {
	case domain.SessionStatusIdle, domain.SessionStatusInterrupted, domain.SessionStatusError:
		return prev
	default:
		return domain.SessionStatusInterrupted
	}
}

type sessionSubagentInterrupter interface {
	InterruptSessionRunningSubagents(ctx context.Context, sessionID string) ([]domain.StreamEvent, error)
}

func (e *Engine) interruptOrphanedSubagentsLocked(ctx context.Context, sessionID string) {
	interrupter, ok := e.store.(sessionSubagentInterrupter)
	if !ok {
		return
	}
	if subEvs, err := interrupter.InterruptSessionRunningSubagents(ctx, sessionID); err == nil && len(subEvs) > 0 {
		e.publishSessionAndShell(subEvs...)
	}
}

// StopSession pauses the queue and revokes the active launch before returning.
// Revocation synchronizes with individual nonblocking writes. Interrupting and
// closing the driver process happens asynchronously.
func (e *Engine) StopSession(ctx context.Context, sessionID string) error {
	_, _, _, err := e.retireSessionProcess(ctx, sessionID, false, nil)
	return err
}

func (e *Engine) retireSessionProcess(ctx context.Context, sessionID string, restart bool, intake *domain.IntakeIdentity) (*sessionRuntime, uint64, bool, error) {
	rt, stopGen, resumeCandidate, err := e.retireSessionProcessByID(ctx, sessionID, restart, intake)
	if err != nil {
		return nil, 0, false, err
	}
	if !restart {
		e.invokeOnSessionStop(sessionID)
	}
	return rt, stopGen, resumeCandidate, nil
}

func (e *Engine) retireSessionProcessByID(ctx context.Context, sessionID string, restart bool, intake *domain.IntakeIdentity) (*sessionRuntime, uint64, bool, error) {
	if sessionID == "" {
		return nil, 0, false, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if e.isAdmissionClosed() {
		return nil, 0, false, domain.ErrLaunchSuperseded
	}
	prevSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, 0, false, err
	}
	return e.retireSessionProcessLocked(ctx, prevSess, restart, intake)
}

func (e *Engine) retireSessionProcessLocked(ctx context.Context, prevSess domain.Session, restart bool, intake *domain.IntakeIdentity) (*sessionRuntime, uint64, bool, error) {
	sessionID := prevSess.ID
	hasPendingDelivery := false
	if restart {
		pending, pErr := e.sessionHasPendingOrUncertainDelivery(ctx, sessionID)
		hasPendingDelivery = pErr != nil || pending
	}

	var err error

	rt := e.getOrCreateRuntime(sessionID)
	rt.lockWriteState()
	rt.syncFromStoreLocked(prevSess)
	// Close the write guard before writing the revocation to SQLite.
	if restart && rt.restarting {
		rt.unlockWriteState()
		return nil, 0, false, fmt.Errorf("%w: session restart in progress", domain.ErrConflict)
	}
	resumeCandidate := restart &&
		!hasPendingDelivery &&
		updateResumeRuntimeSkipReasonLocked(rt) == "" &&
		updateResumeSessionSkipReason(prevSess, domain.SessionStatusRunning) == ""
	wasStopping, wasRestarting := rt.stopping, rt.restarting
	rt.stopping = true
	rt.restarting = restart
	rt.stopGen++
	stopGen := rt.stopGen
	revokedLaunchID := rt.activeLaunchID
	dialogIDs := rt.dialogIDsLocked(revokedLaunchID)
	rt.unlockWriteState()

	var events []domain.StreamEvent
	if intake == nil {
		events, err = e.store.RevokeLaunch(ctx, sessionID, dialogIDs, !restart)
	} else {
		events, err = e.intakeCommands.RevokeLaunchCommand(ctx, sessionID, dialogIDs, !restart, intake)
	}
	if err != nil {
		rt.lockWriteState()
		rt.stopping = wasStopping
		rt.restarting = wasRestarting
		rt.stopGen--
		rt.unlockWriteState()
		return nil, 0, false, err
	}

	rt.mu.Lock()
	rt.passiveLaunchID = 0 // An explicit stop takes ownership even during a pending release.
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
	clearOrphanedSubagents := false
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
		clearOrphanedSubagents = true
		clear(rt.runningSubagents)
	}
	rt.mu.Unlock()

	e.publishSessionAndShell(events...)
	if finalizeStatus != "" || clearOrphanedSubagents {
		finCtx, cancelFin := newFinalizationContext()
		if clearOrphanedSubagents {
			e.interruptOrphanedSubagentsLocked(finCtx, sessionID)
		}
		if finalizeStatus != "" {
			if curSess, gErr := e.store.GetSession(finCtx, sessionID); gErr == nil && curSess.Status != finalizeStatus {
				if _, finEv, uErr := e.store.UpdateSessionRuntime(finCtx, sessionID, finalizeStatus, nil); uErr == nil {
					e.publishSessionAndShell(finEv)
				}
			}
		}
		cancelFin()
	}
	if ds != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.stopDriverAsync(rt, ds, oldLaunchID, stopDone)
		}()
	}

	return rt, stopGen, resumeCandidate, nil
}

func (e *Engine) stopDriverAsync(rt *sessionRuntime, ds domain.DriverSession, oldLaunchID int64, stopDone chan struct{}) {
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
	e.closeRetiredSession(rt, ds, oldLaunchID, stopDone)
}

// A passive release preserves turn, queue and session status. An explicit
// stop racing the close takes ownership of the final status.
func (e *Engine) closeRetiredSession(rt *sessionRuntime, ds domain.DriverSession, oldLaunchID int64, stopDone chan struct{}) {
	sessionID := rt.sessionID
	closeCtx, cancelClose := context.WithTimeout(context.Background(), closeFallbackTimeout)
	closeErr := ds.Close(closeCtx)
	cancelClose()

	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	e.commitPublishMu.Lock()
	rt.mu.Lock()
	passive := rt.passiveLaunchID == oldLaunchID
	exitUnconfirmed := closeErr != nil && rt.exitedLaunchID != oldLaunchID
	var nextStatus domain.SessionStatus
	var shouldDispatch bool
	if exitUnconfirmed {
		e.cfg.Logger.Warn("driver close failed; keeping runtime lease until exit",
			"sessionId", sessionID, "launchId", oldLaunchID, "err", closeErr)
		rt.unconfirmedExit = true
		rt.unconfirmedLaunchID = oldLaunchID
		rt.unconfirmedDS = ds
		if !passive && !rt.deleted && rt.activeLaunchID == 0 {
			nextStatus = domain.SessionStatusError
		}
	} else {
		if rt.unconfirmedLaunchID == oldLaunchID {
			rt.unconfirmedExit = false
			rt.unconfirmedLaunchID = 0
			rt.unconfirmedDS = nil
		}
		if rt.stopping && !rt.deleted && rt.activeLaunchID == 0 {
			if !passive {
				nextStatus = domain.SessionStatusInterrupted
			}
			shouldDispatch = !rt.queuePaused
		}
	}
	// Keep the stop barrier installed until the retiring generation is settled.
	req := rt.closingFinalizationLocked(oldLaunchID, nextStatus, !exitUnconfirmed)
	rt.mu.Unlock()

	finErr := e.finalizeRuntimeLocked(finCtx, req)
	if finErr == nil && !exitUnconfirmed && !passive {
		e.interruptOrphanedSubagentsLocked(finCtx, sessionID)
	}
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
		// An extra event on an archived session would invalidate the undo revision.
		req.NotifySandboxReset = rt.passiveLaunchID == launchID && rt.sandboxRestartRequired && !rt.archiveRelease && !rt.deleted
		if !rt.deleted && rt.closingLaunchID == launchID {
			req.Terminal = runtimeTerminal(rt.closingTurnID, status, nil)
		}
		for id, generation := range rt.runningSubagents {
			if generation == launchID {
				req.ChildStreamIDs = append(req.ChildStreamIDs, id)
			}
		}
		slices.Sort(req.ChildStreamIDs)
	}
	return req
}

func (rt *sessionRuntime) clearClosingLocked(launchID int64, req domain.RuntimeFinalization) {
	rt.clearDialogsLocked(launchID)
	if req.ConfirmedLaunch != 0 {
		for _, id := range req.ChildStreamIDs {
			delete(rt.runningSubagents, id)
		}
		if rt.closingLaunchID == launchID {
			rt.closingLaunchID = 0
			rt.passiveLaunchID = 0
			rt.closingTurnID = ""
		}
		rt.sandboxRestartRequired = false
	}
	if req.Status != "" {
		rt.status = req.Status
	}
}

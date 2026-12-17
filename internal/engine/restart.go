package engine

import (
	"context"
	"errors"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// restartRequiredSession is an optional DriverSession capability signaling via
// a non-blocking atomic read that the live process must be restarted before
// accepting any new input or queue dispatch.
type restartRequiredSession interface {
	NeedsRestart() bool
}

func driverNeedsRestart(ds domain.DriverSession) bool {
	if ds == nil {
		return false
	}
	check, ok := ds.(restartRequiredSession)
	return ok && check.NeedsRestart()
}

func errProcessRestartRequired() error {
	return &domain.ConflictError{
		Reason:  domain.ConflictReasonRestartRequired,
		Message: "session process requires restart before accepting new input",
	}
}

// RestartSession retires the current CLI before opening the same native
// session with the current project roots and integrations. It preserves queue
// pause state and automatically resumes an interrupted active running turn.
func (e *Engine) RestartSession(ctx context.Context, sessionID string) error {
	return e.restartSession(ctx, sessionID, nil)
}

func (e *Engine) restartSession(ctx context.Context, sessionID string, intake *domain.IntakeIdentity) error {
	rt, stopGen, resumeAfterRestart, err := e.retireSessionProcess(ctx, sessionID, true, intake)
	if err != nil {
		return err
	}
	if intake == nil {
		return e.continueRestart(ctx, sessionID, rt, stopGen, resumeAfterRestart, nil)
	}

	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if !e.isShuttingDown() {
		e.scheduleIntakeRestartLocked(sessionID, rt, stopGen, resumeAfterRestart, intake)
	}
	return nil
}

func (e *Engine) scheduleIntakeRestartLocked(sessionID string, rt *sessionRuntime, stopGen uint64, resumeAfterRestart bool, intake *domain.IntakeIdentity) {
	e.startIntakeWorkLocked(func(ctx context.Context) {
		err := e.continueRestart(ctx, sessionID, rt, stopGen, resumeAfterRestart, intake)
		if ctx.Err() != nil {
			// Startup decides whether a pending restart crossed the write boundary.
			return
		}
		state, reason := domain.IntakeApplied, ""
		if err != nil {
			state, reason = domain.IntakeFailed, "restart_failed"
			if errors.Is(err, domain.ErrLaunchSuperseded) {
				reason = "target_superseded"
			}
		}
		finCtx, cancel := newFinalizationContext()
		defer cancel()
		if err := e.intakeRecovery.CompleteStandaloneIntake(finCtx, intake.Address, state, reason); err != nil {
			e.cfg.Logger.Warn("complete restart receipt", "commandId", intake.Address.CommandID, "err", err)
		}
	})
}

func (e *Engine) continueRestart(ctx context.Context, sessionID string, rt *sessionRuntime, stopGen uint64, resumeAfterRestart bool, intake *domain.IntakeIdentity) (err error) {
	defer func() {
		var resumeWork *directSendWork
		shouldDispatchQueue := false

		e.commitPublishMu.Lock()
		rt.mu.Lock()
		current := rt.stopGen == stopGen
		if current {
			rt.restarting = false
		}
		if current && err == nil {
			if resumeAfterRestart {
				// Atomically hand off from restarting to an active system resume turn under
				// commitPublishMu + rt.mu so neither a concurrent StopSession nor a direct
				// send / queued dispatch can race in between.
				if !e.isAdmissionClosed() && !rt.deleted && !rt.stopping && !rt.turnActive &&
					rt.status == domain.SessionStatusIdle && !driverNeedsRestart(rt.driverSession) {
					turnID := newID()
					wasPaused := rt.queuePaused
					rt.turnActive = true
					rt.turnID = turnID
					rt.mu.Unlock()

					work := e.prepareReservedSystemResumeLocked(
						e.baseCtx,
						sessionID,
						rt,
						stopGen,
						turnID,
						wasPaused,
						"restart_resume",
						"restart-resume-",
						restartResumePromptText,
						domain.SessionStatusIdle,
					)
					if work != nil {
						resumeWork = work
					} else {
						rt.releaseTurn(turnID)
						shouldDispatchQueue = true
					}
				} else {
					rt.mu.Unlock()
					shouldDispatchQueue = true
				}
			} else {
				rt.mu.Unlock()
				shouldDispatchQueue = true
			}
		} else {
			rt.mu.Unlock()
		}
		e.commitPublishMu.Unlock()

		if resumeWork != nil {
			work := *resumeWork
			go func() {
				defer e.wg.Done()
				if _, sendErr := e.runDirectSend(e.baseCtx, work); sendErr != nil && !errors.Is(sendErr, domain.ErrLaunchSuperseded) {
					e.cfg.Logger.Warn("dispatch system resume turn", "phase", "restart_resume", "sessionId", sessionID, "err", sendErr)
				}
			}()
			return
		}
		if shouldDispatchQueue {
			e.triggerQueueDispatch(sessionID)
		}
	}()

	if err = e.waitForRetiredProcess(ctx, rt, stopGen); err != nil {
		return err
	}
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := e.markIntakeWritePossible(ctx, intake); err != nil {
		return err
	}
	_, launchID, err := e.ensureDriverSession(ctx, rt, sess, stopGen, "")
	if err != nil {
		return err
	}

	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	rt.mu.Lock()
	current := !rt.deleted && rt.stopGen == stopGen && rt.activeLaunchID == launchID && !e.isAdmissionClosed()
	status := rt.status
	rt.mu.Unlock()
	if !current {
		return domain.ErrLaunchSuperseded
	}
	if status != domain.SessionStatusInterrupted && status != domain.SessionStatusError {
		return nil
	}

	finCtx, cancel := newFinalizationContext()
	defer cancel()
	if _, _, err = e.updateSessionRuntimeLocked(finCtx, sessionID, domain.SessionStatusIdle); err != nil {
		return err
	}
	rt.mu.Lock()
	rt.status = domain.SessionStatusIdle
	rt.mu.Unlock()
	return nil
}

func (e *Engine) waitForRetiredProcess(ctx context.Context, rt *sessionRuntime, stopGen uint64) error {
	for {
		e.commitPublishMu.Lock()
		rt.mu.Lock()
		deleted := rt.deleted
		superseded := rt.stopGen != stopGen
		done := rt.stopDone
		if done == nil {
			done = rt.launchDone
		}
		rt.mu.Unlock()
		e.commitPublishMu.Unlock()
		switch {
		case deleted:
			return domain.ErrNotFound
		case superseded:
			return domain.ErrLaunchSuperseded
		case done == nil:
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
	}
}

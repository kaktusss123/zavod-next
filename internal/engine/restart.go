package engine

import (
	"context"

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
// session with the current project roots. It leaves the queue pause setting
// alone and never creates an input or a turn.
func (e *Engine) RestartSession(ctx context.Context, sessionID string) (err error) {
	rt, stopGen, err := e.retireSessionProcess(ctx, sessionID, true)
	if err != nil {
		return err
	}
	defer func() {
		e.commitPublishMu.Lock()
		rt.mu.Lock()
		current := rt.stopGen == stopGen
		if current {
			rt.restarting = false
		}
		rt.mu.Unlock()
		e.commitPublishMu.Unlock()
		if current && err == nil {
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
	_, launchID, err := e.ensureDriverSession(ctx, rt, sess, stopGen, "")
	if err != nil {
		return err
	}

	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	rt.mu.Lock()
	current := !rt.deleted && rt.stopGen == stopGen && rt.activeLaunchID == launchID && !e.isShuttingDown()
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

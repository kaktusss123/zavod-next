package engine

import (
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) effectiveHarnessIdleTimeout() time.Duration {
	e.nodeSettingsMu.RLock()
	rt := e.nodeSettings.Runtime
	e.nodeSettingsMu.RUnlock()
	if rt != nil && rt.HarnessIdleTimeoutMinutes != nil {
		return time.Duration(*rt.HarnessIdleTimeoutMinutes) * time.Minute
	}
	return e.cfg.HarnessIdleTimeout
}

func (e *Engine) idleTimeoutFor(kind domain.SessionKind) time.Duration {
	harnessTimeout := e.effectiveHarnessIdleTimeout()
	if kind == domain.SessionKindSubagent {
		subTimeout := e.cfg.SubagentIdleTimeout
		if harnessTimeout > 0 && (subTimeout <= 0 || harnessTimeout < subTimeout) {
			return harnessTimeout
		}
		return subTimeout
	}
	return harnessTimeout
}

// One sweep also retries archives deferred by background work, even when
// automatic expiry is disabled.
func (e *Engine) startIdleCleanup() {
	if !e.admitWorker() {
		return
	}
	go func() {
		defer e.wg.Done()
		interval := 30 * time.Second
		for _, timeout := range []time.Duration{e.cfg.HarnessIdleTimeout, e.cfg.SubagentIdleTimeout} {
			if timeout > 0 {
				interval = min(interval, max(10*time.Millisecond, timeout/4))
			}
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-e.baseCtx.Done():
				return
			case now := <-ticker.C:
				e.sessionsMu.Lock()
				var candidates []*sessionRuntime
				for _, rt := range e.sessions {
					rt.mu.Lock()
					if rt.releaseDue(now, e.idleTimeoutFor(rt.kind)) {
						candidates = append(candidates, rt)
					}
					rt.mu.Unlock()
				}
				e.sessionsMu.Unlock()
				for _, rt := range candidates {
					_ = e.releaseIfIdle(rt)
				}
			}
		}
	}()
}

func (rt *sessionRuntime) releaseDue(now time.Time, timeout time.Duration) bool {
	return rt.driverSession != nil && !rt.turnActive && !rt.deleted &&
		(rt.archiveRelease || (timeout > 0 && now.Sub(rt.idleSince) >= timeout))
}

func (e *Engine) setArchiveReleaseLocked(id string, archived bool) {
	e.sessionsMu.Lock()
	rt := e.sessions[id]
	e.sessionsMu.Unlock()
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.archiveRelease = archived
	release := archived && rt.driverSession != nil
	rt.mu.Unlock()
	if release && e.admitWorker() {
		go func() {
			defer e.wg.Done()
			// Retry short storage timeouts outside commitPublishMu. The normal
			// sweep will pick up persistent failures or active background work.
			for attempt := 0; ; attempt++ {
				if err := e.releaseIfIdle(rt); err == nil || attempt == 3 {
					return
				}
				select {
				case <-e.baseCtx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		}()
	}
}

func (e *Engine) releaseIfIdle(rt *sessionRuntime) error {
	rt.mu.Lock()
	ds, launchID, since := rt.driverSession, rt.activeLaunchID, rt.idleSince
	rt.mu.Unlock()
	if ds == nil {
		return nil
	}
	// Process inspection can block. Revalidate the generation and activity
	// under the same lock that protects input reservation and archive.
	if watcher, ok := ds.(interface{ HasBackgroundWork() bool }); ok && watcher.HasBackgroundWork() {
		return nil
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if e.isAdmissionClosed() {
		return nil
	}
	if _, busy := e.liveArchiveBlockReasonLocked(rt.sessionID); busy {
		return nil
	}
	ctx, cancel := newShellPublishContext()
	defer cancel()
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return err
	}
	summary, err := e.store.GetShellSession(ctx, meta.NodeID, rt.sessionID)
	if err != nil {
		return err
	}
	if summary.Archive == nil || summary.Archive.BlockedBy != "" {
		return nil
	}
	rt.lockWriteState()
	defer rt.unlockWriteState()
	if rt.activeLaunchID != launchID || rt.idleSince != since ||
		!rt.releaseDue(time.Now(), e.idleTimeoutFor(rt.kind)) || !e.admitWorker() {
		return nil
	}
	e.closeIdleLocked(rt, ds, launchID)
	return nil
}

func (e *Engine) closeIdleLocked(rt *sessionRuntime, ds domain.DriverSession, launchID int64) {
	// No stopGen bump: a concurrent send waits for the close barrier and
	// opens the same native session. The archive revision remains valid.
	done := make(chan struct{})
	rt.stopDone = done
	rt.stopping = true
	rt.driverSession = nil
	rt.activeLaunchID = 0
	rt.rememberClosingTurnLocked(launchID)
	rt.passiveLaunchID = launchID
	go func() {
		defer e.wg.Done()
		e.closeRetiredSession(rt, ds, launchID, done)
	}()
}

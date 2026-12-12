package engine

import "time"

// One sweep also retries archives deferred by background work, even when
// automatic expiry is disabled.
func (e *Engine) startIdleCleanup() {
	if !e.admitWorker() {
		return
	}
	go func() {
		defer e.wg.Done()
		interval := 30 * time.Second
		if timeout := e.cfg.HarnessIdleTimeout; timeout > 0 {
			interval = min(interval, max(10*time.Millisecond, timeout/4))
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
					if rt.releaseDue(now, e.cfg.HarnessIdleTimeout) {
						candidates = append(candidates, rt)
					}
					rt.mu.Unlock()
				}
				e.sessionsMu.Unlock()
				for _, rt := range candidates {
					e.releaseIfIdle(rt)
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
			e.releaseIfIdle(rt)
		}()
	}
}

func (e *Engine) releaseIfIdle(rt *sessionRuntime) {
	rt.mu.Lock()
	ds, launchID, since := rt.driverSession, rt.activeLaunchID, rt.idleSince
	rt.mu.Unlock()
	if ds == nil {
		return
	}
	// Process inspection can block. Revalidate the generation and activity
	// under the same lock that protects input reservation and archive.
	if watcher, ok := ds.(interface{ HasBackgroundWork() bool }); ok && watcher.HasBackgroundWork() {
		return
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()
	if e.isShuttingDown() {
		return
	}
	if _, busy := e.liveArchiveBlockReasonLocked(rt.sessionID); busy {
		return
	}
	ctx, cancel := newShellPublishContext()
	defer cancel()
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return
	}
	summary, err := e.store.GetShellSession(ctx, meta.NodeID, rt.sessionID)
	if err != nil || summary.Archive == nil || summary.Archive.BlockedBy != "" {
		return
	}
	rt.lockWriteState()
	defer rt.unlockWriteState()
	if rt.activeLaunchID != launchID || rt.idleSince != since ||
		!rt.releaseDue(time.Now(), e.cfg.HarnessIdleTimeout) || !e.admitWorker() {
		return
	}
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

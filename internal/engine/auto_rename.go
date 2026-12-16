package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const autoRenameTimeout = 30 * time.Second

var _ domain.SessionTitleService = (*Engine)(nil)

func (e *Engine) resolveAutoRenameTarget() (domain.AutoRenameSettings, domain.OneShotCompleter, bool) {
	if e.autoRenameStore == nil {
		return domain.AutoRenameSettings{}, nil, false
	}
	e.nodeSettingsMu.RLock()
	cfg := e.nodeSettings.AutoRename
	e.nodeSettingsMu.RUnlock()
	if !cfg.IsConfigured() {
		return domain.AutoRenameSettings{}, nil, false
	}
	drv, ok := e.drivers[cfg.Harness]
	if !ok || drv == nil {
		return domain.AutoRenameSettings{}, nil, false
	}
	completer, ok := drv.(domain.OneShotCompleter)
	if !ok {
		return domain.AutoRenameSettings{}, nil, false
	}
	return cfg, completer, true
}

func (e *Engine) isAutoRenameReady() bool {
	_, _, ready := e.resolveAutoRenameTarget()
	return ready
}

// maybeScheduleInitialAutoRename asynchronously generates a session title after the
// session's first user message, at most once per session, without overwriting manual titles.
func (e *Engine) maybeScheduleInitialAutoRename(sessionID, expectedTitle string) {
	cfg, completer, ready := e.resolveAutoRenameTarget()
	if !ready || sessionID == "" {
		return
	}

	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	if rt.deleted || rt.titleManual || rt.autoRenameTriggered || rt.manualRenameInFlight {
		rt.mu.Unlock()
		return
	}
	if !e.admitWorker() {
		rt.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithTimeout(e.baseCtx, autoRenameTimeout)
	rt.autoRenameTriggered = true
	rt.autoRenameGen++
	gen := rt.autoRenameGen
	rt.autoRenameCancel = cancel
	rt.mu.Unlock()

	go func() {
		defer e.wg.Done()
		defer func() {
			cancel()
			rt.mu.Lock()
			if rt.autoRenameGen == gen {
				rt.autoRenameCancel = nil
			}
			rt.mu.Unlock()
		}()
		e.runInitialAutoRename(runCtx, rt, sessionID, expectedTitle, cfg, completer)
	}()
}

func (e *Engine) runInitialAutoRename(
	ctx context.Context,
	rt *sessionRuntime,
	sessionID, expectedTitle string,
	cfg domain.AutoRenameSettings,
	completer domain.OneShotCompleter,
) {
	select {
	case e.autoRenameSem <- struct{}{}:
		defer func() { <-e.autoRenameSem }()
	case <-ctx.Done():
		return
	}

	messages, err := e.autoRenameStore.ReadSessionDialogue(ctx, sessionID)
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, domain.ErrNotFound) {
			e.cfg.Logger.Warn("read session dialogue for auto-rename", "sessionId", sessionID, "err", err)
		}
		return
	}

	// Only auto-rename on a session's first real user turn; prevents re-renaming
	// pre-existing multi-turn sessions after server restart.
	userCount := 0
	for _, msg := range messages {
		if msg.Role == "user" {
			userCount++
		}
	}
	if userCount != 1 {
		return
	}

	sysPrompt, userPrompt := domain.BuildTitleGenerationPrompt(messages)
	if userPrompt == "" {
		return
	}

	rawTitle, err := completer.CompleteOnce(ctx, domain.OneShotRequest{
		ModelID:       cfg.ModelID,
		ThinkingLevel: cfg.ThinkingLevel,
		SystemPrompt:  sysPrompt,
		Prompt:        userPrompt,
	})
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			e.cfg.Logger.Warn("initial session auto-rename failed", "sessionId", sessionID, "harness", cfg.Harness, "err", err)
		}
		return
	}

	newTitle := domain.SanitizeGeneratedTitle(rawTitle)
	if newTitle == "" || newTitle == expectedTitle {
		return
	}

	e.commitPublishMu.Lock()
	if ctx.Err() != nil || e.isShuttingDown() {
		e.commitPublishMu.Unlock()
		return
	}
	rt.mu.Lock()
	aborted := rt.deleted || rt.titleManual || rt.manualRenameInFlight
	rt.mu.Unlock()
	if aborted {
		e.commitPublishMu.Unlock()
		return
	}

	_, ev, updated, err := e.autoRenameStore.UpdateSessionTitleIfMatch(ctx, sessionID, expectedTitle, newTitle)
	if err != nil {
		e.commitPublishMu.Unlock()
		if !errors.Is(err, context.Canceled) && !errors.Is(err, domain.ErrNotFound) {
			e.cfg.Logger.Warn("commit initial auto-rename title", "sessionId", sessionID, "err", err)
		}
		return
	}
	if updated && ev != nil {
		e.publishSessionAndShell(*ev)
	}
	e.commitPublishMu.Unlock()
}

// RegenerateSessionTitle regenerates a session's title on demand from its full root-stream
// conversation using the node's configured auto-rename harness and model.
func (e *Engine) RegenerateSessionTitle(ctx context.Context, sessionID string) (domain.Session, error) {
	if strings.TrimSpace(sessionID) == "" {
		return domain.Session{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	cfg, completer, ready := e.resolveAutoRenameTarget()
	if !ready {
		return domain.Session{}, fmt.Errorf("%w: session auto-rename is not enabled or configured", domain.ErrBadRequest)
	}

	// Verify session exists before reserving in-memory runtime state so unknown IDs do not leak runtimes.
	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		return domain.Session{}, err
	}

	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	if rt.deleted {
		rt.mu.Unlock()
		return domain.Session{}, domain.ErrNotFound
	}
	if rt.manualRenameInFlight {
		rt.mu.Unlock()
		return domain.Session{}, fmt.Errorf("%w: session title regeneration is already in progress", domain.ErrConflict)
	}
	rt.manualRenameInFlight = true
	autoCancel := rt.autoRenameCancel
	rt.autoRenameCancel = nil
	rt.autoRenameGen++
	rt.mu.Unlock()

	if autoCancel != nil {
		autoCancel()
	}
	defer func() {
		rt.mu.Lock()
		rt.manualRenameInFlight = false
		rt.mu.Unlock()
	}()

	messages, err := e.autoRenameStore.ReadSessionDialogue(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	if len(messages) == 0 {
		return domain.Session{}, fmt.Errorf("%w: session has no messages to summarize", domain.ErrBadRequest)
	}

	sysPrompt, userPrompt := domain.BuildTitleGenerationPrompt(messages)
	if userPrompt == "" {
		return domain.Session{}, fmt.Errorf("%w: session has no messages to summarize", domain.ErrBadRequest)
	}

	runCtx, cancel := context.WithTimeout(ctx, autoRenameTimeout)
	defer cancel()
	stopShutdown := context.AfterFunc(e.baseCtx, cancel)
	defer stopShutdown()

	rawTitle, err := completer.CompleteOnce(runCtx, domain.OneShotRequest{
		ModelID:       cfg.ModelID,
		ThinkingLevel: cfg.ThinkingLevel,
		SystemPrompt:  sysPrompt,
		Prompt:        userPrompt,
	})
	if err != nil {
		return domain.Session{}, fmt.Errorf("generate session title: %w", err)
	}

	newTitle := domain.SanitizeGeneratedTitle(rawTitle)
	if newTitle == "" {
		return domain.Session{}, errors.New("generated session title was empty")
	}

	return e.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: sessionID,
		Title:     &newTitle,
	})
}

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

var (
	_ domain.SessionTitleService      = (*Engine)(nil)
	_ domain.SessionTitleStateService = (*Engine)(nil)
)

const titleStateSubBuffer = 64

type titleStateSub struct {
	engine *Engine
	id     uint64
	ch     chan domain.SessionTitleState
	closed bool
}

func (s *titleStateSub) Events() <-chan domain.SessionTitleState {
	return s.ch
}

func (s *titleStateSub) Close() {
	s.engine.titleStateMu.Lock()
	defer s.engine.titleStateMu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	delete(s.engine.titleStateSubs, s.id)
	close(s.ch)
}

// SubscribeTitleState registers a live listener receiving ephemeral title-generation
// start/stop notifications for sessions owned by this node.
func (e *Engine) SubscribeTitleState(ctx context.Context) (domain.TitleStateSubscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.titleStateMu.Lock()
	defer e.titleStateMu.Unlock()
	if e.titleStateClosed {
		return nil, domain.ErrConflict
	}
	e.nextTitleStateSubID++
	sub := &titleStateSub{
		engine: e,
		id:     e.nextTitleStateSubID,
		ch:     make(chan domain.SessionTitleState, titleStateSubBuffer),
	}
	e.titleStateSubs[sub.id] = sub
	return sub, nil
}

func (e *Engine) publishTitleState(sessionID string, generating bool) {
	if sessionID == "" {
		return
	}
	ev := domain.SessionTitleState{
		SessionID:  sessionID,
		Generating: generating,
	}
	e.titleStateMu.Lock()
	defer e.titleStateMu.Unlock()
	if e.titleStateClosed || len(e.titleStateSubs) == 0 {
		return
	}
	for _, sub := range e.titleStateSubs {
		if sub.closed {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Drop oldest unread state if slow subscriber filled buffer, then enqueue latest.
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- ev:
			default:
			}
		}
	}
}

func (e *Engine) closeTitleStateSubs() {
	e.titleStateMu.Lock()
	defer e.titleStateMu.Unlock()
	e.titleStateClosed = true
	for id, sub := range e.titleStateSubs {
		if !sub.closed {
			sub.closed = true
			close(sub.ch)
		}
		delete(e.titleStateSubs, id)
	}
}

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
	if rt.deleted || rt.kind == domain.SessionKindSubagent || rt.titleManual || rt.autoRenameTriggered || rt.manualRenameInFlight {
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
				was := rt.titleGeneratingLocked()
				rt.autoRenameInFlight = false
				rt.autoRenameCancel = nil
				if was && !rt.titleGeneratingLocked() {
					e.publishTitleState(sessionID, false)
				}
			}
			rt.mu.Unlock()
		}()
		e.runInitialAutoRename(runCtx, rt, sessionID, expectedTitle, gen, cfg, completer)
	}()
}

func (e *Engine) runInitialAutoRename(
	ctx context.Context,
	rt *sessionRuntime,
	sessionID, expectedTitle string,
	gen uint64,
	cfg domain.AutoRenameSettings,
	completer domain.OneShotCompleter,
) {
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

	sysPrompt, userPrompt := domain.BuildTitleGenerationPromptWithOptions(messages, domain.TitleGenerationOptions{
		Language:  cfg.Language,
		StyleHint: cfg.StyleHint,
	})
	if userPrompt == "" {
		return
	}

	rt.mu.Lock()
	if ctx.Err() != nil || rt.deleted || rt.titleManual || rt.manualRenameInFlight || rt.autoRenameGen != gen {
		rt.mu.Unlock()
		return
	}
	wasGenerating := rt.titleGeneratingLocked()
	rt.autoRenameInFlight = true
	if !wasGenerating {
		e.publishTitleState(sessionID, true)
	}
	rt.mu.Unlock()

	select {
	case e.autoRenameSem <- struct{}{}:
		defer func() { <-e.autoRenameSem }()
	case <-ctx.Done():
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
	if ctx.Err() != nil || e.isAdmissionClosed() {
		e.commitPublishMu.Unlock()
		return
	}
	rt.mu.Lock()
	aborted := rt.deleted || rt.titleManual || rt.manualRenameInFlight || rt.autoRenameGen != gen
	rt.mu.Unlock()
	if aborted {
		e.commitPublishMu.Unlock()
		return
	}

	_, ev, updated, err := e.autoRenameStore.UpdateSessionTitleIfMatch(ctx, sessionID, expectedTitle, newTitle, false)
	if err != nil {
		e.commitPublishMu.Unlock()
		if !errors.Is(err, context.Canceled) && !errors.Is(err, domain.ErrNotFound) {
			e.cfg.Logger.Warn("commit initial auto-rename title", "sessionId", sessionID, "err", err)
		}
		return
	}
	rt.mu.Lock()
	if rt.autoRenameGen == gen {
		was := rt.titleGeneratingLocked()
		rt.autoRenameInFlight = false
		if was && !rt.titleGeneratingLocked() {
			e.publishTitleState(sessionID, false)
		}
	}
	rt.mu.Unlock()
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

	// Verify session exists and capture its starting title before reserving runtime state
	// so unknown IDs do not leak runtimes and concurrent manual edits win via CAS.
	initialSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	expectedTitle := initialSess.Title

	runCtx, cancel := context.WithTimeout(ctx, autoRenameTimeout)
	defer cancel()
	stopShutdown := context.AfterFunc(e.baseCtx, cancel)
	defer stopShutdown()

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
	wasGenerating := rt.titleGeneratingLocked()
	rt.manualRenameInFlight = true
	rt.manualRenameGen++
	manualGen := rt.manualRenameGen
	rt.manualRenameCancel = cancel
	rt.autoRenameInFlight = false
	autoCancel := rt.autoRenameCancel
	rt.autoRenameCancel = nil
	rt.autoRenameGen++
	if !wasGenerating {
		e.publishTitleState(sessionID, true)
	}
	rt.mu.Unlock()

	if autoCancel != nil {
		autoCancel()
	}
	defer func() {
		rt.mu.Lock()
		if rt.manualRenameGen == manualGen {
			was := rt.titleGeneratingLocked()
			rt.manualRenameInFlight = false
			rt.manualRenameCancel = nil
			if was && !rt.titleGeneratingLocked() {
				e.publishTitleState(sessionID, false)
			}
		}
		rt.mu.Unlock()
	}()

	messages, err := e.autoRenameStore.ReadSessionDialogue(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	if len(messages) == 0 {
		return domain.Session{}, fmt.Errorf("%w: session has no messages to summarize", domain.ErrBadRequest)
	}

	sysPrompt, userPrompt := domain.BuildTitleGenerationPromptWithOptions(messages, domain.TitleGenerationOptions{
		Language:  cfg.Language,
		StyleHint: cfg.StyleHint,
	})
	if userPrompt == "" {
		return domain.Session{}, fmt.Errorf("%w: session has no messages to summarize", domain.ErrBadRequest)
	}

	rawTitle, err := completer.CompleteOnce(runCtx, domain.OneShotRequest{
		ModelID:       cfg.ModelID,
		ThinkingLevel: cfg.ThinkingLevel,
		SystemPrompt:  sysPrompt,
		Prompt:        userPrompt,
	})
	if err != nil {
		rt.mu.Lock()
		deleted := rt.deleted
		superseded := rt.manualRenameGen != manualGen
		rt.mu.Unlock()
		if deleted {
			return domain.Session{}, domain.ErrNotFound
		}
		if superseded && ctx.Err() == nil && e.baseCtx.Err() == nil {
			current, getErr := e.store.GetSession(ctx, sessionID)
			if getErr != nil {
				return domain.Session{}, getErr
			}
			current.SandboxRestartRequired = e.isSandboxRestartRequired(sessionID)
			current.TitleGenerating = e.isTitleGenerating(sessionID)
			return current, nil
		}
		return domain.Session{}, fmt.Errorf("generate session title: %w", err)
	}

	newTitle := domain.SanitizeGeneratedTitle(rawTitle)
	if newTitle == "" {
		return domain.Session{}, errors.New("generated session title was empty")
	}

	e.commitPublishMu.Lock()
	if ctx.Err() != nil || e.isAdmissionClosed() {
		e.commitPublishMu.Unlock()
		if ctx.Err() != nil {
			return domain.Session{}, ctx.Err()
		}
		return domain.Session{}, domain.ErrLaunchSuperseded
	}
	rt.mu.Lock()
	deleted := rt.deleted
	superseded := rt.manualRenameGen != manualGen
	rt.mu.Unlock()
	if deleted {
		e.commitPublishMu.Unlock()
		return domain.Session{}, domain.ErrNotFound
	}
	if superseded {
		e.commitPublishMu.Unlock()
		current, getErr := e.store.GetSession(ctx, sessionID)
		if getErr != nil {
			return domain.Session{}, getErr
		}
		current.SandboxRestartRequired = e.isSandboxRestartRequired(sessionID)
		current.TitleGenerating = e.isTitleGenerating(sessionID)
		return current, nil
	}

	sess, ev, updated, err := e.autoRenameStore.UpdateSessionTitleIfMatch(ctx, sessionID, expectedTitle, newTitle, true)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.Session{}, err
	}
	rt.mu.Lock()
	if rt.manualRenameGen == manualGen {
		was := rt.titleGeneratingLocked()
		rt.manualRenameInFlight = false
		rt.manualRenameCancel = nil
		if was && !rt.titleGeneratingLocked() {
			e.publishTitleState(sessionID, false)
		}
	}
	rt.mu.Unlock()
	sess.SandboxRestartRequired = e.isSandboxRestartRequired(sessionID)
	sess.TitleGenerating = e.isTitleGenerating(sessionID)
	if updated && ev != nil {
		e.publishSessionAndShell(*ev)
	}
	e.commitPublishMu.Unlock()
	return sess, nil
}

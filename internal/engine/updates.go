package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	updateResumeFileName         = "update-resume.json"
	updateResumePlanTTL          = 5 * time.Minute
	updateRestartStopTurnTimeout = 4 * time.Second
	updateResumePromptText       = "ZAVOD server restarted to apply an update and interrupted your previous turn. Any running shell commands or subagents were stopped. Inspect the current workspace and process state before continuing your previous task."
	restartResumePromptText      = "ZAVOD restarted the agent process for this session and interrupted your previous turn. Any running shell commands or subagents were stopped. Inspect the current workspace and process state before continuing your previous task."
)

var _ domain.NodeUpdateService = (*Engine)(nil)

type updateResumePlan struct {
	TargetCommit string    `json:"targetCommit"`
	CreatedAt    time.Time `json:"createdAt"`
	ExpiresAt    time.Time `json:"expiresAt"`
	SessionIDs   []string  `json:"sessionIds"`
}

// GetUpdateStatus returns the node's current software update status.
func (e *Engine) GetUpdateStatus(ctx context.Context) (domain.NodeUpdateStatus, error) {
	if e.updater == nil {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: updates are not supported", domain.ErrUnsupportedCapability)
	}
	return e.updater.GetUpdateStatus(ctx)
}

// CheckForUpdates triggers an on-demand update check without altering the scheduled cadence.
func (e *Engine) CheckForUpdates(ctx context.Context) (domain.NodeUpdateStatus, error) {
	if e.updater == nil {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: updates are not supported", domain.ErrUnsupportedCapability)
	}
	return e.updater.CheckForUpdates(ctx)
}

// SetUpdateChannel persists a new release channel on this node and triggers a check.
func (e *Engine) SetUpdateChannel(ctx context.Context, channel domain.UpdateChannel) (domain.NodeUpdateStatus, error) {
	if e.updater == nil {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: updates are not supported", domain.ErrUnsupportedCapability)
	}
	return e.updater.SetUpdateChannel(ctx, channel)
}

// ApplyUpdate starts applying an available update on this node.
func (e *Engine) ApplyUpdate(ctx context.Context, opts domain.ApplyUpdateOptions) (domain.NodeUpdateStatus, error) {
	if e.updater == nil {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: updates are not supported", domain.ErrUnsupportedCapability)
	}
	return e.updater.ApplyUpdate(ctx, opts)
}

// SubscribeUpdates streams live update status transitions for this node.
func (e *Engine) SubscribeUpdates(ctx context.Context) (domain.UpdateSubscription, error) {
	if e.updater == nil {
		return nil, fmt.Errorf("%w: updates are not supported", domain.ErrUnsupportedCapability)
	}
	return e.updater.SubscribeUpdates(ctx)
}

type updateResumeInspection struct {
	eligibleIDs    []string
	skippedReasons map[string]int
	stopTargets    []domain.DriverSession
}

// inspectUpdateResumePlan evaluates runtime and persisted eligibility for update auto-resume.
// It is shared between read-only CountUpdateActivity previews and frozen PrepareUpdateRestart
// so the user-visible eligibility breakdown uses the exact same rules as restart preparation.
func (e *Engine) inspectUpdateResumePlan(ctx context.Context, logSkips bool) (updateResumeInspection, error) {
	e.sessionsMu.Lock()
	runtimes := make([]*sessionRuntime, 0, len(e.sessions))
	for _, rt := range e.sessions {
		runtimes = append(runtimes, rt)
	}
	e.sessionsMu.Unlock()

	var (
		candidateIDs   []string
		stopTargets    []domain.DriverSession
		skippedReasons = make(map[string]int)
	)
	for _, rt := range runtimes {
		rt.mu.Lock()
		sessionID := rt.sessionID
		statusRunning := rt.status == domain.SessionStatusRunning && !rt.deleted
		isRunningForLog := rt.turnActive || rt.status == domain.SessionStatusRunning
		skipReason := updateResumeRuntimeSkipReasonLocked(rt)
		if skipReason == "" {
			candidateIDs = append(candidateIDs, sessionID)
		} else if statusRunning {
			skippedReasons[skipReason]++
		}
		if rt.driverSession != nil && (rt.turnActive || rt.status == domain.SessionStatusRunning || rt.status == domain.SessionStatusWaitingInput) {
			stopTargets = append(stopTargets, rt.driverSession)
		}
		rt.mu.Unlock()
		if logSkips && skipReason != "" && isRunningForLog {
			e.cfg.Logger.Info("skipping session from update resume plan", "phase", "prepare_runtime", "sessionId", sessionID, "reason", skipReason)
		}
	}

	eligible := make([]string, 0, len(candidateIDs))
	for _, sessionID := range candidateIDs {
		sess, err := e.store.GetSession(ctx, sessionID)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				skippedReasons["deleted"]++
				if logSkips {
					e.cfg.Logger.Info("skipping session from update resume plan", "phase", "prepare_store", "sessionId", sessionID, "reason", "deleted")
				}
				continue
			}
			return updateResumeInspection{}, fmt.Errorf("load session %s for update resume plan: %w", sessionID, err)
		}
		if reason := updateResumeSessionSkipReason(sess, domain.SessionStatusRunning); reason != "" {
			skippedReasons[reason]++
			if logSkips {
				e.cfg.Logger.Info("skipping session from update resume plan", "phase", "prepare_store", "sessionId", sessionID, "reason", reason)
			}
			continue
		}
		if _, hasDriver := e.drivers[sess.Harness]; !hasDriver {
			skippedReasons["driver_unavailable"]++
			if logSkips {
				e.cfg.Logger.Info("skipping session from update resume plan", "phase", "prepare_store", "sessionId", sessionID, "reason", "driver_unavailable", "harness", sess.Harness)
			}
			continue
		}
		hasPending, err := e.sessionHasPendingOrUncertainDelivery(ctx, sessionID)
		if err != nil {
			return updateResumeInspection{}, fmt.Errorf("check pending deliveries for session %s: %w", sessionID, err)
		}
		if hasPending {
			skippedReasons["pending_or_uncertain_delivery"]++
			if logSkips {
				e.cfg.Logger.Info("skipping session from update resume plan", "phase", "prepare_store", "sessionId", sessionID, "reason", "pending_or_uncertain_delivery")
			}
			continue
		}
		eligible = append(eligible, sessionID)
	}
	slices.Sort(eligible)

	return updateResumeInspection{
		eligibleIDs:    eligible,
		skippedReasons: skippedReasons,
		stopTargets:    stopTargets,
	}, nil
}

func (e *Engine) autoResumeOnUpdateEnabled() bool {
	e.nodeSettingsMu.RLock()
	upd := e.nodeSettings.Updates
	e.nodeSettingsMu.RUnlock()
	if upd != nil && upd.AutoResumeOnUpdate != nil {
		return *upd.AutoResumeOnUpdate
	}
	return true
}

// CountUpdateActivity counts non-deleted local sessions grouped by update-relevant status
// and includes an honest auto-resume eligibility breakdown using the same checks as PrepareUpdateRestart.
func (e *Engine) CountUpdateActivity(ctx context.Context) (domain.UpdateActivity, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if e.updateActivityStore == nil {
		active, err := e.store.CountActiveSessions(ctx)
		if err != nil {
			return domain.UpdateActivity{}, err
		}
		return domain.UpdateActivity{OtherBlockingSessions: active}, nil
	}

	act, err := e.updateActivityStore.CountUpdateActivity(ctx)
	if err != nil {
		return domain.UpdateActivity{}, err
	}

	if !e.autoResumeOnUpdateEnabled() {
		zero := 0
		act.ResumableSessions = &zero
		if act.RunningSessions > 0 {
			act.NonResumableReasons = map[string]int{
				"auto_resume_disabled": act.RunningSessions,
			}
		}
		return act, nil
	}

	plan, err := e.inspectUpdateResumePlan(ctx, false)
	if err != nil {
		e.cfg.Logger.Warn("inspect update resume eligibility for activity preview", "err", err)
		return act, nil
	}

	resumable := len(plan.eligibleIDs)
	if resumable > act.RunningSessions {
		resumable = act.RunningSessions
	}
	act.ResumableSessions = &resumable

	nonResumable := act.RunningSessions - resumable
	if nonResumable > 0 {
		keys := make([]string, 0, len(plan.skippedReasons))
		for k := range plan.skippedReasons {
			keys = append(keys, k)
		}
		slices.Sort(keys)

		reasons := make(map[string]int, len(keys)+1)
		explained := 0
		for _, reason := range keys {
			count := plan.skippedReasons[reason]
			if count <= 0 || explained >= nonResumable {
				continue
			}
			take := min(count, nonResumable-explained)
			reasons[reason] = take
			explained += take
		}
		if missing := nonResumable - explained; missing > 0 {
			reasons["no_active_runtime"] += missing
		}
		if len(reasons) > 0 {
			act.NonResumableReasons = reasons
		}
	}
	return act, nil
}

// PrepareUpdateRestart temporarily freezes new work admission, verifies and atomically persists
// strictly eligible running sessions into <dataDir>/update-resume.json (or removes any stale plan),
// and only after persistence succeeds sends a graceful StopTurn to active driver turns so CLIs flush
// transcripts before Shutdown terminates their process groups. If inspection or plan persistence fails,
// only the temporary update freeze is lifted (preserving any concurrent Shutdown) and zero turns are stopped.
func (e *Engine) PrepareUpdateRestart(ctx context.Context, targetCommit string) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// Freeze new direct sends, launches, steers, and queue dispatches before snapshotting
	// so StopTurn completion cannot start queued messages right before teardown.
	e.commitPublishMu.Lock()
	e.stateMu.Lock()
	if e.shuttingDown {
		e.stateMu.Unlock()
		e.commitPublishMu.Unlock()
		return fmt.Errorf("%w: engine is shutting down", domain.ErrConflict)
	}
	if e.updateRestartFrozen {
		e.stateMu.Unlock()
		e.commitPublishMu.Unlock()
		return fmt.Errorf("%w: update restart preparation is already in progress", domain.ErrConflict)
	}
	e.updateRestartFrozen = true
	e.stateMu.Unlock()
	e.commitPublishMu.Unlock()

	unfreeze := func() {
		e.commitPublishMu.Lock()
		e.stateMu.Lock()
		e.updateRestartFrozen = false
		e.stateMu.Unlock()
		e.commitPublishMu.Unlock()
	}

	if err := ctx.Err(); err != nil {
		unfreeze()
		return err
	}

	plan, err := e.inspectUpdateResumePlan(ctx, true)
	if err != nil {
		unfreeze()
		return err
	}
	if !e.autoResumeOnUpdateEnabled() {
		plan.eligibleIDs = nil
	}

	if e.cfg.DataDir != "" {
		planPath := filepath.Join(e.cfg.DataDir, updateResumeFileName)
		var writeErr error
		if len(plan.eligibleIDs) > 0 {
			now := time.Now().UTC()
			writeErr = writeUpdateResumePlanAtomic(e.cfg.DataDir, planPath, updateResumePlan{
				TargetCommit: strings.TrimSpace(targetCommit),
				CreatedAt:    now,
				ExpiresAt:    now.Add(updateResumePlanTTL),
				SessionIDs:   plan.eligibleIDs,
			})
		} else {
			if rmErr := os.Remove(planPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				writeErr = fmt.Errorf("remove stale update resume plan: %w", rmErr)
			}
		}
		if writeErr != nil {
			unfreeze()
			return writeErr
		}
	}

	if len(plan.stopTargets) > 0 {
		graceCtx, cancel := context.WithTimeout(ctx, updateRestartStopTurnTimeout)
		defer cancel()
		var wg sync.WaitGroup
		for _, ds := range plan.stopTargets {
			wg.Add(1)
			go func(driver domain.DriverSession) {
				defer wg.Done()
				_ = driver.StopTurn(graceCtx)
			}(ds)
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-graceCtx.Done():
		}
	}

	return nil
}

// loadAndFilterUpdateResumePlan consumes the one-shot update-resume.json file before
// MarkInflightUncertain runs, filtering out sessions whose pre-recovery persisted status
// was not running or interrupted (e.g. stopping or waiting_input, which recovery collapses
// to interrupted).
func (e *Engine) loadAndFilterUpdateResumePlan(ctx context.Context) ([]string, error) {
	if e.cfg.DataDir == "" {
		return nil, nil
	}
	planPath := filepath.Join(e.cfg.DataDir, updateResumeFileName)
	raw, err := os.ReadFile(planPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read update resume plan: %w", err)
	}
	// Delete immediately (one-shot) before parsing or dispatching to prevent crash loops.
	if rmErr := os.Remove(planPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		e.cfg.Logger.Warn("remove update resume plan", "path", planPath, "err", rmErr)
	}

	var plan updateResumePlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return nil, fmt.Errorf("parse update resume plan: %w", err)
	}
	now := time.Now().UTC()
	if plan.ExpiresAt.IsZero() || now.After(plan.ExpiresAt) {
		e.cfg.Logger.Info("ignoring update resume plan", "reason", "expired", "expiresAt", plan.ExpiresAt, "sessions", len(plan.SessionIDs))
		return nil, nil
	}
	buildCommit := strings.TrimSpace(e.cfg.BuildCommit)
	if isHexSHA40(buildCommit) && !strings.EqualFold(strings.TrimSpace(plan.TargetCommit), buildCommit) {
		e.cfg.Logger.Info("ignoring update resume plan", "reason", "commit_mismatch", "targetCommit", plan.TargetCommit, "buildCommit", buildCommit, "sessions", len(plan.SessionIDs))
		return nil, nil
	}

	seen := make(map[string]struct{}, len(plan.SessionIDs))
	candidates := make([]string, 0, len(plan.SessionIDs))
	for _, rawID := range plan.SessionIDs {
		sessionID := strings.TrimSpace(rawID)
		if sessionID == "" {
			continue
		}
		if _, dup := seen[sessionID]; dup {
			continue
		}
		seen[sessionID] = struct{}{}

		sess, err := e.store.GetSession(ctx, sessionID)
		if err != nil {
			e.cfg.Logger.Info("skipping session from update resume plan", "phase", "load_plan", "sessionId", sessionID, "reason", "load_session_failed", "err", err)
			continue
		}
		if reason := updateResumeSessionSkipReason(sess, domain.SessionStatusInterrupted, domain.SessionStatusRunning); reason != "" {
			e.cfg.Logger.Info("skipping session from update resume plan", "phase", "load_plan", "sessionId", sessionID, "reason", reason)
			continue
		}
		candidates = append(candidates, sessionID)
	}
	return candidates, nil
}

func (e *Engine) resumeUpdatedSessionsOnStart(ctx context.Context, sessionIDs []string) {
	for _, sessionID := range sessionIDs {
		e.resumeSingleUpdatedSession(ctx, sessionID)
	}
}

func (e *Engine) resumeSingleUpdatedSession(ctx context.Context, sessionID string) {
	e.dispatchSystemResumeTurn(
		ctx,
		sessionID,
		"resume_start",
		"update-resume-",
		updateResumePromptText,
		domain.SessionStatusInterrupted,
	)
}

// prepareReservedSystemResumeLocked validates store eligibility, persists the system resume
// direct-input lease, publishes its stream event, and admits the background worker.
// Caller MUST hold commitPublishMu with rt.turnActive=true and rt.turnID=turnID already reserved.
// Returns nil without releasing rt's turn reservation if the resume cannot proceed.
func (e *Engine) prepareReservedSystemResumeLocked(
	ctx context.Context,
	sessionID string,
	rt *sessionRuntime,
	stopGen uint64,
	turnID string,
	wasPaused bool,
	logPhase string,
	commandPrefix string,
	promptText string,
	allowedStatuses ...domain.SessionStatus,
) *directSendWork {
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "load_session_failed", "err", err)
		return nil
	}
	if reason := updateResumeSessionSkipReason(sess, allowedStatuses...); reason != "" {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", reason)
		return nil
	}
	if _, hasDriver := e.drivers[sess.Harness]; !hasDriver {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "driver_unavailable", "harness", sess.Harness)
		return nil
	}
	hasPending, err := e.sessionHasPendingOrUncertainDelivery(ctx, sessionID)
	if err != nil {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "check_pending_delivery_failed", "err", err)
		return nil
	}
	if hasPending {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "pending_or_uncertain_delivery")
		return nil
	}

	commandID := commandPrefix + turnID
	cmd := domain.SubmitInputCmd{
		CommandID: commandID,
		SessionID: sessionID,
		Mode:      domain.InputModeSend,
		Text:      promptText,
		Origin:    domain.MessageOriginUpdateResume,
	}
	bodyHash, err := cmd.RequestBodyHash()
	if err != nil {
		return nil
	}

	rt.mu.Lock()
	current := !e.isAdmissionClosed() && !rt.deleted && !rt.stopping && rt.stopGen == stopGen &&
		rt.turnActive && rt.turnID == turnID
	rt.mu.Unlock()
	if !current {
		return nil
	}

	attemptID := newID()
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: commandID,
		BodyHash:  bodyHash,
		SessionID: sessionID,
		StreamID:  rootStreamID(sessionID),
		TurnID:    turnID,
		AttemptID: attemptID,
		Mode:      domain.InputModeSend,
		Text:      promptText,
		Origin:    domain.MessageOriginUpdateResume,
	})
	if err != nil {
		e.cfg.Logger.Warn("persist system resume turn", "phase", logPhase, "sessionId", sessionID, "err", err)
		return nil
	}

	rt.mu.Lock()
	rt.recordedTurnID = turnID
	rt.mu.Unlock()
	if lease.Event != nil {
		e.publishSessionAndShell(*lease.Event)
	}

	if !e.admitWorker() {
		return nil
	}
	return &directSendWork{
		cmd:       cmd,
		session:   sess,
		rt:        rt,
		stopGen:   stopGen,
		turnID:    turnID,
		paused:    wasPaused,
		attemptID: lease.Attempt.AttemptID,
	}
}

func (e *Engine) dispatchSystemResumeTurn(
	ctx context.Context,
	sessionID string,
	logPhase string,
	commandPrefix string,
	promptText string,
	allowedStatuses ...domain.SessionStatus,
) bool {
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "load_session_failed", "err", err)
		return false
	}
	if reason := updateResumeSessionSkipReason(sess, allowedStatuses...); reason != "" {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", reason)
		return false
	}
	if _, hasDriver := e.drivers[sess.Harness]; !hasDriver {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "driver_unavailable", "harness", sess.Harness)
		return false
	}
	hasPending, err := e.sessionHasPendingOrUncertainDelivery(ctx, sessionID)
	if err != nil {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "check_pending_delivery_failed", "err", err)
		return false
	}
	if hasPending {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "pending_or_uncertain_delivery")
		return false
	}

	rt, target := e.snapshotDirectInputTarget(sessionID)
	turnID := newID()
	wasPaused := false
	_, reserved, err := e.tryReserveDirectSendTurn(sess, &rt, target.stopGen, turnID, &wasPaused)
	if err != nil || !reserved {
		e.cfg.Logger.Info("skipping session from system resume", "phase", logPhase, "sessionId", sessionID, "reason", "reserve_turn_failed", "reserved", reserved, "err", err)
		return false
	}

	e.commitPublishMu.Lock()
	work := e.prepareReservedSystemResumeLocked(
		ctx,
		sessionID,
		rt,
		target.stopGen,
		turnID,
		wasPaused,
		logPhase,
		commandPrefix,
		promptText,
		allowedStatuses...,
	)
	e.commitPublishMu.Unlock()
	if work == nil {
		rt.releaseTurn(turnID)
		return false
	}

	w := *work
	go func() {
		defer e.wg.Done()
		if _, err := e.runDirectSend(e.baseCtx, w); err != nil && !errors.Is(err, domain.ErrLaunchSuperseded) {
			e.cfg.Logger.Warn("dispatch system resume turn", "phase", logPhase, "sessionId", sessionID, "err", err)
		}
	}()
	return true
}

func (e *Engine) sessionHasPendingOrUncertainDelivery(ctx context.Context, sessionID string) (bool, error) {
	if e.updateActivityStore == nil {
		return false, nil
	}
	return e.updateActivityStore.SessionHasPendingOrUncertainDelivery(ctx, sessionID)
}

func updateResumeRuntimeSkipReasonLocked(rt *sessionRuntime) string {
	switch {
	case rt.deleted:
		return "deleted"
	case rt.stopping:
		return "stopping"
	case len(rt.openDialogs) > 0:
		return "open_dialog"
	case rt.status != domain.SessionStatusRunning:
		return "status_" + string(rt.status)
	case !rt.turnActive || rt.turnID == "":
		return "no_active_turn"
	case rt.turnID != rt.recordedTurnID:
		return "unrecorded_turn"
	default:
		return ""
	}
}

// updateResumeSessionSkipReason checks persisted session eligibility for update auto-resume.
// QueuePaused is intentionally NOT a disqualifier: it pauses automatic queue dispatch,
// whereas an already-running turn should resume while keeping any paused queue intact.
func updateResumeSessionSkipReason(sess domain.Session, allowedStatuses ...domain.SessionStatus) string {
	switch {
	case sess.DeletedAt != nil:
		return "deleted"
	case sess.Kind == domain.SessionKindSubagent:
		return "subagent"
	case sess.ArchivedAt != nil:
		return "archived"
	case !slices.Contains(allowedStatuses, sess.Status):
		return "status_" + string(sess.Status)
	case sess.HasUncertain:
		return "has_uncertain"
	case strings.TrimSpace(sess.NativeSessionID) == "":
		return "empty_native_session_id"
	default:
		return ""
	}
}

func writeUpdateResumePlanAtomic(dataDir, targetPath string, plan updateResumePlan) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory for update resume plan: %w", err)
	}
	raw, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal update resume plan: %w", err)
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(dataDir, ".update-resume-*.json")
	if err != nil {
		return fmt.Errorf("create temp update resume plan: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("rename update resume plan: %w", err)
	}
	cleanup = false
	return nil
}

func isHexSHA40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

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

// CountUpdateActivity counts non-deleted local sessions grouped by update-relevant status.
func (e *Engine) CountUpdateActivity(ctx context.Context) (domain.UpdateActivity, error) {
	if e.updateActivityStore != nil {
		return e.updateActivityStore.CountUpdateActivity(ctx)
	}
	active, err := e.store.CountActiveSessions(ctx)
	if err != nil {
		return domain.UpdateActivity{}, err
	}
	return domain.UpdateActivity{OtherBlockingSessions: active}, nil
}

// PrepareUpdateRestart freezes new work admission, records strictly eligible running
// sessions into <dataDir>/update-resume.json, and sends a graceful StopTurn to active
// driver turns so CLIs flush transcripts before Shutdown terminates their process groups.
func (e *Engine) PrepareUpdateRestart(ctx context.Context, targetCommit string) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// Freeze new direct sends, launches, steers, and queue dispatches before snapshotting
	// so StopTurn completion cannot start queued messages right before teardown.
	e.commitPublishMu.Lock()
	e.stateMu.Lock()
	e.shuttingDown = true
	e.stateMu.Unlock()
	e.commitPublishMu.Unlock()

	e.sessionsMu.Lock()
	runtimes := make([]*sessionRuntime, 0, len(e.sessions))
	for _, rt := range e.sessions {
		runtimes = append(runtimes, rt)
	}
	e.sessionsMu.Unlock()

	var (
		candidateIDs []string
		stopTargets  []domain.DriverSession
	)
	for _, rt := range runtimes {
		rt.mu.Lock()
		eligibleRuntime := rt.turnActive &&
			rt.turnID != "" &&
			rt.turnID == rt.recordedTurnID &&
			rt.status == domain.SessionStatusRunning &&
			!rt.stopping &&
			!rt.deleted &&
			!rt.queuePaused &&
			len(rt.openDialogs) == 0
		if eligibleRuntime {
			candidateIDs = append(candidateIDs, rt.sessionID)
		}
		if rt.driverSession != nil && (rt.turnActive || rt.status == domain.SessionStatusRunning || rt.status == domain.SessionStatusWaitingInput) {
			stopTargets = append(stopTargets, rt.driverSession)
		}
		rt.mu.Unlock()
	}

	eligible := make([]string, 0, len(candidateIDs))
	for _, sessionID := range candidateIDs {
		sess, err := e.store.GetSession(ctx, sessionID)
		if err != nil {
			continue
		}
		if sess.DeletedAt != nil ||
			sess.ArchivedAt != nil ||
			sess.Status != domain.SessionStatusRunning ||
			sess.QueuePaused ||
			sess.HasUncertain ||
			strings.TrimSpace(sess.NativeSessionID) == "" {
			continue
		}
		hasPending, err := e.sessionHasPendingOrUncertainDelivery(ctx, sessionID)
		if err != nil || hasPending {
			continue
		}
		eligible = append(eligible, sessionID)
	}
	slices.Sort(eligible)

	var writeErr error
	if e.cfg.DataDir != "" {
		planPath := filepath.Join(e.cfg.DataDir, updateResumeFileName)
		if len(eligible) > 0 {
			now := time.Now().UTC()
			writeErr = writeUpdateResumePlanAtomic(e.cfg.DataDir, planPath, updateResumePlan{
				TargetCommit: strings.TrimSpace(targetCommit),
				CreatedAt:    now,
				ExpiresAt:    now.Add(updateResumePlanTTL),
				SessionIDs:   eligible,
			})
		} else {
			if err := os.Remove(planPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				writeErr = fmt.Errorf("remove stale update resume plan: %w", err)
			}
		}
	}

	if len(stopTargets) > 0 {
		graceCtx, cancel := context.WithTimeout(ctx, updateRestartStopTurnTimeout)
		defer cancel()
		var wg sync.WaitGroup
		for _, ds := range stopTargets {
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

	return writeErr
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
		return nil, nil
	}
	buildCommit := strings.TrimSpace(e.cfg.BuildCommit)
	if isHexSHA40(buildCommit) && !strings.EqualFold(strings.TrimSpace(plan.TargetCommit), buildCommit) {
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
			continue
		}
		if (sess.Status != domain.SessionStatusInterrupted && sess.Status != domain.SessionStatusRunning) ||
			sess.DeletedAt != nil ||
			sess.ArchivedAt != nil ||
			sess.QueuePaused ||
			sess.HasUncertain ||
			strings.TrimSpace(sess.NativeSessionID) == "" {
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
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return
	}
	if sess.Status != domain.SessionStatusInterrupted ||
		sess.DeletedAt != nil ||
		sess.ArchivedAt != nil ||
		sess.QueuePaused ||
		sess.HasUncertain ||
		strings.TrimSpace(sess.NativeSessionID) == "" {
		return
	}
	if _, hasDriver := e.drivers[sess.Harness]; !hasDriver {
		return
	}
	hasPending, err := e.sessionHasPendingOrUncertainDelivery(ctx, sessionID)
	if err != nil || hasPending {
		return
	}

	rt, target := e.snapshotDirectInputTarget(sessionID)
	turnID := newID()
	wasPaused := false
	_, reserved, err := e.tryReserveDirectSendTurn(sess, &rt, target.stopGen, turnID, &wasPaused)
	if err != nil || !reserved {
		return
	}

	commandID := "update-resume-" + turnID
	cmd := domain.SubmitInputCmd{
		CommandID: commandID,
		SessionID: sessionID,
		Mode:      domain.InputModeSend,
		Text:      updateResumePromptText,
		Origin:    domain.MessageOriginUpdateResume,
	}
	bodyHash, err := cmd.RequestBodyHash()
	if err != nil {
		rt.releaseTurn(turnID)
		return
	}

	attemptID := newID()
	e.commitPublishMu.Lock()
	rt.mu.Lock()
	current := !e.isShuttingDown() && !rt.deleted && !rt.stopping && rt.stopGen == target.stopGen &&
		rt.turnActive && rt.turnID == turnID
	rt.mu.Unlock()
	if !current {
		e.commitPublishMu.Unlock()
		rt.releaseTurn(turnID)
		return
	}

	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: commandID,
		BodyHash:  bodyHash,
		SessionID: sessionID,
		StreamID:  rootStreamID(sessionID),
		TurnID:    turnID,
		AttemptID: attemptID,
		Mode:      domain.InputModeSend,
		Text:      updateResumePromptText,
		Origin:    domain.MessageOriginUpdateResume,
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		rt.releaseTurn(turnID)
		e.cfg.Logger.Warn("persist update resume turn", "sessionId", sessionID, "err", err)
		return
	}

	rt.mu.Lock()
	rt.recordedTurnID = turnID
	rt.mu.Unlock()
	if lease.Event != nil {
		e.publishSessionAndShell(*lease.Event)
	}

	work := directSendWork{
		cmd:       cmd,
		session:   sess,
		rt:        rt,
		stopGen:   target.stopGen,
		turnID:    turnID,
		paused:    wasPaused,
		attemptID: lease.Attempt.AttemptID,
	}
	if !e.admitWorker() {
		e.commitPublishMu.Unlock()
		rt.releaseTurn(turnID)
		return
	}
	e.commitPublishMu.Unlock()

	go func() {
		defer e.wg.Done()
		if _, err := e.runDirectSend(e.baseCtx, work); err != nil && !errors.Is(err, domain.ErrLaunchSuperseded) {
			e.cfg.Logger.Warn("dispatch update resume turn", "sessionId", sessionID, "err", err)
		}
	}()
}

func (e *Engine) sessionHasPendingOrUncertainDelivery(ctx context.Context, sessionID string) (bool, error) {
	if e.updateActivityStore == nil {
		return false, nil
	}
	return e.updateActivityStore.SessionHasPendingOrUncertainDelivery(ctx, sessionID)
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

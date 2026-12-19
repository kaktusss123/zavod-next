package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) CreateSession(ctx context.Context, cmd domain.CreateSessionCmd) (domain.CreateSessionResult, error) {
	if cmd.CommandID == "" {
		cmd.CommandID = newID()
	}
	if cmd.Kind != "" && cmd.Kind != domain.SessionKindUser && cmd.Kind != domain.SessionKindSubagent {
		return domain.CreateSessionResult{}, fmt.Errorf("%w: unsupported session kind %q", domain.ErrBadRequest, cmd.Kind)
	}
	if cmd.Task != nil {
		normalized, err := domain.NormalizeSessionTask(cmd.Task)
		if err != nil {
			return domain.CreateSessionResult{}, err
		}
		cmd.Task = normalized
	}
	if cmd.BodyHash == "" {
		var hashKind domain.SessionKind
		if cmd.Kind != "" && cmd.Kind != domain.SessionKindUser {
			hashKind = cmd.Kind
		}
		cmd.BodyHash = computeBodyHash(struct {
			Title           string
			TitleManual     bool `json:",omitempty"`
			Harness         string
			ModelID         string
			ThinkingLevel   string
			ServiceTier     string `json:",omitempty"`
			PermissionMode  string
			ProjectPaths    []string
			WorktreeBranch  string              `json:",omitempty"`
			Task            *domain.SessionTask `json:",omitempty"`
			Kind            domain.SessionKind  `json:",omitempty"`
			ParentNodeID    string              `json:",omitempty"`
			ParentSessionID string              `json:",omitempty"`
			SubagentDepth   int                 `json:",omitempty"`
			domain.SessionGitOptions
		}{
			Title:             cmd.Title,
			TitleManual:       cmd.TitleManual,
			Harness:           cmd.Harness,
			ModelID:           cmd.ModelID,
			ThinkingLevel:     cmd.ThinkingLevel,
			ServiceTier:       cmd.ServiceTier,
			PermissionMode:    cmd.PermissionMode,
			ProjectPaths:      cmd.ProjectPaths,
			WorktreeBranch:    strings.TrimSpace(cmd.WorktreeBranch),
			Task:              cmd.Task,
			Kind:              hashKind,
			ParentNodeID:      cmd.ParentNodeID,
			ParentSessionID:   cmd.ParentSessionID,
			SubagentDepth:     cmd.SubagentDepth,
			SessionGitOptions: cmd.SessionGitOptions,
		})
	}
	// Create command IDs are scoped to the node. Inputs always have a
	// nonempty session ID and use the same gate with a session scope.
	finishIntake, err := e.claimInputIntake(ctx, inputIntakeKey{commandID: cmd.CommandID})
	if err != nil {
		return domain.CreateSessionResult{}, err
	}
	defer finishIntake()

	replay, err := e.store.LookupCreateReplay(ctx, cmd.CommandID, cmd.BodyHash)
	if err != nil {
		return domain.CreateSessionResult{}, err
	}
	if replay != nil {
		finishIntake()
		e.syncAgentManifest(replay.Session.ID)
		return *replay, nil
	}

	if cmd.Harness == "" {
		return domain.CreateSessionResult{}, fmt.Errorf("%w: harness is required", domain.ErrBadRequest)
	}
	if len(e.drivers) > 0 {
		if _, ok := e.drivers[cmd.Harness]; !ok {
			return domain.CreateSessionResult{}, fmt.Errorf("%w: unknown harness %q", domain.ErrUnsupportedCapability, cmd.Harness)
		}
	}
	if cmd.SessionID == "" {
		cmd.SessionID = newID()
	}

	var paths map[string]string
	if cmd.RequiresGitPreparation() {
		if len(cmd.ProjectPaths) == 0 || len(cmd.Projects) > 0 {
			return domain.CreateSessionResult{}, fmt.Errorf("%w: expected selected project paths", domain.ErrBadRequest)
		}
		paths = make(map[string]string, len(cmd.ProjectPaths))
	}
	if len(cmd.ProjectPaths) > 0 {
		if e.workspace == nil {
			return domain.CreateSessionResult{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
		}
		projects, err := e.resolveCreateProjects(cmd.Projects, cmd.ProjectPaths, paths)
		if err != nil {
			return domain.CreateSessionResult{}, err
		}
		cmd.Projects = projects
	}

	if cmd.WorkspaceDir == "" && e.workspace != nil {
		dir, err := e.workspace.EnsureSessionDir(cmd.SessionID)
		if err != nil {
			return domain.CreateSessionResult{}, err
		}
		cmd.WorkspaceDir = dir
	}

	var rollbackWorktrees func()
	branch := strings.TrimSpace(cmd.WorktreeBranch)
	if cmd.RequiresGitPreparation() {
		prepared, rollback, err := e.prepareSessionProjects(ctx, cmd, branch, paths)
		if err != nil {
			return domain.CreateSessionResult{}, err
		}
		cmd.Projects, rollbackWorktrees = prepared, rollback
	} else if branch != "" {
		creator, ok := e.workspace.(sessionWorktreeCreator)
		if !ok {
			return domain.CreateSessionResult{}, fmt.Errorf("%w: workspace does not support session worktrees", domain.ErrBadRequest)
		}
		wtProjects, rollback, err := creator.CreateSessionWorktrees(ctx, cmd.WorkspaceDir, cmd.Projects, branch)
		if err != nil {
			return domain.CreateSessionResult{}, err
		}
		cmd.Projects = wtProjects
		rollbackWorktrees = rollback
	}

	e.commitPublishMu.Lock()
	res, err := e.store.CreateSession(ctx, cmd)
	if err != nil {
		e.commitPublishMu.Unlock()
		if rollbackWorktrees != nil {
			rollbackWorktrees()
		}
		return domain.CreateSessionResult{}, err
	}

	if res.Created {
		rt := e.getOrCreateRuntime(res.Session.ID)
		rt.mu.Lock()
		rt.initialized = true
		rt.kind = res.Session.Kind
		rt.status = res.Session.Status
		rt.queuePaused = res.Session.QueuePaused
		rt.deleted = false
		rt.titleManual = cmd.TitleManual
		rt.mu.Unlock()

		if res.Event != nil {
			e.publishSessionAndShell(*res.Event)
		}
	}
	e.commitPublishMu.Unlock()

	if !res.Created && rollbackWorktrees != nil {
		rollbackWorktrees()
	}

	finishIntake()
	e.syncAgentManifest(res.Session.ID)
	return res, nil
}

// Resolve overrides only against validated selections. Keep the original paths
// for reporting failures to the draft, which may have selected a symlink.
func (e *Engine) prepareSessionProjects(ctx context.Context, cmd domain.CreateSessionCmd, branch string, paths map[string]string) ([]domain.ProjectRef, func(), error) {
	preparer, ok := e.workspace.(sessionProjectPreparer)
	if !ok {
		return nil, nil, domain.ErrUnsupportedCapability
	}
	opts := domain.SessionGitOptions{SyncRepos: cmd.SyncRepos, BaseByProject: make(map[string]string, len(cmd.BaseByProject))}
	for path, base := range cmd.BaseByProject {
		canonical, selected := paths[path]
		if !selected || base == "" {
			return nil, nil, fmt.Errorf("%w: invalid project base selection", domain.ErrBadRequest)
		}
		if (branch == "" && (!cmd.SyncRepos || base != "skip")) || (branch != "" && base == "skip") {
			return nil, nil, fmt.Errorf("%w: incompatible base and session mode", domain.ErrBadRequest)
		}
		if previous, found := opts.BaseByProject[canonical]; found && previous != base {
			return nil, nil, fmt.Errorf("%w: conflicting bases for the same project", domain.ErrBadRequest)
		}
		opts.BaseByProject[canonical] = base
	}
	prepareCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	prepared, rollback, err := preparer.PrepareSessionProjects(prepareCtx, cmd.WorkspaceDir, cmd.Projects, branch, opts)
	var failure *domain.ProjectPreparationError
	if !errors.As(err, &failure) {
		return prepared, rollback, err
	}
	original := func(canonical string) string {
		for _, path := range cmd.ProjectPaths {
			if paths[path] == canonical {
				return path
			}
		}
		return canonical
	}
	failure.Path = original(failure.Path)
	for idx, path := range failure.Updated {
		failure.Updated[idx] = original(path)
	}
	return nil, nil, failure
}

// resolveCreateProjects canonicalizes and deduplicates rawPaths against existing
// projects, then disambiguates colliding logical names on newly added refs with
// deterministic numeric suffixes while preserving order and non-colliding names.
func (e *Engine) resolveCreateProjects(existing []domain.ProjectRef, rawPaths []string, paths map[string]string) ([]domain.ProjectRef, error) {
	seenPaths := make(map[string]struct{}, len(existing)+len(rawPaths))
	for _, p := range existing {
		seenPaths[p.CanonicalPath] = struct{}{}
	}

	newRefs := make([]domain.ProjectRef, 0, len(rawPaths))
	for _, rawPath := range rawPaths {
		ref, err := e.workspace.CanonicalizeProject(rawPath)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return nil, fmt.Errorf("%w: project directory does not exist", domain.ErrBadRequest)
			}
			return nil, err
		}
		if paths != nil {
			paths[rawPath] = ref.CanonicalPath
		}
		if _, dup := seenPaths[ref.CanonicalPath]; dup {
			continue
		}
		seenPaths[ref.CanonicalPath] = struct{}{}
		newRefs = append(newRefs, ref)
	}
	if len(newRefs) == 0 {
		return existing, nil
	}

	taken := make(map[string]struct{}, len(existing)+len(newRefs))
	reserved := make(map[string]struct{}, len(newRefs))
	for _, p := range existing {
		taken[p.Name] = struct{}{}
	}
	for _, ref := range newRefs {
		reserved[ref.Name] = struct{}{}
	}

	out := make([]domain.ProjectRef, 0, len(existing)+len(newRefs))
	out = append(out, existing...)
	for _, ref := range newRefs {
		ref.Name = domain.PickFreeProjectName(ref.Name, taken, reserved)
		taken[ref.Name] = struct{}{}
		out = append(out, ref)
	}
	return out, nil
}

func (e *Engine) LookupCreateReceipt(ctx context.Context, commandID string) (string, error) {
	if strings.TrimSpace(commandID) == "" {
		return "", fmt.Errorf("%w: commandId is required", domain.ErrBadRequest)
	}
	return e.store.LookupCreateReceipt(ctx, commandID)
}

func (e *Engine) PatchSession(ctx context.Context, cmd domain.PatchSessionCmd) (domain.Session, error) {
	if err := cmd.Validate(); err != nil {
		return domain.Session{}, err
	}
	e.commitPublishMu.Lock()

	if domain.IsAgent(ctx) || cmd.ModelID != nil || cmd.ThinkingLevel != nil || cmd.ServiceTier != nil || cmd.PermissionMode != nil {
		s, err := e.store.GetSession(ctx, cmd.SessionID)
		if err != nil || s.Analysis != nil {
			e.commitPublishMu.Unlock()
			if err != nil {
				return domain.Session{}, err
			}
			return domain.Session{}, domain.ErrForbidden
		}
	}
	if cmd.MutatesArchive() {
		if existing, gErr := e.store.GetSession(ctx, cmd.SessionID); gErr == nil && existing.Kind == domain.SessionKindSubagent {
			e.commitPublishMu.Unlock()
			return domain.Session{}, fmt.Errorf("%w: subagent sessions cannot be archived", domain.ErrBadRequest)
		}
	}

	if cmd.IsArchiveHide() {
		if reason, blocked := e.liveArchiveBlockReasonLocked(cmd.SessionID); blocked {
			e.commitPublishMu.Unlock()
			return domain.Session{}, fmt.Errorf("%w: session cannot be archived while %s", domain.ErrConflict, reason)
		}
	}

	sess, ev, err := e.store.PatchSession(ctx, cmd)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.Session{}, err
	}
	if cmd.MutatesArchive() {
		e.setArchiveReleaseLocked(cmd.SessionID, sess.ArchivedAt != nil)
	}

	var (
		liveRT             *sessionRuntime
		liveDS             domain.DriverSession
		autoRenameCancel   context.CancelFunc
		manualRenameCancel context.CancelFunc
	)
	if cmd.Title != nil {
		rt := e.getOrCreateRuntime(cmd.SessionID)
		rt.mu.Lock()
		wasGenerating := rt.titleGeneratingLocked()
		rt.titleManual = true
		rt.autoRenameTriggered = true
		rt.autoRenameInFlight = false
		rt.manualRenameInFlight = false
		rt.manualRenameGen++
		autoRenameCancel = rt.autoRenameCancel
		rt.autoRenameCancel = nil
		manualRenameCancel = rt.manualRenameCancel
		rt.manualRenameCancel = nil
		rt.autoRenameGen++
		if wasGenerating && !rt.titleGeneratingLocked() {
			e.publishTitleState(cmd.SessionID, false)
		}
		rt.mu.Unlock()
	}
	sess.SandboxRestartRequired = e.isSandboxRestartRequired(cmd.SessionID)
	sess.TitleGenerating = e.isTitleGenerating(cmd.SessionID)
	e.publishSessionAndShell(ev)
	if cmd.MutatesArchive() && sess.ArchivedAt == nil {
		e.wakeSchedules()
	}
	if cmd.Snooze != nil && cmd.Snooze.Mode == domain.SessionSnoozeModeTimed {
		e.notifySnoozeSchedule()
	}
	if cmd.PermissionMode != nil && strings.TrimSpace(*cmd.PermissionMode) != "" {
		e.sessionsMu.Lock()
		if rt := e.sessions[cmd.SessionID]; rt != nil {
			rt.mu.Lock()
			if !rt.deleted && !rt.stopping && rt.driverSession != nil {
				if _, ok := rt.driverSession.(domain.LivePermissionModeSession); ok {
					liveRT = rt
					liveDS = rt.driverSession
				}
			}
			rt.mu.Unlock()
		}
		e.sessionsMu.Unlock()
	}
	e.commitPublishMu.Unlock()

	if autoRenameCancel != nil {
		autoRenameCancel()
	}
	if manualRenameCancel != nil {
		manualRenameCancel()
	}
	if cmd.TaskPatch != nil {
		e.syncAgentManifest(cmd.SessionID)
	}
	if liveRT != nil && liveDS != nil {
		e.syncLivePermissionMode(ctx, liveRT, liveDS)
	}
	return sess, nil
}

// syncLivePermissionMode pushes the latest persisted permission mode to a live
// driver session that supports in-place mode switching. Caller must not hold
// commitPublishMu, sessionsMu, or rt.mu.
func (e *Engine) syncLivePermissionMode(ctx context.Context, rt *sessionRuntime, ds domain.DriverSession) {
	setter, ok := ds.(domain.LivePermissionModeSession)
	if !ok {
		return
	}
	rt.modeSyncMu.Lock()
	defer rt.modeSyncMu.Unlock()

	latest, err := e.store.GetSession(ctx, rt.sessionID)
	if err != nil {
		return
	}
	mode := strings.TrimSpace(latest.PermissionMode)
	if mode == "" {
		return
	}

	rt.mu.Lock()
	active := !rt.deleted && !rt.stopping && rt.driverSession == ds
	rt.mu.Unlock()
	if !active {
		return
	}

	if err := setter.SetPermissionMode(ctx, mode); err != nil {
		e.cfg.Logger.Warn("live permission mode update failed; new mode will apply on restart",
			"sessionId", rt.sessionID, "mode", mode, "err", err)
	}
}

// liveArchiveBlockReasonLocked inspects in-memory session runtime state for live work
// that must block archiving even before the first store write commits.
// Caller must hold commitPublishMu. An idle attached process is not a blocker.
func (e *Engine) liveArchiveBlockReasonLocked(sessionID string) (domain.ArchiveBlockReason, bool) {
	e.sessionsMu.Lock()
	rt := e.sessions[sessionID]
	e.sessionsMu.Unlock()
	if rt == nil {
		return "", false
	}

	rt.mu.Lock()
	defer rt.mu.Unlock()
	var reason domain.ArchiveBlockReason
	switch {
	case rt.deleted:
		// Let Store.PatchSession return domain.ErrNotFound.
	case len(rt.openDialogs) > 0:
		reason = domain.ArchiveBlockReasonDialog
	case rt.turnActive || rt.launching || rt.stopping || rt.stopDone != nil ||
		rt.restarting || rt.unconfirmedExit ||
		(rt.activeLaunchID > 0 && rt.driverSession == nil) ||
		len(rt.runningSubagents) > 0 ||
		rt.status == domain.SessionStatusRunning ||
		rt.status == domain.SessionStatusStopping ||
		rt.status == domain.SessionStatusWaitingInput:
		reason = domain.ArchiveBlockReasonRunning
	}
	return reason, reason != ""
}

func (e *Engine) DeleteSession(ctx context.Context, sessionID string) error {
	return e.deleteSession(ctx, sessionID, nil)
}

func (e *Engine) deleteSession(ctx context.Context, sessionID string, intake *domain.IntakeIdentity) error {
	if sessionID == "" {
		return fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	e.commitPublishMu.Lock()
	if e.isAdmissionClosed() {
		e.commitPublishMu.Unlock()
		return domain.ErrLaunchSuperseded
	}

	// Close write eligibility before the SQLite delete transaction so no concurrent
	// driver write can race past deletion.
	var (
		preRT       *sessionRuntime
		wasDeleted  bool
		wasStopping bool
	)
	e.sessionsMu.Lock()
	if rt := e.sessions[sessionID]; rt != nil {
		preRT = rt
		rt.lockWriteState()
		wasDeleted, wasStopping = rt.deleted, rt.stopping
		rt.deleted = true
		rt.stopping = true
		rt.stopGen++
		rt.unlockWriteState()
	}
	e.sessionsMu.Unlock()

	var res domain.DeleteResult
	var err error
	if intake == nil {
		res, err = e.store.DeleteSession(ctx, sessionID)
	} else {
		res, err = e.intakeCommands.DeleteSessionCommand(ctx, sessionID, intake)
	}
	if err != nil {
		if preRT != nil {
			preRT.lockWriteState()
			preRT.deleted = wasDeleted
			preRT.stopping = wasStopping
			preRT.stopGen--
			preRT.unlockWriteState()
		}
		e.commitPublishMu.Unlock()
		return err
	}

	var ds domain.DriverSession
	var oldLaunchID int64
	var stopDone chan struct{}
	var autoRenameCancel context.CancelFunc
	var manualRenameCancel context.CancelFunc
	e.sessionsMu.Lock()
	rt := e.sessions[sessionID]
	if rt != nil {
		rt.lockWriteState()
		oldLaunchID = rt.activeLaunchID
		ds = rt.driverSession
		if ds == nil && rt.unconfirmedExit && rt.unconfirmedDS != nil {
			ds = rt.unconfirmedDS
			oldLaunchID = rt.unconfirmedLaunchID
			rt.unconfirmedDS = nil
		}
		wasTitleGenerating := rt.titleGeneratingLocked()
		rt.deleted = true
		rt.autoRenameInFlight = false
		rt.manualRenameInFlight = false
		autoRenameCancel = rt.autoRenameCancel
		rt.autoRenameCancel = nil
		manualRenameCancel = rt.manualRenameCancel
		rt.manualRenameCancel = nil
		rt.autoRenameGen++
		rt.manualRenameGen++
		if wasTitleGenerating {
			e.publishTitleState(sessionID, false)
		}
		rt.activeLaunchID = 0
		rt.driverSession = nil
		rt.turnActive = false
		rt.turnID = ""
		clear(rt.openDialogs)
		clear(rt.runningSubagents)
		rt.closingTurnID = ""
		rt.sandboxRestartRequired = false
		if ds != nil {
			stopDone = make(chan struct{})
			rt.stopDone = stopDone
		}
		rt.stopping = rt.stopDone != nil
		if rt.hasPendingProcessCleanupLocked() {
			e.deletedRuntimes[rt] = struct{}{}
		}
		delete(e.sessions, sessionID)
		rt.unlockWriteState()
	}
	e.sessionsMu.Unlock()

	if res.Deleted {
		e.broker.CloseSessionSubscribers(sessionID)
		if res.Kind != domain.SessionKindSubagent {
			e.publishShellRemoval(sessionID, res.Seq, res.OwnerSessionID)
		}
	}
	if ds != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.stopDriverAsync(rt, ds, oldLaunchID, stopDone)
		}()
	}

	e.commitPublishMu.Unlock()
	if res.Deleted {
		e.invokeOnSessionStop(sessionID)
	}
	if autoRenameCancel != nil {
		autoRenameCancel()
	}
	if manualRenameCancel != nil {
		manualRenameCancel()
	}
	e.forgetWorktreeScanCache(sessionID)
	e.unlinkSessionSecretFiles(res.SecretStorageNames)
	return nil
}

func (rt *sessionRuntime) hasPendingProcessCleanupLocked() bool {
	return rt.launching || rt.stopDone != nil || rt.unconfirmedExit
}

// forgetDeletedRuntime drops a deleted session's runtime after its last process
// owner has finished. The caller holds commitPublishMu.
func (e *Engine) forgetDeletedRuntime(rt *sessionRuntime) {
	e.sessionsMu.Lock()
	defer e.sessionsMu.Unlock()
	if _, tracked := e.deletedRuntimes[rt]; tracked {
		rt.mu.Lock()
		if !rt.hasPendingProcessCleanupLocked() {
			delete(e.deletedRuntimes, rt)
		}
		rt.mu.Unlock()
	}
}

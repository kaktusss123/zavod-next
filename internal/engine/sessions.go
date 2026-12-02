package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) CreateSession(ctx context.Context, cmd domain.CreateSessionCmd) (domain.CreateSessionResult, error) {
	if cmd.Harness == "" {
		return domain.CreateSessionResult{}, fmt.Errorf("%w: harness is required", domain.ErrBadRequest)
	}
	if len(e.drivers) > 0 {
		if _, ok := e.drivers[cmd.Harness]; !ok {
			return domain.CreateSessionResult{}, fmt.Errorf("%w: unknown harness %q", domain.ErrUnsupportedCapability, cmd.Harness)
		}
	}
	if cmd.CommandID == "" {
		cmd.CommandID = newID()
	}
	if cmd.BodyHash == "" {
		cmd.BodyHash = computeBodyHash(struct {
			Title          string
			Harness        string
			ModelID        string
			ThinkingLevel  string
			PermissionMode string
			ProjectPaths   []string
		}{
			Title:          cmd.Title,
			Harness:        cmd.Harness,
			ModelID:        cmd.ModelID,
			ThinkingLevel:  cmd.ThinkingLevel,
			PermissionMode: cmd.PermissionMode,
			ProjectPaths:   cmd.ProjectPaths,
		})
	}
	if cmd.SessionID == "" {
		cmd.SessionID = newID()
	}

	if len(cmd.ProjectPaths) > 0 {
		if e.workspace == nil {
			return domain.CreateSessionResult{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
		}
		seen := make(map[string]struct{}, len(cmd.Projects))
		for _, p := range cmd.Projects {
			seen[p.CanonicalPath] = struct{}{}
		}
		for _, rawPath := range cmd.ProjectPaths {
			ref, err := e.workspace.CanonicalizeProject(rawPath)
			if err != nil {
				return domain.CreateSessionResult{}, err
			}
			if _, dup := seen[ref.CanonicalPath]; dup {
				continue
			}
			seen[ref.CanonicalPath] = struct{}{}
			cmd.Projects = append(cmd.Projects, ref)
		}
	}

	if cmd.WorkspaceDir == "" && e.workspace != nil {
		dir, err := e.workspace.EnsureSessionDir(cmd.SessionID)
		if err != nil {
			return domain.CreateSessionResult{}, err
		}
		cmd.WorkspaceDir = dir
	}

	res, err := e.store.CreateSession(ctx, cmd)
	if err != nil {
		return domain.CreateSessionResult{}, err
	}

	if res.Created {
		if e.workspace != nil && res.Session.WorkspaceDir != "" {
			if err := e.workspace.SyncAgentManifest(res.Session.WorkspaceDir, cmd.Projects); err != nil {
				return res, err
			}
		}

		rt := e.getOrCreateRuntime(res.Session.ID)
		rt.mu.Lock()
		rt.initialized = true
		rt.status = res.Session.Status
		rt.queuePaused = res.Session.QueuePaused
		rt.deleted = false
		rt.mu.Unlock()

		if res.Event != nil {
			e.publishSessionAndShell(ctx, *res.Event, &res.Session)
		}
	}

	return res, nil
}

func (e *Engine) PatchSession(ctx context.Context, cmd domain.PatchSessionCmd) (domain.Session, error) {
	if cmd.SessionID == "" {
		return domain.Session{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	sess, ev, err := e.store.PatchSession(ctx, cmd)
	if err != nil {
		return domain.Session{}, err
	}
	sess.SandboxRestartRequired = e.isSandboxRestartRequired(cmd.SessionID)
	e.publishSessionAndShell(ctx, ev, &sess)
	return sess, nil
}

func (e *Engine) DeleteSession(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}

	res, err := e.store.DeleteSession(ctx, sessionID)
	if err != nil {
		return err
	}

	e.sessionsMu.Lock()
	rt, ok := e.sessions[sessionID]
	if ok {
		delete(e.sessions, sessionID)
	}
	e.sessionsMu.Unlock()

	var ds domain.DriverSession
	var oldLaunchID int64
	if ok {
		rt.mu.Lock()
		oldLaunchID = rt.activeLaunchID
		ds = rt.driverSession
		rt.deleted = true
		rt.stopping = true
		rt.activeLaunchID = 0
		rt.driverSession = nil
		rt.turnActive = false
		rt.sandboxRestartRequired = false
		rt.mu.Unlock()
	}

	if res.Deleted {
		e.broker.CloseSessionSubscribers(sessionID)
		if meta, mErr := e.nodeMeta(ctx); mErr == nil {
			e.broker.PublishShell(domain.ShellDelta{
				NodeID:     meta.NodeID,
				NodeEpoch:  meta.NodeEpoch,
				Seq:        res.Seq,
				RemovedIDs: []string{sessionID},
			})
		}
	}

	if ds != nil {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			closeCtx, cancel := context.WithTimeout(e.baseCtx, e.cfg.StopGraceTimeout)
			defer cancel()
			_ = ds.Close(closeCtx)
			if oldLaunchID > 0 {
				_ = e.store.ClearRuntimeLease(context.Background(), sessionID, oldLaunchID)
			}
		}()
	}

	return nil
}

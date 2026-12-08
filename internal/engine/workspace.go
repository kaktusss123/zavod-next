package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) AttachProject(ctx context.Context, sessionID, rawPath string) (domain.ProjectRef, error) {
	return e.attachProject(ctx, sessionID, rawPath, nil)
}

func (e *Engine) attachProject(ctx context.Context, sessionID, rawPath string, intake *domain.IntakeIdentity) (domain.ProjectRef, error) {
	if sessionID == "" || rawPath == "" {
		return domain.ProjectRef{}, fmt.Errorf("%w: sessionId and path are required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.ProjectRef{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}

	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		return domain.ProjectRef{}, err
	}
	ref, err := e.workspace.CanonicalizeProject(rawPath)
	if err != nil {
		return domain.ProjectRef{}, err
	}

	e.commitPublishMu.Lock()
	preparing := e.hasReservedLaunch(sessionID)
	var attached domain.ProjectRef
	var ev domain.StreamEvent
	if intake == nil {
		attached, ev, err = e.store.AttachProject(ctx, sessionID, ref, preparing)
	} else {
		attached, ev, err = e.store.(domain.IntakeStore).AttachProjectCommand(ctx, sessionID, ref, preparing, intake)
	}
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.ProjectRef{}, err
	}
	restartRequired := e.markSandboxRestartIfLive(sessionID)
	ev = enrichSandboxRestartEvent(ev, restartRequired)
	e.publishSessionAndShell(ev)
	e.commitPublishMu.Unlock()

	e.syncAgentManifest(sessionID)
	return attached, nil
}

func (e *Engine) DetachProject(ctx context.Context, sessionID, projectName string) error {
	return e.detachProject(ctx, sessionID, projectName, nil)
}

func (e *Engine) detachProject(ctx context.Context, sessionID, projectName string, intake *domain.IntakeIdentity) error {
	if sessionID == "" || projectName == "" {
		return fmt.Errorf("%w: sessionId and projectName are required", domain.ErrBadRequest)
	}

	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		return err
	}

	e.commitPublishMu.Lock()
	preparing := e.hasReservedLaunch(sessionID)
	var ev domain.StreamEvent
	var err error
	if intake == nil {
		ev, err = e.store.DetachProject(ctx, sessionID, projectName, preparing)
	} else {
		ev, err = e.store.(domain.IntakeStore).DetachProjectCommand(ctx, sessionID, projectName, preparing, intake)
	}
	if err != nil {
		e.commitPublishMu.Unlock()
		return err
	}
	restartRequired := e.markSandboxRestartIfLive(sessionID)
	ev = enrichSandboxRestartEvent(ev, restartRequired)
	e.publishSessionAndShell(ev)
	e.commitPublishMu.Unlock()

	e.syncAgentManifest(sessionID)
	return nil
}

// The manifest files are advisory. A failure cannot change a committed
// receipt or prevent a launch from using the roots read from SQLite.
func (e *Engine) syncAgentManifest(sessionID string) {
	if err := e.writeAgentManifest(sessionID); err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) {
			e.cfg.Logger.Warn("sync agent manifest", "sessionId", sessionID, "errno", int(errno), "err", err)
		} else {
			e.cfg.Logger.Warn("sync agent manifest", "sessionId", sessionID, "err", err)
		}
	}
}

type manifestSync struct {
	mu   sync.Mutex
	refs int
}

// Read SQLite under the same per-session lock as the filesystem write. A
// writer delayed after committing an earlier mutation must see newer projects.
func (e *Engine) writeAgentManifest(sessionID string) error {
	if e.workspace == nil {
		return nil
	}
	e.manifestMu.Lock()
	lock := e.manifests[sessionID]
	if lock == nil {
		lock = &manifestSync{}
		e.manifests[sessionID] = lock
	}
	lock.refs++
	e.manifestMu.Unlock()

	lock.mu.Lock()
	defer func() {
		lock.mu.Unlock()
		e.manifestMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(e.manifests, sessionID)
		}
		e.manifestMu.Unlock()
	}()

	ctx, cancel := newFinalizationContext()
	defer cancel()
	sess, err := e.store.GetSession(ctx, sessionID)
	if errors.Is(err, domain.ErrNotFound) {
		// A historical create receipt can survive without a live workspace.
		return nil
	}
	if err != nil || sess.WorkspaceDir == "" {
		return err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return e.workspace.SyncAgentManifest(sess.WorkspaceDir, projects)
}

func (e *Engine) hasReservedLaunch(sessionID string) bool {
	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.activeLaunchID > 0 || rt.closingLaunchID > 0 || rt.unconfirmedExit
}

func (e *Engine) markSandboxRestartIfLive(sessionID string) bool {
	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.activeLaunchID > 0 || rt.closingLaunchID > 0 || rt.unconfirmedExit {
		rt.sandboxRestartRequired = true
	}
	return rt.sandboxRestartRequired
}

func enrichSandboxRestartEvent(ev domain.StreamEvent, restartRequired bool) domain.StreamEvent {
	if ev.Kind != domain.StreamEventKindSession || len(ev.PayloadJSON) == 0 {
		return ev
	}
	var payload domain.SessionEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
		return ev
	}
	val := restartRequired
	payload.SandboxRestartRequired = &val
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ev
	}
	ev.PayloadJSON = encoded
	return ev
}

func (e *Engine) InspectWorkspace(ctx context.Context, sessionID string) (domain.WorkspaceView, error) {
	if sessionID == "" {
		return domain.WorkspaceView{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.WorkspaceView{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.WorkspaceView{}, err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.WorkspaceView{}, err
	}
	view, err := e.workspace.InspectWorkspace(ctx, projects)
	if err != nil {
		return domain.WorkspaceView{}, err
	}
	if view.SessionDir == "" {
		view.SessionDir = sess.WorkspaceDir
	}
	view.SandboxRestartRequired = e.isSandboxRestartRequired(sessionID)
	return view, nil
}

func (e *Engine) LocalDiff(ctx context.Context, sessionID string, opts domain.DiffOpts) (domain.WorkspaceDiff, error) {
	if sessionID == "" {
		return domain.WorkspaceDiff{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.WorkspaceDiff{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}

	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		return domain.WorkspaceDiff{}, err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}
	return e.workspace.LocalDiff(ctx, projects, opts)
}

func (e *Engine) ReadFile(ctx context.Context, sessionID, reqPath string) (domain.FileContent, error) {
	if sessionID == "" || reqPath == "" {
		return domain.FileContent{}, fmt.Errorf("%w: sessionId and path are required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.FileContent{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.FileContent{}, err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.FileContent{}, err
	}
	return e.workspace.ReadAuthorizedFile(ctx, sess.WorkspaceDir, projects, reqPath)
}

func (e *Engine) SaveUpload(ctx context.Context, sessionID, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error) {
	if sessionID == "" || filename == "" || content == nil {
		return domain.AttachmentRef{}, fmt.Errorf("%w: sessionId, filename, and content are required", domain.ErrBadRequest)
	}
	sessionDir, err := e.sessionUploadDir(ctx, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	if sessionDir == "" {
		sessionDir, err = e.workspace.EnsureSessionDir(sessionID)
		if err != nil {
			return domain.AttachmentRef{}, err
		}
	}
	return e.workspace.SaveUpload(ctx, sessionDir, filename, mimeType, content)
}

func (e *Engine) ListProjectPaths(ctx context.Context) ([]string, error) {
	return e.store.ListProjectPaths(ctx)
}

func (e *Engine) PutUpload(ctx context.Context, sessionID, attachmentID, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" || strings.TrimSpace(filename) == "" || content == nil {
		return domain.AttachmentRef{}, fmt.Errorf("%w: sessionId, attachmentId, filename, and content are required", domain.ErrBadRequest)
	}
	sessionDir, err := e.sessionUploadDir(ctx, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	if sessionDir == "" {
		return domain.AttachmentRef{}, fmt.Errorf("%w: session %q has no workspace directory", domain.ErrForbidden, sessionID)
	}
	return e.workspace.PutUpload(ctx, sessionDir, attachmentID, filename, mimeType, content)
}

func (e *Engine) GetUpload(ctx context.Context, sessionID, attachmentID string) (domain.AttachmentRef, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" {
		return domain.AttachmentRef{}, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	sessionDir, err := e.sessionUploadDir(ctx, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	if sessionDir == "" {
		return domain.AttachmentRef{}, fmt.Errorf("upload %q: %w", attachmentID, domain.ErrNotFound)
	}
	return e.workspace.GetUpload(ctx, sessionDir, attachmentID)
}

func (e *Engine) sessionUploadDir(ctx context.Context, sessionID string) (string, error) {
	if e.workspace == nil {
		return "", fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return "", err
	}
	return sess.WorkspaceDir, nil
}

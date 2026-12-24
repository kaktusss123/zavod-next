package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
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
		attached, ev, err = e.intakeCommands.AttachProjectCommand(ctx, sessionID, ref, preparing, intake)
	}
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.ProjectRef{}, err
	}
	e.publishProjectChangeLocked(ev)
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
		ev, err = e.intakeCommands.DetachProjectCommand(ctx, sessionID, projectName, preparing, intake)
	}
	if err != nil {
		e.commitPublishMu.Unlock()
		return err
	}
	e.publishProjectChangeLocked(ev)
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
	return e.workspace.SyncAgentManifest(sess.WorkspaceDir, projects, sess.Task)
}

func (e *Engine) hasReservedLaunch(sessionID string) bool {
	rt := e.getOrCreateRuntime(sessionID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.activeLaunchID > 0 || rt.closingLaunchID > 0 || rt.unconfirmedExit
}

// The store decides the restart flag using the launch reservation, runtime
// lease and session mode in the same transaction as the project change.
func (e *Engine) publishProjectChangeLocked(ev domain.StreamEvent) {
	var payload domain.SessionEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &payload); err == nil && payload.SandboxRestartRequired != nil {
		rt := e.getOrCreateRuntime(ev.SessionID)
		rt.mu.Lock()
		rt.sandboxRestartRequired = *payload.SandboxRestartRequired
		rt.mu.Unlock()
	}
	e.publishSessionAndShell(ev)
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

	sessionWTs, err := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
	if err != nil {
		return domain.WorkspaceView{}, err
	}
	if lwi, ok := e.workspace.(linkedWorktreeInspector); ok && len(sessionWTs.byParentKey) > 0 {
		type wtTask struct {
			projIdx    int
			wtIdx      int
			wt         domain.ProjectRef
			baseBranch string
		}
		var tasks []wtTask
		for idx := range view.Projects {
			ps := &view.Projects[idx]
			matched := sessionWTs.byParentKey[projectBindingKey(ps.Project)]
			if len(matched) == 0 {
				continue
			}
			ps.Worktrees = make([]domain.WorkspaceWorktreeStatus, len(matched))
			for wtIdx, wt := range matched {
				tasks = append(tasks, wtTask{
					projIdx:    idx,
					wtIdx:      wtIdx,
					wt:         wt.ref,
					baseBranch: ps.Branch,
				})
			}
		}
		if len(tasks) == 1 {
			t := tasks[0]
			view.Projects[t.projIdx].Worktrees[t.wtIdx] = lwi.InspectWorktree(ctx, t.wt, t.baseBranch)
		} else if len(tasks) > 1 {
			const maxConcurrentWorktrees = 8
			sem := make(chan struct{}, min(len(tasks), maxConcurrentWorktrees))
			var wg sync.WaitGroup
			for _, task := range tasks {
				sem <- struct{}{}
				wg.Add(1)
				go func(t wtTask) {
					defer wg.Done()
					defer func() { <-sem }()
					view.Projects[t.projIdx].Worktrees[t.wtIdx] = lwi.InspectWorktree(ctx, t.wt, t.baseBranch)
				}(task)
			}
			wg.Wait()
		}
	}

	// Re-verify session existence and active project bindings after I/O so
	// revoked or rebound projects never leak inspected Git state.
	currentSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			e.forgetWorktreeScanCache(sessionID)
		}
		return domain.WorkspaceView{}, err
	}
	currentProjects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.WorkspaceView{}, err
	}
	if len(view.Projects) > 0 {
		filtered := make([]domain.WorkspaceProjectStatus, 0, len(view.Projects))
		for _, ps := range view.Projects {
			if hasProjectBinding(currentProjects, ps.Project) {
				filtered = append(filtered, ps)
			}
		}
		view.Projects = filtered
	}
	if view.SessionDir == "" {
		view.SessionDir = currentSess.WorkspaceDir
	}
	view.SandboxRestartRequired = e.isSandboxRestartRequired(sessionID)
	e.enrichWorkspaceWithChangeRequests(ctx, sessionID, &view, currentProjects, sessionWTs)
	return view, nil
}

func (e *Engine) LocalDiff(ctx context.Context, sessionID string, opts domain.DiffOpts) (domain.WorkspaceDiff, error) {
	if sessionID == "" {
		return domain.WorkspaceDiff{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.WorkspaceDiff{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}
	sessionWTs, err := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}
	effectiveProjects := appendProjectRefs(projects, sessionWTs.allRefs)
	targets := selectDiffTargetProjects(effectiveProjects, opts.Project)

	diff, err := e.workspace.LocalDiff(ctx, effectiveProjects, opts)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}

	// Re-verify session existence and inspected project bindings after Git I/O
	// without holding any SQLite write transaction during inspection.
	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			e.forgetWorktreeScanCache(sessionID)
		}
		return domain.WorkspaceDiff{}, err
	}
	currentProjects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}
	for _, target := range targets {
		required := sessionWTs.parentFor(target)
		if !hasProjectBinding(currentProjects, required) {
			return domain.WorkspaceDiff{}, fmt.Errorf("%w: project authorization changed during diff", domain.ErrForbidden)
		}
	}
	return diff, nil
}

type visualizationReader interface {
	ReadVisualization(context.Context, domain.Session, string) (domain.FileContent, error)
}

type authorizedVisualizationReader interface {
	ReadVisualizationWithAuthorizedThread(context.Context, domain.Session, string, func(threadID string) (bool, error)) (domain.FileContent, error)
}

func codexVisualizationThreadID(reqPath string) (string, bool) {
	rest, ok := strings.CutPrefix(reqPath, "zavod-viz:codex/")
	if !ok {
		return "", false
	}
	threadID, _, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || threadID == "" {
		return "", false
	}
	return threadID, true
}

func (e *Engine) isCodexThreadAuthorized(ctx context.Context, sess domain.Session, threadID string) (bool, error) {
	if sess.Harness == "codex" && sess.NativeSessionID == threadID {
		return true, nil
	}
	if e.handoffStore == nil {
		return false, nil
	}
	return e.handoffStore.HasSessionNativeThread(ctx, sess.ID, "codex", threadID)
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
	if strings.HasPrefix(reqPath, "zavod-viz:") {
		var page domain.FileContent
		if authReader, ok := e.workspace.(authorizedVisualizationReader); ok {
			page, err = authReader.ReadVisualizationWithAuthorizedThread(ctx, sess, reqPath, func(threadID string) (bool, error) {
				if e.handoffStore == nil {
					return false, nil
				}
				return e.handoffStore.HasSessionNativeThread(ctx, sessionID, "codex", threadID)
			})
		} else if reader, ok := e.workspace.(visualizationReader); ok {
			page, err = reader.ReadVisualization(ctx, sess, reqPath)
		} else {
			return domain.FileContent{}, domain.ErrUnsupportedCapability
		}
		if err != nil {
			return domain.FileContent{}, err
		}
		// Re-verify session workspace and native thread ownership after file I/O.
		current, err := e.store.GetSession(ctx, sessionID)
		if err != nil {
			return domain.FileContent{}, err
		}
		if current.WorkspaceDir != sess.WorkspaceDir {
			return domain.FileContent{}, domain.ErrForbidden
		}
		if threadID, isCodex := codexVisualizationThreadID(reqPath); isCodex {
			authorized, authErr := e.isCodexThreadAuthorized(ctx, current, threadID)
			if authErr != nil {
				return domain.FileContent{}, authErr
			}
			if !authorized {
				return domain.FileContent{}, domain.ErrForbidden
			}
		}
		return page, nil
	}
	if filepath.IsAbs(reqPath) {
		fc, err := e.workspace.ReadAuthorizedFile(ctx, sess.WorkspaceDir, nil, reqPath)
		if err != nil {
			return domain.FileContent{}, err
		}
		if _, err := e.store.GetSession(ctx, sessionID); err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				e.forgetWorktreeScanCache(sessionID)
			}
			return domain.FileContent{}, err
		}
		return fc, nil
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.FileContent{}, err
	}
	sessionWTs, err := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
	if err != nil {
		return domain.FileContent{}, err
	}
	effectiveProjects := appendProjectRefs(projects, sessionWTs.allRefs)
	authRoot := resolveAuthorizedReadRoot(sess.WorkspaceDir, effectiveProjects, reqPath)

	fc, err := e.workspace.ReadAuthorizedFile(ctx, sess.WorkspaceDir, effectiveProjects, reqPath)
	if err != nil {
		return domain.FileContent{}, err
	}

	// Re-verify session existence and the specific root binding that resolved
	// this relative read before returning file contents.
	currentSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			e.forgetWorktreeScanCache(sessionID)
		}
		return domain.FileContent{}, err
	}
	if currentSess.WorkspaceDir != sess.WorkspaceDir || authRoot.unauthorized {
		return domain.FileContent{}, fmt.Errorf("%w: workspace authorization changed during file read", domain.ErrForbidden)
	}
	if authRoot.project != nil {
		currentProjects, err := e.store.ListProjects(ctx, sessionID)
		if err != nil {
			return domain.FileContent{}, err
		}
		required := sessionWTs.parentFor(*authRoot.project)
		if !hasProjectBinding(currentProjects, required) {
			return domain.FileContent{}, fmt.Errorf("%w: project authorization changed during file read", domain.ErrForbidden)
		}
	}
	return fc, nil
}

type gitRefWorkspaceReader interface {
	ReadAuthorizedFileAtRef(ctx context.Context, projects []domain.ProjectRef, reqPath, ref string) (domain.FileContent, error)
}

type workspaceFileStreamOpener interface {
	OpenAuthorizedFile(ctx context.Context, sessionDir string, projects []domain.ProjectRef, reqPath string) (domain.FileStream, error)
}

type workspaceGitRefStreamOpener interface {
	OpenAuthorizedFileAtRef(ctx context.Context, projects []domain.ProjectRef, reqPath, ref string) (domain.FileStream, error)
}

type workspaceUploadStreamOpener interface {
	OpenUploadContent(ctx context.Context, sessionDir, attachmentID string) (domain.AttachmentRef, io.ReadCloser, error)
}

type relativeFileResolver interface {
	ResolveRelativeFile(ctx context.Context, sessionDir string, projects []domain.ProjectRef, reqPath string) (domain.ResolveSessionFileResult, error)
}

// ResolveSessionFile resolves a session-relative file path against existing
// regular files across attached projects and the session workspace directory,
// re-verifying session and project authorization after filesystem I/O.
func (e *Engine) ResolveSessionFile(ctx context.Context, sessionID, reqPath string) (domain.ResolveSessionFileResult, error) {
	if sessionID == "" || strings.TrimSpace(reqPath) == "" {
		return domain.ResolveSessionFileResult{}, fmt.Errorf("%w: sessionId and path are required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.ResolveSessionFileResult{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}
	resolver, ok := e.workspace.(relativeFileResolver)
	if !ok {
		return domain.ResolveSessionFileResult{}, domain.ErrUnsupportedCapability
	}

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.ResolveSessionFileResult{}, err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.ResolveSessionFileResult{}, err
	}

	res, err := resolver.ResolveRelativeFile(ctx, sess.WorkspaceDir, projects, reqPath)
	if err != nil {
		return domain.ResolveSessionFileResult{}, err
	}

	// Re-verify session existence and active root bindings after I/O so detached
	// projects or removed sessions never leak resolved paths.
	currentSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.ResolveSessionFileResult{}, err
	}
	currentProjects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.ResolveSessionFileResult{}, err
	}

	filtered := make([]domain.ResolvedFileCandidate, 0, len(res.Candidates))
	for _, cand := range res.Candidates {
		switch cand.RootKind {
		case domain.ResolvedFileRootSession:
			if currentSess.WorkspaceDir != "" && currentSess.WorkspaceDir == sess.WorkspaceDir {
				filtered = append(filtered, cand)
			}
		case domain.ResolvedFileRootProject:
			if hasResolvedProjectBinding(currentProjects, cand) {
				filtered = append(filtered, cand)
			}
		}
	}
	res.Candidates = filtered
	return res, nil
}

func hasResolvedProjectBinding(projects []domain.ProjectRef, cand domain.ResolvedFileCandidate) bool {
	for _, p := range projects {
		if filepath.Clean(p.CanonicalPath) != cand.CanonicalPath || p.Name != cand.ProjectName {
			continue
		}
		if cand.BindingID != "" || p.BindingID != "" {
			if p.BindingID != cand.BindingID {
				continue
			}
		}
		return true
	}
	return false
}

// OpenFileContent opens an authorized file (working tree, host path, or Git revision)
// for unlimited streaming reads while enforcing the same authorization and TOCTOU
// re-verification guarantees as ReadFile and ReadFileAtRef.
func (e *Engine) OpenFileContent(ctx context.Context, sessionID, reqPath, ref string) (domain.FileStream, error) {
	if sessionID == "" || reqPath == "" {
		return domain.FileStream{}, fmt.Errorf("%w: sessionId and path are required", domain.ErrBadRequest)
	}
	if strings.HasPrefix(reqPath, "zavod-viz:") {
		return domain.FileStream{}, fmt.Errorf("%w: visualizations cannot be streamed as raw files", domain.ErrForbidden)
	}
	if e.workspace == nil {
		return domain.FileStream{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}
	ref = strings.TrimSpace(ref)

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.FileStream{}, err
	}

	if ref != "" {
		opener, ok := e.workspace.(workspaceGitRefStreamOpener)
		if !ok {
			return domain.FileStream{}, domain.ErrUnsupportedCapability
		}
		projects, err := e.store.ListProjects(ctx, sessionID)
		if err != nil {
			return domain.FileStream{}, err
		}
		sessionWTs, err := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
		if err != nil {
			return domain.FileStream{}, err
		}
		effectiveProjects := appendProjectRefs(projects, sessionWTs.allRefs)
		authRoot := resolveAuthorizedReadRoot("", effectiveProjects, reqPath)

		stream, err := opener.OpenAuthorizedFileAtRef(ctx, effectiveProjects, reqPath, ref)
		if err != nil {
			return domain.FileStream{}, err
		}
		currentSess, err := e.store.GetSession(ctx, sessionID)
		if err != nil {
			_ = stream.Reader.Close()
			return domain.FileStream{}, err
		}
		if currentSess.WorkspaceDir != sess.WorkspaceDir || authRoot.unauthorized || authRoot.project == nil {
			_ = stream.Reader.Close()
			return domain.FileStream{}, fmt.Errorf("%w: workspace authorization changed during file read", domain.ErrForbidden)
		}
		currentProjects, err := e.store.ListProjects(ctx, sessionID)
		if err != nil {
			_ = stream.Reader.Close()
			return domain.FileStream{}, err
		}
		required := sessionWTs.parentFor(*authRoot.project)
		if !hasProjectBinding(currentProjects, required) {
			_ = stream.Reader.Close()
			return domain.FileStream{}, fmt.Errorf("%w: project authorization changed during file read", domain.ErrForbidden)
		}
		return stream, nil
	}

	opener, ok := e.workspace.(workspaceFileStreamOpener)
	if !ok {
		return domain.FileStream{}, domain.ErrUnsupportedCapability
	}
	if filepath.IsAbs(reqPath) {
		stream, err := opener.OpenAuthorizedFile(ctx, sess.WorkspaceDir, nil, reqPath)
		if err != nil {
			return domain.FileStream{}, err
		}
		if _, err := e.store.GetSession(ctx, sessionID); err != nil {
			_ = stream.Reader.Close()
			if errors.Is(err, domain.ErrNotFound) {
				e.forgetWorktreeScanCache(sessionID)
			}
			return domain.FileStream{}, err
		}
		return stream, nil
	}

	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.FileStream{}, err
	}
	sessionWTs, err := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
	if err != nil {
		return domain.FileStream{}, err
	}
	effectiveProjects := appendProjectRefs(projects, sessionWTs.allRefs)
	authRoot := resolveAuthorizedReadRoot(sess.WorkspaceDir, effectiveProjects, reqPath)

	stream, err := opener.OpenAuthorizedFile(ctx, sess.WorkspaceDir, effectiveProjects, reqPath)
	if err != nil {
		return domain.FileStream{}, err
	}
	currentSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		_ = stream.Reader.Close()
		if errors.Is(err, domain.ErrNotFound) {
			e.forgetWorktreeScanCache(sessionID)
		}
		return domain.FileStream{}, err
	}
	if currentSess.WorkspaceDir != sess.WorkspaceDir || authRoot.unauthorized {
		_ = stream.Reader.Close()
		return domain.FileStream{}, fmt.Errorf("%w: workspace authorization changed during file read", domain.ErrForbidden)
	}
	if authRoot.project != nil {
		currentProjects, err := e.store.ListProjects(ctx, sessionID)
		if err != nil {
			_ = stream.Reader.Close()
			return domain.FileStream{}, err
		}
		required := sessionWTs.parentFor(*authRoot.project)
		if !hasProjectBinding(currentProjects, required) {
			_ = stream.Reader.Close()
			return domain.FileStream{}, fmt.Errorf("%w: project authorization changed during file read", domain.ErrForbidden)
		}
	}
	return stream, nil
}

func (e *Engine) ReadFileAtRef(ctx context.Context, sessionID, reqPath, ref string) (domain.FileContent, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return e.ReadFile(ctx, sessionID, reqPath)
	}
	if strings.HasPrefix(reqPath, "zavod-viz:") {
		return domain.FileContent{}, fmt.Errorf("%w: visualizations have no Git ref", domain.ErrBadRequest)
	}
	if sessionID == "" || reqPath == "" {
		return domain.FileContent{}, fmt.Errorf("%w: sessionId and path are required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.FileContent{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}
	reader, ok := e.workspace.(gitRefWorkspaceReader)
	if !ok {
		return domain.FileContent{}, domain.ErrUnsupportedCapability
	}

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.FileContent{}, err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.FileContent{}, err
	}
	sessionWTs, err := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
	if err != nil {
		return domain.FileContent{}, err
	}
	effectiveProjects := appendProjectRefs(projects, sessionWTs.allRefs)
	authRoot := resolveAuthorizedReadRoot("", effectiveProjects, reqPath)

	fc, err := reader.ReadAuthorizedFileAtRef(ctx, effectiveProjects, reqPath, ref)
	if err != nil {
		return domain.FileContent{}, err
	}

	// Re-verify session existence and the specific project binding that authorized
	// this historical Git read before returning file contents.
	currentSess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.FileContent{}, err
	}
	if currentSess.WorkspaceDir != sess.WorkspaceDir || authRoot.unauthorized || authRoot.project == nil {
		return domain.FileContent{}, fmt.Errorf("%w: workspace authorization changed during file read", domain.ErrForbidden)
	}
	currentProjects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.FileContent{}, err
	}
	required := sessionWTs.parentFor(*authRoot.project)
	if !hasProjectBinding(currentProjects, required) {
		return domain.FileContent{}, fmt.Errorf("%w: project authorization changed during file read", domain.ErrForbidden)
	}
	return fc, nil
}

type authorizedReadRoot struct {
	project      *domain.ProjectRef
	unauthorized bool
}

func resolveAuthorizedReadRoot(sessionDir string, projects []domain.ProjectRef, reqPath string) authorizedReadRoot {
	if filepath.IsAbs(reqPath) {
		cleanReq := filepath.Clean(reqPath)
		matchedLen := 0
		var matchedProject *domain.ProjectRef

		if strings.TrimSpace(sessionDir) != "" && filepath.IsAbs(sessionDir) {
			cleanSession := filepath.Clean(sessionDir)
			if isWithinRoot(cleanSession, cleanReq) {
				matchedLen = len(cleanSession)
			}
		}
		for idx := range projects {
			p := projects[idx]
			if strings.TrimSpace(p.CanonicalPath) == "" || !filepath.IsAbs(p.CanonicalPath) {
				continue
			}
			cleanProj := filepath.Clean(p.CanonicalPath)
			if isWithinRoot(cleanProj, cleanReq) && len(cleanProj) > matchedLen {
				matchedLen = len(cleanProj)
				matchedCopy := p
				matchedProject = &matchedCopy
			}
		}
		if matchedLen == 0 {
			return authorizedReadRoot{unauthorized: true}
		}
		return authorizedReadRoot{project: matchedProject}
	}

	normalized := strings.ReplaceAll(reqPath, "\\", "/")
	cleanRel := path.Clean(normalized)
	firstSeg, rest, hasSlash := strings.Cut(cleanRel, "/")
	if hasSlash && rest != "" {
		for idx := range projects {
			p := projects[idx]
			if p.Name != "" && p.CanonicalPath != "" && p.Name == firstSeg {
				matchedCopy := p
				return authorizedReadRoot{project: &matchedCopy}
			}
		}
	}
	return authorizedReadRoot{}
}

func isWithinRoot(rootDir, cleanPath string) bool {
	rel, err := filepath.Rel(rootDir, cleanPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func selectDiffTargetProjects(projects []domain.ProjectRef, filter string) []domain.ProjectRef {
	trimmed := strings.TrimSpace(filter)
	if trimmed == "" {
		return projects
	}
	matched := make([]domain.ProjectRef, 0, 1)
	for _, p := range projects {
		if p.Name == trimmed {
			matched = append(matched, p)
		}
	}
	return matched
}

func hasProjectBinding(projects []domain.ProjectRef, want domain.ProjectRef) bool {
	for _, current := range projects {
		if sameProjectBinding(current, want) {
			return true
		}
	}
	return false
}

func sameProjectBinding(a, b domain.ProjectRef) bool {
	if a.CanonicalPath != b.CanonicalPath || a.Name != b.Name {
		return false
	}
	if a.BindingID != "" || b.BindingID != "" {
		return a.BindingID == b.BindingID
	}
	return a.AddedAt.Equal(b.AddedAt)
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

// ReadUploadContent returns authoritative upload metadata and verified raw bytes for previewing
// a previously uploaded session attachment.
func (e *Engine) ReadUploadContent(ctx context.Context, sessionID, attachmentID string) (domain.AttachmentRef, []byte, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	sessionDir, err := e.sessionUploadDir(ctx, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	if sessionDir == "" {
		return domain.AttachmentRef{}, nil, fmt.Errorf("upload %q: %w", attachmentID, domain.ErrNotFound)
	}
	if _, err := e.workspace.GetUpload(ctx, sessionDir, attachmentID); err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	return e.workspace.ResolveUpload(ctx, sessionDir, attachmentID, nil)
}

// OpenUploadContent returns authoritative upload metadata and a verified streaming
// reader for a previously uploaded session attachment without buffering it in memory.
func (e *Engine) OpenUploadContent(ctx context.Context, sessionID, attachmentID string) (domain.AttachmentRef, io.ReadCloser, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	sessionDir, err := e.sessionUploadDir(ctx, sessionID)
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	if sessionDir == "" {
		return domain.AttachmentRef{}, nil, fmt.Errorf("upload %q: %w", attachmentID, domain.ErrNotFound)
	}
	if _, err := e.workspace.GetUpload(ctx, sessionDir, attachmentID); err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	opener, ok := e.workspace.(workspaceUploadStreamOpener)
	if !ok {
		att, data, err := e.workspace.ResolveUpload(ctx, sessionDir, attachmentID, nil)
		if err != nil {
			return domain.AttachmentRef{}, nil, err
		}
		return att, io.NopCloser(bytes.NewReader(data)), nil
	}
	return opener.OpenUploadContent(ctx, sessionDir, attachmentID)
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

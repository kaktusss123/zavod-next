package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	crqBackgroundRefreshCooldown = 15 * time.Second
	crqPeriodicPollInterval      = 60 * time.Second
	crqHistoryScanEventLimit     = 500
	crqMaxEventRefsPerSession    = 20
)

var _ domain.ForgeService = (*Engine)(nil)

type changeRequestStore interface {
	ListSessionChangeRequests(ctx context.Context, sessionID string) ([]domain.ChangeRequest, error)
	UpsertSessionChangeRequests(ctx context.Context, sessionID string, items []domain.ChangeRequest) (int64, bool, error)
}

type gitRemoteInspector interface {
	ListGitRemotes(ctx context.Context, p domain.ProjectRef) ([]domain.GitRemoteRef, error)
}

func (e *Engine) GetForgeStatus(ctx context.Context, force bool) (domain.NodeForgeStatus, error) {
	if e.forge == nil {
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: forge integration is not configured on this node", domain.ErrBadRequest)
	}
	extraHosts := e.collectKnownRepoHosts(ctx)
	return e.forge.ProbeStatus(ctx, extraHosts, force)
}

func (e *Engine) UpdateForgeConfig(ctx context.Context, cfg domain.NodeForgeConfig) (domain.NodeForgeStatus, error) {
	if e.forge == nil {
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: forge integration is not configured on this node", domain.ErrBadRequest)
	}
	extraHosts := e.collectKnownRepoHosts(ctx)
	return e.forge.SetConfig(ctx, cfg, extraHosts)
}

func (e *Engine) LoginForgeHost(ctx context.Context, cmd domain.ForgeAuthLoginCmd) (domain.NodeForgeStatus, error) {
	if e.forge == nil {
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: forge integration is not configured on this node", domain.ErrBadRequest)
	}
	extraHosts := e.collectKnownRepoHosts(ctx)
	return e.forge.LoginWithToken(ctx, cmd, extraHosts)
}

func (e *Engine) LogoutForgeHost(ctx context.Context, cmd domain.ForgeAuthLogoutCmd) (domain.NodeForgeStatus, error) {
	if e.forge == nil {
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: forge integration is not configured on this node", domain.ErrBadRequest)
	}
	extraHosts := e.collectKnownRepoHosts(ctx)
	return e.forge.LogoutHost(ctx, cmd, extraHosts)
}

func (e *Engine) RefreshSessionChangeRequests(ctx context.Context, sessionID string) ([]domain.ChangeRequest, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		return nil, err
	}
	if err := e.syncSessionChangeRequests(ctx, sessionID, true); err != nil {
		return nil, err
	}
	if e.crqs == nil {
		return []domain.ChangeRequest{}, nil
	}
	list, err := e.crqs.ListSessionChangeRequests(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []domain.ChangeRequest{}
	}
	return list, nil
}

// collectKnownRepoHosts scans known project paths stored on this node to surface
// GitHub / GitLab hosts (including self-hosted corporate GitLab instances) in settings.
func (e *Engine) collectKnownRepoHosts(ctx context.Context) map[domain.ForgeProvider][]string {
	if e.workspace == nil || e.forge == nil {
		return nil
	}
	ri, ok := e.workspace.(gitRemoteInspector)
	if !ok {
		return nil
	}
	paths, err := e.store.ListProjectPaths(ctx)
	if err != nil || len(paths) == 0 {
		return nil
	}
	knownGH, knownGL := e.forge.KnownHosts()
	out := make(map[domain.ForgeProvider][]string)
	seen := make(map[string]struct{})
	limit := min(len(paths), 40)
	for _, p := range paths[:limit] {
		if ctx.Err() != nil {
			break
		}
		remotes, rErr := ri.ListGitRemotes(ctx, domain.ProjectRef{
			Name:          filepath.Base(p),
			CanonicalPath: p,
			Kind:          domain.ProjectKindRepo,
		})
		if rErr != nil {
			continue
		}
		for _, rem := range remotes {
			prov := domain.InferForgeProviderForRepo(rem.Host, knownGH, knownGL)
			if prov == "" {
				continue
			}
			key := string(prov) + "|" + rem.Host
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out[prov] = append(out[prov], rem.Host)
		}
	}
	return out
}

func (e *Engine) enrichWorkspaceWithChangeRequests(
	ctx context.Context,
	sessionID string,
	view *domain.WorkspaceView,
	projects []domain.ProjectRef,
	sessionWTs sessionWorktreeResolution,
) {
	if view == nil {
		return
	}
	if e.crqs != nil {
		if stored, err := e.crqs.ListSessionChangeRequests(ctx, sessionID); err == nil && len(stored) > 0 {
			view.ChangeRequests = stored
		}
	}
	if e.forge == nil {
		return
	}

	// Build non-blocking forge issues for attached repos from fresh cached probe state.
	if cached, ok := e.forge.CachedStatus(); ok {
		view.ForgeIssues = e.computeWorkspaceForgeIssues(ctx, projects, cached)
	}

	// Trigger a deduplicated, non-blocking background refresh (respecting cooldown & cache TTL).
	if len(projects) > 0 || len(view.ChangeRequests) > 0 || len(sessionWTs.allRefs) > 0 {
		e.scheduleSessionCRQRefresh(sessionID)
	}
}

func (e *Engine) computeWorkspaceForgeIssues(
	ctx context.Context,
	projects []domain.ProjectRef,
	status domain.NodeForgeStatus,
) []domain.WorkspaceForgeIssue {
	ri, ok := e.workspace.(gitRemoteInspector)
	if !ok || len(projects) == 0 {
		return nil
	}
	knownGH, knownGL := e.forge.KnownHosts()

	statusByKey := make(map[string]domain.ForgeHostStatus)
	providerInstalled := make(map[domain.ForgeProvider]bool)
	for _, p := range status.Providers {
		providerInstalled[p.Provider] = p.Installed
		for _, h := range p.Hosts {
			statusByKey[string(p.Provider)+"|"+strings.ToLower(h.Host)] = h
		}
	}

	var issues []domain.WorkspaceForgeIssue
	seen := make(map[string]struct{})
	for _, proj := range projects {
		if proj.Kind == domain.ProjectKindDir {
			continue
		}
		remotes, err := ri.ListGitRemotes(ctx, proj)
		if err != nil || len(remotes) == 0 {
			continue
		}
		rem := remotes[0]
		prov := domain.InferForgeProviderForRepo(rem.Host, knownGH, knownGL)
		if prov == "" {
			continue
		}
		key := string(prov) + "|" + rem.Host
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		if !providerInstalled[prov] {
			cliName := "gh"
			if prov == domain.ForgeProviderGitLab {
				cliName = "glab"
			}
			issues = append(issues, domain.WorkspaceForgeIssue{
				Provider:    prov,
				Host:        rem.Host,
				ProjectName: proj.Name,
				Status:      domain.ForgeHostStatusNotInstalled,
				Message:     fmt.Sprintf("Установите %s для статуса PR/MR и CI", cliName),
			})
			continue
		}
		if hs, exists := statusByKey[key]; exists {
			if hs.Status != domain.ForgeHostStatusAuthenticated {
				msg := hs.Message
				if msg == "" {
					msg = fmt.Sprintf("Требуется настройка %s для %s", prov, rem.Host)
				}
				issues = append(issues, domain.WorkspaceForgeIssue{
					Provider:    prov,
					Host:        rem.Host,
					ProjectName: proj.Name,
					Status:      hs.Status,
					Message:     msg,
				})
			}
		} else {
			issues = append(issues, domain.WorkspaceForgeIssue{
				Provider:    prov,
				Host:        rem.Host,
				ProjectName: proj.Name,
				Status:      domain.ForgeHostStatusUnauthenticated,
				Message:     fmt.Sprintf("Подключите %s в настройках для статуса PR/MR и CI", rem.Host),
			})
		}
	}
	return issues
}

// startChangeRequestPoller runs a lightweight periodic sweep over non-archived sessions
// with active PR/MRs or in-flight CI so sidebar badges update without reopening Workspace.
func (e *Engine) startChangeRequestPoller() {
	if e.forge == nil || e.crqs == nil {
		return
	}
	e.stateMu.RLock()
	if e.shuttingDown {
		e.stateMu.RUnlock()
		return
	}
	e.wg.Add(1)
	e.stateMu.RUnlock()

	go func() {
		defer e.wg.Done()
		ticker := time.NewTicker(crqPeriodicPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-e.baseCtx.Done():
				return
			case <-ticker.C:
				e.pollActiveChangeRequestsOnce()
			}
		}
	}()
}

func (e *Engine) pollActiveChangeRequestsOnce() {
	ctx, cancel := context.WithTimeout(e.baseCtx, 10*time.Second)
	snap, err := e.store.ListShellSnapshot(ctx)
	cancel()
	if err != nil {
		return
	}
	liveIDs := make(map[string]struct{}, len(snap.Items))
	for _, item := range snap.Items {
		liveIDs[item.ID] = struct{}{}
		if item.ArchivedAt != nil || len(item.ChangeRequests) == 0 {
			continue
		}
		if hasActiveChangeRequest(item.ChangeRequests) {
			e.scheduleSessionCRQRefresh(item.ID)
		}
	}
	// Prune tracking maps for deleted sessions.
	e.crqRefreshMu.Lock()
	for sid := range e.crqLastRefresh {
		if _, ok := liveIDs[sid]; !ok {
			delete(e.crqLastRefresh, sid)
		}
	}
	for sid := range e.crqHistoryScanned {
		if _, ok := liveIDs[sid]; !ok {
			delete(e.crqHistoryScanned, sid)
		}
	}
	e.crqRefreshMu.Unlock()
}

func hasActiveChangeRequest(items []domain.ChangeRequest) bool {
	for _, c := range items {
		if c.State == domain.ChangeRequestStateOpen ||
			c.State == domain.ChangeRequestStateDraft ||
			c.State == domain.ChangeRequestStateUnknown ||
			c.CIState == domain.ChangeRequestCIStateRunning ||
			c.CIState == domain.ChangeRequestCIStatePending {
			return true
		}
	}
	return false
}

const (
	maxCRQDeltaBufferBytes = 256 << 10
	maxCRQDeltaTotalBytes  = 1 << 20
	maxCRQDeltaKeys        = 64
)

type crqDeltaKey struct {
	streamID string
	turnID   string
	role     string
}

type crqDeltaBuffer struct {
	buf         strings.Builder
	truncated   bool
	partialTail bool
}

func isCRQWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func (b *crqDeltaBuffer) appendBounded(text string, totalRem int) int {
	if text == "" || b.truncated {
		return 0
	}
	rem := maxCRQDeltaBufferBytes - b.buf.Len()
	if totalRem < rem {
		rem = totalRem
	}
	if rem < 0 {
		rem = 0
	}
	if len(text) <= rem {
		b.buf.WriteString(text)
		return len(text)
	}
	if rem > 0 {
		b.buf.WriteString(text[:rem])
	}
	b.truncated = true
	// If the first dropped byte is non-whitespace, the trailing token in buf may
	// be a cut URL (e.g. ".../pull/4" before "0"); drop that trailing token on scan.
	if !isCRQWhitespace(text[rem]) {
		b.partialTail = true
	}
	return rem
}

func (b *crqDeltaBuffer) safeText() string {
	s := b.buf.String()
	if !b.partialTail {
		return s
	}
	end := len(s)
	for end > 0 && !isCRQWhitespace(s[end-1]) {
		end--
	}
	return s[:end]
}

func (rt *sessionRuntime) appendCRQDelta(streamID, turnID, role, text string) []string {
	key := crqDeltaKey{streamID: streamID, turnID: turnID, role: role}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.crqDeltaBufs == nil {
		rt.crqDeltaBufs = make(map[crqDeltaKey]*crqDeltaBuffer)
	}
	var flushed []string
	// Only flush earlier turns on the SAME stream; interleaved subagent streams stay isolated.
	for k, entry := range rt.crqDeltaBufs {
		if k.streamID == streamID && k.turnID != turnID {
			if s := entry.safeText(); s != "" {
				flushed = append(flushed, s)
			}
			rt.crqDeltaTotalBytes -= entry.buf.Len()
			delete(rt.crqDeltaBufs, k)
		}
	}
	entry, ok := rt.crqDeltaBufs[key]
	if !ok {
		if len(rt.crqDeltaBufs) >= maxCRQDeltaKeys {
			return flushed
		}
		entry = &crqDeltaBuffer{}
		rt.crqDeltaBufs[key] = entry
	}
	written := entry.appendBounded(text, maxCRQDeltaTotalBytes-rt.crqDeltaTotalBytes)
	rt.crqDeltaTotalBytes += written
	return flushed
}

func (rt *sessionRuntime) flushCRQDelta(streamID, turnID string) []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.crqDeltaBufs) == 0 {
		return nil
	}
	var flushed []string
	for k, entry := range rt.crqDeltaBufs {
		if k.streamID == streamID && k.turnID == turnID {
			if s := entry.safeText(); s != "" {
				flushed = append(flushed, s)
			}
			rt.crqDeltaTotalBytes -= entry.buf.Len()
			delete(rt.crqDeltaBufs, k)
		}
	}
	return flushed
}

func (rt *sessionRuntime) clearCRQDelta(streamID, turnID, role string) {
	key := crqDeltaKey{streamID: streamID, turnID: turnID, role: role}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if entry, ok := rt.crqDeltaBufs[key]; ok {
		rt.crqDeltaTotalBytes -= entry.buf.Len()
		delete(rt.crqDeltaBufs, key)
	}
}

func (e *Engine) scheduleSessionCRQRefresh(sessionID string) {
	if e.forge == nil || e.crqs == nil || sessionID == "" {
		return
	}
	e.crqRefreshMu.Lock()
	if e.crqRefreshing[sessionID] {
		e.crqRefreshMu.Unlock()
		return
	}
	if last, ok := e.crqLastRefresh[sessionID]; ok && time.Since(last) < crqBackgroundRefreshCooldown {
		e.crqRefreshMu.Unlock()
		return
	}
	e.crqRefreshing[sessionID] = true
	e.crqRefreshMu.Unlock()

	e.stateMu.RLock()
	if e.shuttingDown {
		e.stateMu.RUnlock()
		e.crqRefreshMu.Lock()
		delete(e.crqRefreshing, sessionID)
		e.crqRefreshMu.Unlock()
		return
	}
	e.wg.Add(1)
	e.stateMu.RUnlock()

	go func() {
		defer e.wg.Done()
		defer func() {
			e.crqRefreshMu.Lock()
			delete(e.crqRefreshing, sessionID)
			e.crqLastRefresh[sessionID] = time.Now()
			e.crqRefreshMu.Unlock()
		}()
		select {
		case e.crqSem <- struct{}{}:
			defer func() { <-e.crqSem }()
		case <-e.baseCtx.Done():
			return
		}
		ctx, cancel := context.WithTimeout(e.baseCtx, 25*time.Second)
		defer cancel()
		_ = e.syncSessionChangeRequests(ctx, sessionID, false)
	}()
}

func (e *Engine) ingestDetectedChangeRequestRefs(ctx context.Context, sessionID string, refs []crqEvidence) {
	existing, err := e.crqs.ListSessionChangeRequests(ctx, sessionID)
	if err != nil {
		return
	}
	projects := e.mapSessionRemotesToProjects(ctx, sessionID)
	var links []domain.ChangeRequest
	linked := make(map[string]bool)
	for _, c := range existing {
		linked[domain.ChangeRequestKey(c.Provider, c.Host, c.RepoPath, c.Number)] = true
	}
	for _, r := range refs {
		if !linked[r.key()] && len(linked) >= crqMaxEventRefsPerSession {
			continue
		}
		linked[r.key()] = true
		links = append(links, r.stub(projects[remoteRepoKey(r.Host, r.RepoPath)]))
	}
	if err := e.commitChangeRequestsAndPublish(ctx, sessionID, links); err != nil {
		return
	}
	// Resolve only visible links. A remembered unlink can veto the upsert.
	stored, err := e.crqs.ListSessionChangeRequests(ctx, sessionID)
	if err != nil {
		return
	}
	var updates []domain.ChangeRequest
	for _, item := range stored {
		if ctx.Err() != nil {
			break
		}
		key := domain.ChangeRequestKey(item.Provider, item.Host, item.RepoPath, item.Number)
		for _, r := range refs {
			if key == r.key() {
				if polled, _ := e.pollCRQ(ctx, item, false); polled != nil {
					updates = append(updates, *polled)
				}
				break
			}
		}
	}
	_ = e.commitChangeRequestsAndPublish(ctx, sessionID, updates)
}

func (e *Engine) pollCRQ(ctx context.Context, item domain.ChangeRequest, force bool) (*domain.ChangeRequest, error) {
	if !e.forge.IsTrustedHost(item.Provider, item.Host) {
		return nil, nil
	}
	p, err := e.forge.QueryByNumber(ctx, item.Provider, item.Host, item.RepoPath, item.Number, force)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, nil
	}
	if domain.ChangeRequestKey(p.Provider, p.Host, p.RepoPath, p.Number) != domain.ChangeRequestKey(item.Provider, item.Host, item.RepoPath, item.Number) {
		return nil, nil
	}
	out := *p
	out.Source = domain.ChangeRequestSourceEvent
	out.ProjectName = item.ProjectName
	return &out, nil
}

func (e *Engine) syncSessionChangeRequests(ctx context.Context, sessionID string, force bool) error {
	if e.crqs == nil || e.forge == nil {
		return nil
	}

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return err
	}
	sessionWTs, _ := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
	allProjects := appendProjectRefs(projects, sessionWTs.allRefs)
	knownGH, knownGL := e.forge.KnownHosts()

	remoteToProject := make(map[string]string)
	extraProbeHosts := make(map[domain.ForgeProvider][]string)
	type branchTarget struct {
		projectName string
		provider    domain.ForgeProvider
		host        string
		repoPath    string
		branch      string
	}
	var branchTargets []branchTarget

	if ri, ok := e.workspace.(gitRemoteInspector); ok && e.workspace != nil && len(allProjects) > 0 {
		view, inspectErr := e.workspace.InspectWorkspace(ctx, allProjects)
		if inspectErr == nil {
			for _, ps := range view.Projects {
				if ps.Project.Kind == domain.ProjectKindDir {
					continue
				}
				remotes, rErr := ri.ListGitRemotes(ctx, ps.Project)
				if rErr != nil || len(remotes) == 0 {
					continue
				}
				for _, rem := range remotes {
					key := remoteRepoKey(rem.Host, rem.RepoPath)
					if _, exists := remoteToProject[key]; !exists {
						remoteToProject[key] = ps.Project.Name
					}
					if prov := domain.InferForgeProviderForRepo(rem.Host, knownGH, knownGL); prov != "" {
						extraProbeHosts[prov] = append(extraProbeHosts[prov], rem.Host)
					}
				}
				if domain.IsDefaultBaseBranch(ps.Branch) {
					continue
				}
				primary := remotes[0]
				prov := domain.InferForgeProviderForRepo(primary.Host, knownGH, knownGL)
				if prov == "" {
					continue
				}
				branchTargets = append(branchTargets, branchTarget{
					projectName: ps.Project.Name,
					provider:    prov,
					host:        primary.Host,
					repoPath:    primary.RepoPath,
					branch:      ps.Branch,
				})
			}
		}
	}

	var queryErrors []error

	// Always delegate to ProbeStatus so TTL expiration and repo hosts on default branches stay fresh.
	if _, probeErr := e.forge.ProbeStatus(ctx, extraProbeHosts, force); probeErr != nil {
		queryErrors = append(queryErrors, probeErr)
	}

	var updates []domain.ChangeRequest
	seenKeys := make(map[string]struct{})

	// 1. Query PR/MRs by branch for attached repos and linked worktrees on trusted hosts.
	for _, bt := range branchTargets {
		if ctx.Err() != nil {
			break
		}
		if !e.forge.IsTrustedHost(bt.provider, bt.host) {
			continue
		}
		items, qErr := e.forge.QueryByBranch(ctx, bt.provider, bt.host, bt.repoPath, bt.branch, force)
		if qErr != nil {
			queryErrors = append(queryErrors, qErr)
			continue
		}
		for _, item := range items {
			if item.Branch != bt.branch || item.Provider != bt.provider || remoteRepoKey(item.Host, item.RepoPath) != remoteRepoKey(bt.host, bt.repoPath) {
				continue
			}
			item.Source = domain.ChangeRequestSourceBranch
			item.ProjectName = bt.projectName
			// Only mark authoritative items as fully refreshed so partial list items
			// still fall through to QueryByNumber for missing CI details.
			if item.Authoritative {
				k := domain.ChangeRequestKey(item.Provider, item.Host, item.RepoPath, item.Number)
				seenKeys[k] = struct{}{}
			}
			updates = append(updates, item)
		}
	}

	// Publish branch results before replay so even an earlier event lookup
	// or a concurrent cleanup cannot weaken a verified branch association.
	if err := e.commitChangeRequestsAndPublish(ctx, sessionID, updates); err != nil {
		return err
	}
	existing, err := e.crqs.ListSessionChangeRequests(ctx, sessionID)
	if err != nil {
		return err
	}
	e.crqRefreshMu.Lock()
	alreadyScanned := e.crqHistoryScanned[sessionID]
	e.crqRefreshMu.Unlock()
	legacy := false
	for _, item := range existing {
		if item.Source == domain.ChangeRequestSourceEvent {
			legacy = true
			break
		}
	}
	if force || !alreadyScanned && (legacy || len(existing) == 0) {
		refs, discard, scanErr := e.scanCRQHistory(ctx, sessionID, crqHosts{knownGH, knownGL}, existing)
		if scanErr != nil {
			return scanErr
		}
		var found []domain.ChangeRequest
		for _, ref := range refs {
			if _, ok := seenKeys[ref.key()]; ok {
				continue
			}
			found = append(found, ref.stub(remoteToProject[remoteRepoKey(ref.Host, ref.RepoPath)]))
		}
		if err := e.commitChangeRequestsAndPublish(ctx, sessionID, found); err != nil {
			return err
		}
		if len(discard) > 0 {
			if err := e.pruneLegacyCRQs(ctx, sessionID, discard); err != nil {
				return err
			}
		}
		e.crqRefreshMu.Lock()
		e.crqHistoryScanned[sessionID] = true
		e.crqRefreshMu.Unlock()
		existing, err = e.crqs.ListSessionChangeRequests(ctx, sessionID)
		if err != nil {
			return err
		}
	}
	// Refresh status without attributing any new links to a status lookup.
	updates = nil
	for _, item := range existing {
		if ctx.Err() != nil {
			break
		}
		k := domain.ChangeRequestKey(item.Provider, item.Host, item.RepoPath, item.Number)
		if _, ok := seenKeys[k]; ok {
			continue
		}
		item.ProjectName = remoteToProject[remoteRepoKey(item.Host, item.RepoPath)]
		polled, pollErr := e.pollCRQ(ctx, item, force)
		if pollErr != nil {
			queryErrors = append(queryErrors, pollErr)
			continue
		}
		if polled != nil {
			updates = append(updates, *polled)
		}
	}
	if err := e.commitChangeRequestsAndPublish(ctx, sessionID, updates); err != nil {
		return err
	}
	if force {
		if len(queryErrors) > 0 {
			return fmt.Errorf("refresh change request status: %w", errors.Join(queryErrors...))
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) commitChangeRequestsAndPublish(
	ctx context.Context,
	sessionID string,
	items []domain.ChangeRequest,
) error {
	if e.crqs == nil || len(items) == 0 {
		return nil
	}
	e.commitPublishMu.Lock()
	seq, changed, err := e.crqs.UpsertSessionChangeRequests(ctx, sessionID, items)
	if err == nil && changed {
		e.publishShellUpsert(sessionID, seq)
	}
	e.commitPublishMu.Unlock()
	return err
}

func (e *Engine) mapSessionRemotesToProjects(ctx context.Context, sessionID string) map[string]string {
	out := make(map[string]string)
	ri, ok := e.workspace.(gitRemoteInspector)
	if !ok {
		return out
	}
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return out
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return out
	}
	sessionWTs, _ := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
	for _, p := range appendProjectRefs(projects, sessionWTs.allRefs) {
		if p.Kind == domain.ProjectKindDir {
			continue
		}
		remotes, rErr := ri.ListGitRemotes(ctx, p)
		if rErr != nil {
			continue
		}
		for _, rem := range remotes {
			key := remoteRepoKey(rem.Host, rem.RepoPath)
			if _, exists := out[key]; !exists {
				out[key] = p.Name
			}
		}
	}
	return out
}

func remoteRepoKey(host, repoPath string) string {
	return strings.ToLower(strings.TrimSpace(host)) + "|" + strings.ToLower(strings.Trim(strings.TrimSpace(repoPath), "/"))
}

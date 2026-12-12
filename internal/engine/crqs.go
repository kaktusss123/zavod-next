package engine

import (
	"bytes"
	"context"
	"encoding/json"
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

func (e *Engine) scheduleEventChangeRequestScan(events []domain.StreamEvent) {
	if e.crqs == nil || e.forge == nil || len(events) == 0 {
		return
	}
	type taggedRef struct {
		ref         domain.ChangeRequestRef
		fromMessage bool
	}
	var (
		sessionID string
		toolTexts []string
		msgTexts  []string
	)

	for _, ev := range events {
		if ev.SessionID == "" || len(ev.PayloadJSON) == 0 {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindToolCall:
			if !bytes.Contains(ev.PayloadJSON, []byte("http://")) && !bytes.Contains(ev.PayloadJSON, []byte("https://")) {
				continue
			}
			var p domain.ToolCallEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil && isChangeRequestRelevantTool(p) {
				for _, s := range []string{p.RawArguments, p.Output, p.Summary} {
					if strings.Contains(s, "http://") || strings.Contains(s, "https://") {
						toolTexts = append(toolTexts, s)
						sessionID = ev.SessionID
					}
				}
			}
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				rt := e.getOrCreateRuntime(ev.SessionID)
				if p.Delta {
					for _, flushed := range rt.appendCRQDelta(ev.StreamID, ev.TurnID, p.Role, p.Text) {
						if strings.Contains(flushed, "http://") || strings.Contains(flushed, "https://") {
							msgTexts = append(msgTexts, flushed)
							sessionID = ev.SessionID
						}
					}
					continue
				}
				if strings.TrimSpace(p.Text) != "" {
					rt.clearCRQDelta(ev.StreamID, ev.TurnID, p.Role)
					if strings.Contains(p.Text, "http://") || strings.Contains(p.Text, "https://") {
						msgTexts = append(msgTexts, p.Text)
						sessionID = ev.SessionID
					}
				}
			}
		case domain.StreamEventKindTurn:
			var p domain.TurnEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil && isTerminalTurnStatus(p.Status) {
				rt := e.getOrCreateRuntime(ev.SessionID)
				for _, flushed := range rt.flushCRQDelta(ev.StreamID, ev.TurnID) {
					if strings.Contains(flushed, "http://") || strings.Contains(flushed, "https://") {
						msgTexts = append(msgTexts, flushed)
						sessionID = ev.SessionID
					}
				}
			}
		}
	}
	if sessionID == "" || (len(toolTexts) == 0 && len(msgTexts) == 0) {
		return
	}

	knownGH, knownGL := e.forge.KnownHosts()
	var tagged []taggedRef
	seen := make(map[string]struct{})
	addFrom := func(texts []string, fromMsg bool) {
		for _, t := range texts {
			for _, ref := range domain.ExtractChangeRequestRefs(t, knownGH, knownGL) {
				k := domain.ChangeRequestKey(ref.Provider, ref.Host, ref.RepoPath, ref.Number)
				if _, dup := seen[k]; dup {
					continue
				}
				seen[k] = struct{}{}
				tagged = append(tagged, taggedRef{ref: ref, fromMessage: fromMsg})
				if len(tagged) >= crqMaxEventRefsPerSession*2 {
					return
				}
			}
		}
	}
	addFrom(toolTexts, false)
	addFrom(msgTexts, true)
	if len(tagged) == 0 {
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
		select {
		case e.crqSem <- struct{}{}:
			defer func() { <-e.crqSem }()
		case <-e.baseCtx.Done():
			return
		}
		ctx, cancel := context.WithTimeout(e.baseCtx, 25*time.Second)
		defer cancel()
		remoteToProject := e.mapSessionRemotesToProjects(ctx, sessionID)
		hasAttachedRepos := len(remoteToProject) > 0
		var accepted []domain.ChangeRequestRef
		for _, item := range tagged {
			// When a session has attached git repos, ignore unrelated PR links mentioned
			// in chat prose unless they belong to one of the session's remotes.
			if item.fromMessage && hasAttachedRepos {
				if _, matched := remoteToProject[remoteRepoKey(item.ref.Host, item.ref.RepoPath)]; !matched {
					continue
				}
			}
			accepted = append(accepted, item.ref)
		}
		if len(accepted) > 0 {
			e.ingestDetectedChangeRequestRefs(ctx, sessionID, accepted)
		}
	}()
}

// isChangeRequestRelevantTool filters out read-only file/search/grep tools whose outputs
// frequently contain unrelated historical PR links (changelogs, docs, git log).
func isChangeRequestRelevantTool(p domain.ToolCallEventPayload) bool {
	tool := strings.ToLower(strings.TrimSpace(p.Name))
	switch tool {
	case "read", "read_file", "view_file", "grep", "grep_search", "rg", "find", "find_by_name", "list_dir", "list_files", "search_web", "web_search":
		return false
	}
	// If the command explicitly mentions gh/glab or PR/MR creation/viewing, always allow.
	combined := strings.ToLower(p.RawArguments + " " + p.Summary)
	if strings.Contains(combined, "gh ") || strings.Contains(combined, "glab ") ||
		strings.Contains(combined, "/pull/") || strings.Contains(combined, "/merge_requests/") {
		return true
	}
	// Allow shell/exec/bash outputs when reasonably bounded (avoiding huge log dumps).
	if len(p.Output) > 32*1024 {
		return false
	}
	return tool == "" || tool == "bash" || tool == "shell" || tool == "exec" || tool == "run_command" || tool == "terminal"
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

func (e *Engine) ingestDetectedChangeRequestRefs(
	ctx context.Context,
	sessionID string,
	refs []domain.ChangeRequestRef,
) {
	if e.crqs == nil || len(refs) == 0 {
		return
	}
	existing, _ := e.crqs.ListSessionChangeRequests(ctx, sessionID)
	if len(existing) >= crqMaxEventRefsPerSession {
		return
	}
	remoteToProject := e.mapSessionRemotesToProjects(ctx, sessionID)

	now := time.Now().UTC()
	remaining := crqMaxEventRefsPerSession - len(existing)
	stubs := make([]domain.ChangeRequest, 0, min(len(refs), remaining))
	var pollRefs []domain.ChangeRequestRef
	for _, ref := range refs {
		if len(stubs) >= remaining {
			break
		}
		projName := remoteToProject[remoteRepoKey(ref.Host, ref.RepoPath)]
		stubs = append(stubs, domain.ChangeRequest{
			Provider:    ref.Provider,
			Host:        ref.Host,
			RepoPath:    ref.RepoPath,
			Number:      ref.Number,
			ProjectName: projName,
			URL:         ref.URL,
			State:       domain.ChangeRequestStateUnknown,
			CIState:     domain.ChangeRequestCIStateUnknown,
			Source:      domain.ChangeRequestSourceEvent,
			UpdatedAt:   now,
		})
		// Security boundary: only send authenticated CLI queries to explicitly trusted hosts.
		if e.forge != nil && e.forge.IsTrustedHost(ref.Provider, ref.Host) {
			pollRefs = append(pollRefs, ref)
		}
	}
	e.commitChangeRequestsAndPublish(ctx, sessionID, stubs)

	if e.forge == nil || len(pollRefs) == 0 {
		return
	}
	var enriched []domain.ChangeRequest
	for _, ref := range pollRefs {
		if ctx.Err() != nil {
			break
		}
		item, err := e.forge.QueryByNumber(ctx, ref.Provider, ref.Host, ref.RepoPath, ref.Number, false)
		if err != nil || item == nil {
			continue
		}
		item.ProjectName = remoteToProject[remoteRepoKey(item.Host, item.RepoPath)]
		enriched = append(enriched, *item)
	}
	if len(enriched) > 0 {
		e.commitChangeRequestsAndPublish(ctx, sessionID, enriched)
	}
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

	// Always delegate to ProbeStatus so TTL expiration and repo hosts on default branches stay fresh.
	_, _ = e.forge.ProbeStatus(ctx, extraProbeHosts, force)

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
			continue
		}
		for _, item := range items {
			item.ProjectName = bt.projectName
			k := domain.ChangeRequestKey(item.Provider, item.Host, item.RepoPath, item.Number)
			seenKeys[k] = struct{}{}
			updates = append(updates, item)
		}
	}

	// 2. Scan bounded session history for PR/MR URLs once per session (or on explicit force refresh).
	existing, _ := e.crqs.ListSessionChangeRequests(ctx, sessionID)
	e.crqRefreshMu.Lock()
	alreadyScanned := e.crqHistoryScanned[sessionID]
	e.crqRefreshMu.Unlock()

	if force || (!alreadyScanned && len(existing) == 0) {
		events, evErr := e.readRecentSessionEventsForCRQ(ctx, sessionID, crqHistoryScanEventLimit)
		if evErr == nil {
			e.crqRefreshMu.Lock()
			e.crqHistoryScanned[sessionID] = true
			e.crqRefreshMu.Unlock()

			refs := extractCRQRefsFromEventsFiltered(events, knownGH, knownGL, remoteToProject)
			now := time.Now().UTC()
			for _, ref := range refs {
				k := domain.ChangeRequestKey(ref.Provider, ref.Host, ref.RepoPath, ref.Number)
				if _, already := seenKeys[k]; already {
					continue
				}
				seenKeys[k] = struct{}{}
				projName := remoteToProject[remoteRepoKey(ref.Host, ref.RepoPath)]
				if e.forge.IsTrustedHost(ref.Provider, ref.Host) {
					if polled, pErr := e.forge.QueryByNumber(ctx, ref.Provider, ref.Host, ref.RepoPath, ref.Number, force); pErr == nil && polled != nil {
						polled.ProjectName = projName
						updates = append(updates, *polled)
						continue
					}
				}
				updates = append(updates, domain.ChangeRequest{
					Provider:    ref.Provider,
					Host:        ref.Host,
					RepoPath:    ref.RepoPath,
					Number:      ref.Number,
					ProjectName: projName,
					URL:         ref.URL,
					State:       domain.ChangeRequestStateUnknown,
					CIState:     domain.ChangeRequestCIStateUnknown,
					Source:      domain.ChangeRequestSourceEvent,
					UpdatedAt:   now,
				})
			}
		}
	}

	// 3. Re-poll already tracked event-sourced CRQs on trusted hosts that weren't covered by branch lookup.
	for _, ex := range existing {
		if ctx.Err() != nil {
			break
		}
		k := domain.ChangeRequestKey(ex.Provider, ex.Host, ex.RepoPath, ex.Number)
		if _, already := seenKeys[k]; already {
			continue
		}
		seenKeys[k] = struct{}{}
		if !e.forge.IsTrustedHost(ex.Provider, ex.Host) {
			continue
		}
		polled, pErr := e.forge.QueryByNumber(ctx, ex.Provider, ex.Host, ex.RepoPath, ex.Number, force)
		if pErr != nil || polled == nil {
			continue
		}
		if polled.ProjectName == "" {
			polled.ProjectName = remoteToProject[remoteRepoKey(polled.Host, polled.RepoPath)]
		}
		updates = append(updates, *polled)
	}

	if len(updates) > 0 {
		e.commitChangeRequestsAndPublish(ctx, sessionID, updates)
	}
	return nil
}

func (e *Engine) commitChangeRequestsAndPublish(
	ctx context.Context,
	sessionID string,
	items []domain.ChangeRequest,
) {
	if e.crqs == nil || len(items) == 0 {
		return
	}
	e.commitPublishMu.Lock()
	seq, changed, err := e.crqs.UpsertSessionChangeRequests(ctx, sessionID, items)
	if err == nil && changed {
		e.publishShellUpsert(sessionID, seq)
	}
	e.commitPublishMu.Unlock()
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

func (e *Engine) readRecentSessionEventsForCRQ(ctx context.Context, sessionID string, tailLimit int) ([]domain.StreamEvent, error) {
	// Walk forward in bounded batches keeping only the trailing tailLimit events so long
	// pre-existing sessions find PRs created near the end without unbounded memory allocation.
	var (
		afterSeq int64
		ring     []domain.StreamEvent
	)
	const maxBatches = 20
	for batch := 0; batch < maxBatches; batch++ {
		events, hasMore, err := e.store.ReadEventsAfter(ctx, sessionID, afterSeq, tailLimit)
		if err != nil {
			return nil, err
		}
		if len(events) == 0 {
			break
		}
		afterSeq = events[len(events)-1].Seq
		if len(events) >= tailLimit {
			ring = events[len(events)-tailLimit:]
		} else {
			ring = append(ring, events...)
			if len(ring) > tailLimit {
				ring = ring[len(ring)-tailLimit:]
			}
		}
		if !hasMore {
			break
		}
	}
	return ring, nil
}

func extractCRQRefsFromEvents(
	events []domain.StreamEvent,
	knownGH, knownGL map[string]struct{},
) []domain.ChangeRequestRef {
	return extractCRQRefsFromEventsFiltered(events, knownGH, knownGL, nil)
}

func extractCRQRefsFromEventsFiltered(
	events []domain.StreamEvent,
	knownGH, knownGL map[string]struct{},
	remoteToProject map[string]string,
) []domain.ChangeRequestRef {
	seen := make(map[string]struct{})
	var out []domain.ChangeRequestRef
	hasAttachedRepos := len(remoteToProject) > 0
	add := func(text string, fromMsg bool) {
		if len(out) >= crqMaxEventRefsPerSession {
			return
		}
		for _, ref := range domain.ExtractChangeRequestRefs(text, knownGH, knownGL) {
			if fromMsg && hasAttachedRepos {
				if _, matched := remoteToProject[remoteRepoKey(ref.Host, ref.RepoPath)]; !matched {
					continue
				}
			}
			k := domain.ChangeRequestKey(ref.Provider, ref.Host, ref.RepoPath, ref.Number)
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, ref)
			if len(out) >= crqMaxEventRefsPerSession {
				return
			}
		}
	}
	deltaBufs := make(map[crqDeltaKey]*crqDeltaBuffer)
	var deltaOrder []crqDeltaKey
	deltaTotalBytes := 0
	hasFinalMsg := make(map[crqDeltaKey]bool)

	for _, ev := range events {
		if len(ev.PayloadJSON) == 0 {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindToolCall:
			if !bytes.Contains(ev.PayloadJSON, []byte("http://")) && !bytes.Contains(ev.PayloadJSON, []byte("https://")) {
				continue
			}
			var p domain.ToolCallEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil && isChangeRequestRelevantTool(p) {
				add(p.RawArguments, false)
				add(p.Output, false)
				add(p.Summary, false)
			}
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				dk := crqDeltaKey{streamID: ev.StreamID, turnID: ev.TurnID, role: p.Role}
				if p.Delta {
					buf, ok := deltaBufs[dk]
					if !ok {
						buf = &crqDeltaBuffer{}
						deltaBufs[dk] = buf
						deltaOrder = append(deltaOrder, dk)
					}
					deltaTotalBytes += buf.appendBounded(p.Text, maxCRQDeltaTotalBytes-deltaTotalBytes)
					continue
				}
				if strings.TrimSpace(p.Text) != "" {
					hasFinalMsg[dk] = true
					if strings.Contains(p.Text, "http://") || strings.Contains(p.Text, "https://") {
						add(p.Text, true)
					}
				}
			}
		}
	}
	for _, dk := range deltaOrder {
		if hasFinalMsg[dk] {
			continue
		}
		if text := deltaBufs[dk].safeText(); strings.Contains(text, "http://") || strings.Contains(text, "https://") {
			add(text, true)
		}
	}
	return out
}

func remoteRepoKey(host, repoPath string) string {
	return strings.ToLower(strings.TrimSpace(host)) + "|" + strings.ToLower(strings.Trim(strings.TrimSpace(repoPath), "/"))
}

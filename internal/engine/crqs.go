package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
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
			prov := domain.InferForgeProvider(rem.Host, knownGH, knownGL)
			if prov == "" {
				// Non-GitHub custom hosts in enterprise setups default to GitLab candidates when
				// their hostname resembles a git forge (git.* or gitlab.*).
				if strings.HasPrefix(rem.Host, "git.") {
					prov = domain.ForgeProviderGitLab
				} else {
					continue
				}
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

	// Build non-blocking forge issues for attached repos from cached probe state.
	if cached, ok := e.forge.CachedStatus(); ok {
		view.ForgeIssues = e.computeWorkspaceForgeIssues(ctx, projects, cached)
	}

	// Trigger a non-blocking background refresh (respecting cache TTL).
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
		prov := domain.InferForgeProvider(rem.Host, knownGH, knownGL)
		if prov == "" && strings.HasPrefix(rem.Host, "git.") {
			prov = domain.ForgeProviderGitLab
		}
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

func (e *Engine) scheduleEventChangeRequestScan(events []domain.StreamEvent) {
	if e.crqs == nil || e.forge == nil || len(events) == 0 {
		return
	}
	var (
		sessionID string
		texts     []string
	)
	for _, ev := range events {
		if ev.SessionID == "" || len(ev.PayloadJSON) == 0 {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindToolCall:
			var p domain.ToolCallEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				for _, s := range []string{p.RawArguments, p.Output, p.Summary} {
					if strings.Contains(s, "http://") || strings.Contains(s, "https://") {
						texts = append(texts, s)
						sessionID = ev.SessionID
					}
				}
			}
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				if strings.Contains(p.Text, "http://") || strings.Contains(p.Text, "https://") {
					texts = append(texts, p.Text)
					sessionID = ev.SessionID
				}
			}
		}
	}
	if sessionID == "" || len(texts) == 0 {
		return
	}

	knownGH, knownGL := e.forge.KnownHosts()
	var refs []domain.ChangeRequestRef
	for _, t := range texts {
		refs = append(refs, domain.ExtractChangeRequestRefs(t, knownGH, knownGL)...)
	}
	if len(refs) == 0 {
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
		ctx, cancel := context.WithTimeout(e.baseCtx, 25*time.Second)
		defer cancel()
		e.ingestDetectedChangeRequestRefs(ctx, sessionID, refs)
	}()
}

func (e *Engine) scheduleSessionCRQRefresh(sessionID string) {
	if e.forge == nil || e.crqs == nil || sessionID == "" {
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
	remoteToProject := e.mapSessionRemotesToProjects(ctx, sessionID)

	now := time.Now().UTC()
	stubs := make([]domain.ChangeRequest, 0, len(refs))
	for _, ref := range refs {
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
	}
	e.commitChangeRequestsAndPublish(ctx, sessionID, stubs)

	if e.forge == nil {
		return
	}
	var enriched []domain.ChangeRequest
	for _, ref := range refs {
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

	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return err
	}
	sessionWTs, _ := e.resolveSessionWorktrees(ctx, sessionID, projects)
	allProjects := appendProjectRefs(projects, sessionWTs.allRefs)
	knownGH, knownGL := e.forge.KnownHosts()

	remoteToProject := make(map[string]string)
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
				}
				if domain.IsDefaultBaseBranch(ps.Branch) {
					continue
				}
				primary := remotes[0]
				prov := domain.InferForgeProvider(primary.Host, knownGH, knownGL)
				if prov == "" && strings.HasPrefix(primary.Host, "git.") {
					prov = domain.ForgeProviderGitLab
				}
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

	// Ensure probe status cache is warmed once so workspace issues are accurate.
	if _, hasCached := e.forge.CachedStatus(); !hasCached {
		extra := make(map[domain.ForgeProvider][]string)
		for _, bt := range branchTargets {
			extra[bt.provider] = append(extra[bt.provider], bt.host)
		}
		_, _ = e.forge.ProbeStatus(ctx, extra, false)
	}

	var updates []domain.ChangeRequest
	seenKeys := make(map[string]struct{})

	// 1. Query PR/MRs by branch for attached repos and linked worktrees.
	for _, bt := range branchTargets {
		if ctx.Err() != nil {
			break
		}
		items, qErr := e.forge.QueryByBranch(ctx, bt.provider, bt.host, bt.repoPath, bt.branch, force)
		if qErr != nil {
			continue
		}
		for _, item := range items {
			item.ProjectName = bt.projectName
			k := fmt.Sprintf("%s|%s|%s|%d", item.Provider, strings.ToLower(item.Host), strings.ToLower(item.RepoPath), item.Number)
			seenKeys[k] = struct{}{}
			updates = append(updates, item)
		}
	}

	// 2. Scan historical session events for PR/MR URLs on explicit refresh or when store has none yet.
	existing, _ := e.crqs.ListSessionChangeRequests(ctx, sessionID)
	if force || len(existing) == 0 {
		events, _, evErr := e.store.ReadEventsAfter(ctx, sessionID, 0, 0)
		if evErr == nil {
			refs := extractCRQRefsFromEvents(events, knownGH, knownGL)
			now := time.Now().UTC()
			for _, ref := range refs {
				k := fmt.Sprintf("%s|%s|%s|%d", ref.Provider, strings.ToLower(ref.Host), strings.ToLower(ref.RepoPath), ref.Number)
				if _, already := seenKeys[k]; already {
					continue
				}
				seenKeys[k] = struct{}{}
				projName := remoteToProject[remoteRepoKey(ref.Host, ref.RepoPath)]
				if polled, pErr := e.forge.QueryByNumber(ctx, ref.Provider, ref.Host, ref.RepoPath, ref.Number, force); pErr == nil && polled != nil {
					polled.ProjectName = projName
					updates = append(updates, *polled)
				} else {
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
	}

	// 3. Re-poll already tracked event-sourced CRQs that weren't covered by branch lookup.
	for _, ex := range existing {
		if ctx.Err() != nil {
			break
		}
		k := fmt.Sprintf("%s|%s|%s|%d", ex.Provider, strings.ToLower(ex.Host), strings.ToLower(ex.RepoPath), ex.Number)
		if _, already := seenKeys[k]; already {
			continue
		}
		seenKeys[k] = struct{}{}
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
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return out
	}
	sessionWTs, _ := e.resolveSessionWorktrees(ctx, sessionID, projects)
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

func extractCRQRefsFromEvents(
	events []domain.StreamEvent,
	knownGH, knownGL map[string]struct{},
) []domain.ChangeRequestRef {
	seen := make(map[string]struct{})
	var out []domain.ChangeRequestRef
	add := func(text string) {
		for _, ref := range domain.ExtractChangeRequestRefs(text, knownGH, knownGL) {
			k := fmt.Sprintf("%s|%s|%s|%d", ref.Provider, strings.ToLower(ref.Host), strings.ToLower(ref.RepoPath), ref.Number)
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, ref)
		}
	}
	for _, ev := range events {
		if len(ev.PayloadJSON) == 0 {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindToolCall:
			var p domain.ToolCallEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				add(p.RawArguments)
				add(p.Output)
				add(p.Summary)
			}
		case domain.StreamEventKindMessage:
			var p domain.MessageEventPayload
			if json.Unmarshal(ev.PayloadJSON, &p) == nil {
				add(p.Text)
			}
		}
	}
	return out
}

func remoteRepoKey(host, repoPath string) string {
	return strings.ToLower(strings.TrimSpace(host)) + "|" + strings.ToLower(strings.Trim(strings.TrimSpace(repoPath), "/"))
}

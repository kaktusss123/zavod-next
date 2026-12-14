package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// maxWorktreeListBytes bounds stdout from `git worktree list --porcelain`
// (~1500+ worktree entries) while remaining safely capped.
const (
	maxWorktreeListBytes     = 256 * 1024
	worktreeCreateGitTimeout = 30 * time.Second
)

type porcelainWorktreeEntry struct {
	path    string
	headSHA string
	branch  string
}

// ListLinkedWorktreeCandidates enumerates linked Git worktree metadata directly from
// p's verified .git/worktrees directory without spawning `git worktree list` or running
// full per-worktree reverse-ownership checks. HeadSHA is populated directly from HEAD
// for detached worktrees (empty for branch-attached worktrees). Callers MUST verify any
// candidate via VerifyLinkedWorktree before authorizing access to it.
func (i *Inspector) ListLinkedWorktreeCandidates(ctx context.Context, p domain.ProjectRef) ([]domain.WorkspaceWorktreeStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.Kind != domain.ProjectKindRepo {
		return nil, nil
	}

	vp, err := verifyProjectDir(p)
	if err != nil {
		return nil, nil
	}
	defer vp.close()
	if vp.kind != domain.ProjectKindRepo || vp.gitDirInfo == nil {
		return nil, nil
	}

	return i.readLinkedWorktreeCandidates(ctx, vp)
}

func (i *Inspector) readLinkedWorktreeCandidates(ctx context.Context, vp *verifiedProject) ([]domain.WorkspaceWorktreeStatus, error) {
	gitRoot, err := vp.root.OpenRoot(".git")
	if err != nil {
		return nil, nil
	}
	defer func() { _ = gitRoot.Close() }()

	wtRoot, err := gitRoot.OpenRoot("worktrees")
	if err != nil {
		return nil, nil
	}
	defer func() { _ = wtRoot.Close() }()

	dirFile, err := wtRoot.Open(".")
	if err != nil {
		return nil, nil
	}
	entries, readErr := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if readErr != nil || len(entries) == 0 {
		return nil, nil
	}
	sort.Slice(entries, func(a, b int) bool {
		return entries[a].Name() < entries[b].Name()
	})

	seen := map[string]struct{}{
		vp.canonicalPath: {},
	}
	out := make([]domain.WorkspaceWorktreeStatus, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		gitDirData, err := readBoundedFromRoot(wtRoot, filepath.Join(name, "gitdir"), maxGitFileBytes)
		if err != nil {
			continue
		}
		rawGitFile := strings.TrimSpace(strings.SplitN(string(gitDirData), "\n", 2)[0])
		if rawGitFile == "" {
			continue
		}
		if !filepath.IsAbs(rawGitFile) {
			rawGitFile = filepath.Join(vp.gitDirPath, "worktrees", name, rawGitFile)
		}
		cleanGitFile := filepath.Clean(rawGitFile)
		if filepath.Base(cleanGitFile) != ".git" {
			continue
		}
		wtRawPath := filepath.Dir(cleanGitFile)
		canonical, err := filepath.EvalSymlinks(wtRawPath)
		if err != nil {
			continue
		}
		canonical = filepath.Clean(canonical)
		if _, dup := seen[canonical]; dup {
			continue
		}
		seen[canonical] = struct{}{}
		if i.isProtectedSecretPath(canonical) {
			continue
		}

		var branch, headSHA string
		if headData, headErr := readBoundedFromRoot(wtRoot, filepath.Join(name, "HEAD"), maxGitFileBytes); headErr == nil {
			headLine := strings.TrimSpace(strings.SplitN(string(headData), "\n", 2)[0])
			const refPrefix = "ref: refs/heads/"
			switch {
			case strings.HasPrefix(headLine, refPrefix):
				branch = strings.TrimSpace(strings.TrimPrefix(headLine, refPrefix))
			case headLine != "" && !strings.HasPrefix(headLine, "ref:"):
				headSHA = headLine
			}
		}

		out = append(out, domain.WorkspaceWorktreeStatus{
			Name:    filepath.Base(canonical),
			Path:    canonical,
			Branch:  branch,
			HeadSHA: headSHA,
		})
	}
	return out, nil
}

// VerifyLinkedWorktree performs full reverse-gitdir and common-dir ownership verification
// for a single linked worktree candidate against parent.
func (i *Inspector) VerifyLinkedWorktree(
	ctx context.Context,
	parent domain.ProjectRef,
	candidate domain.WorkspaceWorktreeStatus,
) (domain.WorkspaceWorktreeStatus, bool, error) {
	if err := ctx.Err(); err != nil {
		return domain.WorkspaceWorktreeStatus{}, false, err
	}
	if parent.Kind != domain.ProjectKindRepo {
		return domain.WorkspaceWorktreeStatus{}, false, nil
	}
	vp, err := verifyProjectDir(parent)
	if err != nil {
		return domain.WorkspaceWorktreeStatus{}, false, nil
	}
	defer vp.close()
	if vp.kind != domain.ProjectKindRepo || vp.gitDirInfo == nil {
		return domain.WorkspaceWorktreeStatus{}, false, nil
	}
	verified, ok := i.verifyLinkedWorktreeWithParent(vp, candidate)
	return verified, ok, nil
}

func (i *Inspector) verifyLinkedWorktreeWithParent(
	parentVP *verifiedProject,
	candidate domain.WorkspaceWorktreeStatus,
) (domain.WorkspaceWorktreeStatus, bool) {
	canonical, err := filepath.EvalSymlinks(candidate.Path)
	if err != nil {
		return domain.WorkspaceWorktreeStatus{}, false
	}
	canonical = filepath.Clean(canonical)
	if canonical == parentVP.canonicalPath || i.isProtectedSecretPath(canonical) {
		return domain.WorkspaceWorktreeStatus{}, false
	}

	wtRef := domain.ProjectRef{
		Name:          filepath.Base(canonical),
		CanonicalPath: canonical,
		Kind:          domain.ProjectKindWorktree,
	}
	wtVP, err := verifyProjectDir(wtRef)
	if err != nil {
		return domain.WorkspaceWorktreeStatus{}, false
	}
	wtKind := wtVP.kind
	wtCanonical := wtVP.canonicalPath
	var dotGitModTime time.Time
	if wtVP.dotGitInfo != nil {
		dotGitModTime = wtVP.dotGitInfo.ModTime().UTC()
	}
	ownsParent := false
	if wtKind == domain.ProjectKindWorktree && wtVP.commonDirFile != nil {
		if commonInfo, statErr := wtVP.commonDirFile.Stat(); statErr == nil {
			ownsParent = os.SameFile(parentVP.gitDirInfo, commonInfo)
		}
	}
	wtVP.close()
	if !ownsParent || i.isProtectedSecretPath(wtCanonical) {
		return domain.WorkspaceWorktreeStatus{}, false
	}
	return domain.WorkspaceWorktreeStatus{
		Name:          filepath.Base(wtCanonical),
		Path:          wtCanonical,
		Branch:        candidate.Branch,
		HeadSHA:       candidate.HeadSHA,
		DotGitModTime: dotGitModTime,
	}, true
}

// ListLinkedWorktrees returns verified linked Git worktrees belonging to p
// (excluding p itself, protected secret paths, and any worktree whose
// reverse gitdir or common-dir ownership check against p fails). HeadSHA is
// populated for detached HEADs; branch-attached worktrees report Branch.
func (i *Inspector) ListLinkedWorktrees(ctx context.Context, p domain.ProjectRef) ([]domain.WorkspaceWorktreeStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.Kind != domain.ProjectKindRepo {
		return nil, nil
	}

	vp, err := verifyProjectDir(p)
	if err != nil {
		return nil, nil
	}
	defer vp.close()
	if vp.kind != domain.ProjectKindRepo || vp.gitDirInfo == nil {
		return nil, nil
	}

	candidates, err := i.readLinkedWorktreeCandidates(ctx, vp)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}

	if len(candidates) <= 2 {
		out := make([]domain.WorkspaceWorktreeStatus, 0, len(candidates))
		for _, cand := range candidates {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if verified, ok := i.verifyLinkedWorktreeWithParent(vp, cand); ok {
				out = append(out, verified)
			}
		}
		return out, nil
	}

	const maxConcurrentVerify = 8
	results := make([]domain.WorkspaceWorktreeStatus, len(candidates))
	valid := make([]bool, len(candidates))
	sem := make(chan struct{}, min(len(candidates), maxConcurrentVerify))
	var wg sync.WaitGroup
	for idx, cand := range candidates {
		if err := ctx.Err(); err != nil {
			wg.Wait()
			return nil, err
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(pos int, c domain.WorkspaceWorktreeStatus) {
			defer wg.Done()
			defer func() { <-sem }()
			if verified, ok := i.verifyLinkedWorktreeWithParent(vp, c); ok {
				results[pos] = verified
				valid[pos] = true
			}
		}(idx, cand)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	out := make([]domain.WorkspaceWorktreeStatus, 0, len(candidates))
	for idx := range results {
		if valid[idx] {
			out = append(out, results[idx])
		}
	}
	return out, nil
}

// InspectWorktree inspects a verified linked worktree and computes its commit lead
// ahead of baseBranch when both branches are known and distinct.
func (i *Inspector) InspectWorktree(ctx context.Context, wt domain.ProjectRef, baseBranch string) domain.WorkspaceWorktreeStatus {
	ps := i.inspectSingleProject(ctx, wt)
	out := domain.WorkspaceWorktreeStatus{
		Name:            wt.Name,
		Path:            ps.Project.CanonicalPath,
		Branch:          ps.Branch,
		HeadSHA:         ps.HeadSHA,
		Dirty:           ps.Dirty,
		StagedCount:     ps.StagedCount,
		UnstagedCount:   ps.UnstagedCount,
		UntrackedCount:  ps.UntrackedCount,
		AgentKitTaskRef: ps.AgentKitTaskRef,
		Error:           ps.Error,
	}
	if out.Error != "" || out.Branch == "" {
		return out
	}
	trimmedBase := strings.TrimSpace(baseBranch)
	if trimmedBase == "" || trimmedBase == out.Branch {
		return out
	}

	vp, err := verifyProjectDir(wt)
	if err != nil {
		return out
	}
	defer vp.close()
	res, err := i.runGit(ctx, vp, maxGitFileBytes, "rev-list", "--count", trimmedBase+"..HEAD")
	if err != nil {
		return out
	}
	if n, parseErr := strconv.Atoi(strings.TrimSpace(string(res.stdout))); parseErr == nil && n > 0 {
		out.BaseBranch = trimmedBase
		out.AheadCount = n
	}
	return out
}

func parseGitWorktreeListEntries(raw []byte) []porcelainWorktreeEntry {
	lines := bytes.Split(raw, []byte("\n"))
	var entries []porcelainWorktreeEntry
	var cur *porcelainWorktreeEntry
	flush := func() {
		if cur != nil && cur.path != "" {
			entries = append(entries, *cur)
		}
		cur = nil
	}
	for _, line := range lines {
		line = bytes.TrimRight(line, "\r")
		if len(bytes.TrimSpace(line)) == 0 {
			flush()
			continue
		}
		switch {
		case bytes.HasPrefix(line, []byte("worktree ")):
			flush()
			p := strings.TrimSpace(string(line[len("worktree "):]))
			if p != "" {
				cur = &porcelainWorktreeEntry{path: p}
			}
		case cur != nil && bytes.HasPrefix(line, []byte("HEAD ")):
			cur.headSHA = strings.TrimSpace(string(line[len("HEAD "):]))
		case cur != nil && bytes.HasPrefix(line, []byte("branch ")):
			ref := strings.TrimSpace(string(line[len("branch "):]))
			cur.branch = strings.TrimPrefix(ref, "refs/heads/")
		}
	}
	flush()
	return entries
}

type createdSessionWorktree struct {
	repo          domain.ProjectRef
	path          string
	branch        string
	createdBranch bool
	prepared      bool
}

// CreateSessionWorktrees creates a linked Git worktree on rawBranch under
// <sessionDir>/worktrees/<projectName> for each primary Git repository in
// projects, leaving non-repository directories and already-linked worktrees
// attached as-is. If any repository fails, all worktrees and branches created
// during this call are rolled back atomically.
func (i *Inspector) CreateSessionWorktrees(
	ctx context.Context,
	sessionDir string,
	projects []domain.ProjectRef,
	rawBranch string,
) ([]domain.ProjectRef, func(), error) {
	return i.createSessionWorktrees(ctx, sessionDir, projects, rawBranch, domain.SessionGitOptions{})
}

func (i *Inspector) createSessionWorktrees(
	ctx context.Context,
	sessionDir string,
	projects []domain.ProjectRef,
	rawBranch string,
	opts domain.SessionGitOptions,
) ([]domain.ProjectRef, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	branch := strings.TrimSpace(rawBranch)
	if branch == "" || branch == "@" || strings.HasPrefix(branch, "-") || strings.Contains(branch, "@{") || strings.ContainsAny(branch, " \t\r\n") {
		return nil, nil, fmt.Errorf("%w: invalid Git branch name %q", domain.ErrBadRequest, rawBranch)
	}
	switch branch {
	case "main", "master", "develop":
		return nil, nil, fmt.Errorf("%w: protected branch %q cannot be used for a session worktree", domain.ErrBadRequest, branch)
	}
	cleanSessionDir := filepath.Clean(strings.TrimSpace(sessionDir))
	if cleanSessionDir == "" || !filepath.IsAbs(cleanSessionDir) {
		return nil, nil, fmt.Errorf("%w: session workspace directory is required", domain.ErrBadRequest)
	}

	firstRepoIdx := -1
	for idx, proj := range projects {
		if proj.Kind == domain.ProjectKindRepo {
			firstRepoIdx = idx
			break
		}
	}
	if firstRepoIdx < 0 {
		return nil, nil, fmt.Errorf("%w: worktreeBranch requires at least one Git repository project", domain.ErrBadRequest)
	}

	// Validate the branch name against Git's own ref-format rules before touching disk,
	// requiring the normalized output to match verbatim so shorthands cannot slip through.
	firstVP, err := verifyProjectDir(projects[firstRepoIdx])
	if err != nil {
		return nil, nil, err
	}
	refRes, refErr := i.runGit(ctx, firstVP, maxGitFileBytes, "check-ref-format", "--branch", branch)
	firstVP.close()
	if refErr != nil {
		var exitErr *exec.ExitError
		if errors.As(refErr, &exitErr) {
			return nil, nil, fmt.Errorf("%w: invalid Git branch name %q", domain.ErrBadRequest, branch)
		}
		return nil, nil, refErr
	}
	if strings.TrimSpace(string(refRes.stdout)) != branch {
		return nil, nil, fmt.Errorf("%w: invalid Git branch name %q", domain.ErrBadRequest, branch)
	}

	plans, err := i.planSession(ctx, projects, branch, opts)
	if err != nil {
		return nil, nil, err
	}
	worktreesDir := filepath.Join(cleanSessionDir, "worktrees")
	if err := os.MkdirAll(worktreesDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create session worktrees dir: %w", err)
	}

	var created []createdSessionWorktree
	rollback := func() {
		for idx := len(created) - 1; idx >= 0; idx-- {
			c := created[idx]
			cleanCtx, cancel := context.WithTimeout(context.Background(), i.gitTimeout)
			if vp, vpErr := verifyProjectDir(c.repo); vpErr == nil {
				vp.sessionGit = c.prepared
				if c.path != "" {
					_, _ = i.runGit(cleanCtx, vp, maxGitFileBytes, "worktree", "remove", "--force", "--", c.path)
				}
				if c.createdBranch {
					_, _ = i.runGit(cleanCtx, vp, maxGitFileBytes, "branch", "-D", "--", c.branch)
				}
				_, _ = i.runGit(cleanCtx, vp, maxGitFileBytes, "worktree", "prune")
				vp.close()
			}
			cancel()
			if c.path != "" {
				_ = os.RemoveAll(c.path)
			}
		}
		_ = os.Remove(worktreesDir)
	}

	out := make([]domain.ProjectRef, 0, len(projects))
	for idx, proj := range projects {
		if proj.Kind != domain.ProjectKindRepo {
			out = append(out, proj)
			continue
		}
		if !isSafeWorktreeDirName(proj.Name) {
			rollback()
			return nil, nil, fmt.Errorf("%w: invalid project name %q for session worktree", domain.ErrBadRequest, proj.Name)
		}
		targetPath := filepath.Join(worktreesDir, proj.Name)
		wtRef, entry, wtErr := i.addSessionWorktree(ctx, proj, targetPath, branch, plans[idx])
		if entry.path != "" {
			created = append(created, entry)
		}
		if wtErr != nil {
			rollback()
			if plans[idx] != nil && errors.Is(wtErr, context.DeadlineExceeded) {
				return nil, nil, preparationTimeout(proj)
			}
			var prep *domain.ProjectPreparationError
			if plans[idx] != nil && !errors.As(wtErr, &prep) && !errors.Is(wtErr, domain.ErrForbidden) && !errors.Is(wtErr, domain.ErrConflict) && ctx.Err() == nil {
				return nil, nil, &domain.ProjectPreparationError{Path: proj.CanonicalPath, Reason: "update_failed", Ref: plans[idx].base.name, Message: "Could not create session worktree"}
			}
			return nil, nil, wtErr
		}
		out = append(out, wtRef)
	}

	return out, rollback, nil
}

func (i *Inspector) addSessionWorktree(
	ctx context.Context,
	repo domain.ProjectRef,
	targetPath string,
	branch string,
	plan *sessionPlan,
) (domain.ProjectRef, createdSessionWorktree, error) {
	vp, err := verifyProjectDir(repo)
	if err != nil {
		return domain.ProjectRef{}, createdSessionWorktree{}, err
	}
	defer vp.close()

	base := "HEAD"
	if plan != nil {
		if _, err := os.Lstat(targetPath); !errors.Is(err, os.ErrNotExist) {
			return domain.ProjectRef{}, createdSessionWorktree{}, preparationError(vp, "changed", plan.base.name)
		}
		if err := i.checkPlan(ctx, vp, plan); err != nil {
			return domain.ProjectRef{}, createdSessionWorktree{}, err
		}
		base = plan.base.sha
	}
	_, showRefErr := i.runGit(ctx, vp, maxGitFileBytes, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if plan != nil && (showRefErr == nil) != plan.existing {
		return domain.ProjectRef{}, createdSessionWorktree{}, preparationError(vp, "changed", localPrefix+branch)
	}
	if showRefErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(showRefErr, &exitErr) {
			return domain.ProjectRef{}, createdSessionWorktree{}, showRefErr
		}
	}

	var (
		res           gitRunResult
		addErr        error
		createdBranch bool
	)
	if showRefErr == nil {
		listRes, listErr := i.runGit(ctx, vp, maxWorktreeListBytes, "worktree", "list", "--porcelain")
		if listErr != nil {
			return domain.ProjectRef{}, createdSessionWorktree{}, fmt.Errorf("list worktrees for %s: %w", repo.Name, listErr)
		}
		for _, entry := range parseGitWorktreeListEntries(listRes.stdout) {
			if entry.branch == branch {
				return domain.ProjectRef{}, createdSessionWorktree{}, &domain.ConflictError{
					Reason:  domain.ConflictReasonWorktreeBranchBusy,
					Message: fmt.Sprintf("branch %q is already checked out in %s (%s)", branch, repo.Name, entry.path),
				}
			}
		}
		res, addErr = i.runGitWithTimeout(ctx, vp, worktreeCreateGitTimeout, maxGitFileBytes, "worktree", "add", "--", targetPath, branch)
	} else {
		if _, headErr := i.runGit(ctx, vp, maxGitFileBytes, "rev-parse", "--verify", "--quiet", base); headErr != nil {
			var exitErr *exec.ExitError
			if errors.As(headErr, &exitErr) {
				return domain.ProjectRef{}, createdSessionWorktree{}, fmt.Errorf(
					"%w: repository %q has no commits yet", domain.ErrBadRequest, repo.Name,
				)
			}
			return domain.ProjectRef{}, createdSessionWorktree{}, headErr
		}
		// Atomically create the branch first so a concurrent creator fails here
		// without marking createdBranch=true and risking rollback deleting their branch.
		branchRes, branchErr := i.runGit(ctx, vp, maxGitFileBytes, "branch", "--", branch, base)
		if branchErr != nil {
			if ctx.Err() != nil {
				return domain.ProjectRef{}, createdSessionWorktree{}, ctx.Err()
			}
			if errors.Is(branchErr, context.DeadlineExceeded) || errors.Is(branchErr, domain.ErrForbidden) {
				return domain.ProjectRef{}, createdSessionWorktree{}, branchErr
			}
			detail := branchRes.stderr
			if detail == "" {
				detail = branchErr.Error()
			}
			if strings.Contains(strings.ToLower(detail), "already exists") {
				return domain.ProjectRef{}, createdSessionWorktree{}, &domain.ConflictError{
					Reason:  domain.ConflictReasonWorktreeBranchBusy,
					Message: fmt.Sprintf("branch %q already exists in %s", branch, repo.Name),
				}
			}
			return domain.ProjectRef{}, createdSessionWorktree{}, fmt.Errorf("create branch for %s: %s", repo.Name, detail)
		}
		createdBranch = true
		if plan != nil && plan.track {
			_, trackErr := i.runGit(ctx, vp, maxGitFileBytes, "branch", "--set-upstream-to="+plan.base.name, "--", branch)
			linked, checkErr := i.branchInfo(ctx, vp, localPrefix+branch)
			if trackErr != nil || checkErr != nil || linked.upstream != plan.base.name || linked.sha != plan.base.sha {
				return domain.ProjectRef{}, createdSessionWorktree{repo: repo, path: targetPath, branch: branch, createdBranch: true, prepared: true}, preparationError(vp, "update_failed", plan.base.name)
			}
		}
		res, addErr = i.runGitWithTimeout(ctx, vp, worktreeCreateGitTimeout, maxGitFileBytes, "worktree", "add", "--", targetPath, branch)
	}
	entry := createdSessionWorktree{
		repo:          repo,
		path:          targetPath,
		branch:        branch,
		createdBranch: createdBranch,
		prepared:      plan != nil,
	}
	if addErr != nil {
		if ctx.Err() != nil {
			return domain.ProjectRef{}, entry, ctx.Err()
		}
		if errors.Is(addErr, context.DeadlineExceeded) || errors.Is(addErr, domain.ErrForbidden) {
			return domain.ProjectRef{}, entry, addErr
		}
		detail := res.stderr
		if detail == "" {
			detail = addErr.Error()
		}
		lowerDetail := strings.ToLower(detail)
		if strings.Contains(lowerDetail, "already used by worktree") || strings.Contains(lowerDetail, "already checked out") {
			return domain.ProjectRef{}, entry, &domain.ConflictError{
				Reason:  domain.ConflictReasonWorktreeBranchBusy,
				Message: fmt.Sprintf("branch %q is already checked out in %s", branch, repo.Name),
			}
		}
		return domain.ProjectRef{}, entry, fmt.Errorf("create worktree for %s: %s", repo.Name, detail)
	}

	wtRef, err := i.CanonicalizeProject(targetPath)
	if err != nil {
		return domain.ProjectRef{}, entry, err
	}
	wtRef.Name = repo.Name
	return wtRef, entry, nil
}

func isSafeWorktreeDirName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\`) && !strings.ContainsRune(name, '\x00')
}

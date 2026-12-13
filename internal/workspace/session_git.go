package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func preparationError(vp *verifiedProject, reason, ref string) *domain.ProjectPreparationError {
	return &domain.ProjectPreparationError{Path: vp.canonicalPath, Reason: reason, Ref: ref, Message: "Git preparation failed: " + reason}
}

// Keep interrupted probes distinguishable until sessionPlanError has
// considered completed results from all repositories.
func preparationFailure(vp *verifiedProject, err error, reason, ref string) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	return preparationError(vp, reason, ref)
}

type sessionPlan struct {
	root, gitDir    os.FileInfo
	head, base      branchInfo
	config          string
	existing, track bool
}

func (i *Inspector) PrepareSessionProjects(ctx context.Context, sessionDir string, projects []domain.ProjectRef, branch string, opts domain.SessionGitOptions) ([]domain.ProjectRef, func(), error) {
	branch = strings.TrimSpace(branch)
	// Refuse overlapping updates on this node. Git's own locks only
	// serialize individual commands, not the checks leading up to merge.
	for _, p := range projects {
		if p.Kind != domain.ProjectKindRepo || opts.BaseByProject[p.CanonicalPath] == "skip" {
			continue
		}
		if _, busy := i.preparingProjects.LoadOrStore(p.CanonicalPath, struct{}{}); busy {
			return nil, nil, &domain.ProjectPreparationError{Path: p.CanonicalPath, Reason: "changed", Message: "Another session is preparing this project"}
		}
		defer i.preparingProjects.Delete(p.CanonicalPath)
	}
	if branch != "" {
		created, rollback, err := i.createSessionWorktrees(ctx, sessionDir, projects, branch, opts)
		if errors.Is(err, context.DeadlineExceeded) {
			// Branch validation runs on the first repository before planning.
			for _, p := range projects {
				if p.Kind == domain.ProjectKindRepo {
					return nil, nil, preparationTimeout(p)
				}
			}
		}
		return created, rollback, err
	}
	plans, err := i.planSession(ctx, projects, branch, opts)
	if err != nil {
		return nil, nil, err
	}
	var updated []string
	for idx, plan := range plans {
		if plan == nil || plan.base.sha == plan.head.sha {
			continue
		}
		proj := projects[idx]
		applied, err := i.fastForward(ctx, proj, plan)
		if applied {
			updated = append(updated, proj.CanonicalPath)
		}
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, nil, ctx.Err()
			}
			var e *domain.ProjectPreparationError
			if errors.Is(err, context.DeadlineExceeded) {
				e = preparationTimeout(proj)
			} else if !errors.As(err, &e) {
				// The checkout may have moved or been replaced after planning.
				e = &domain.ProjectPreparationError{Path: proj.CanonicalPath, Reason: "changed", Message: "Project changed during preparation"}
			}
			e.Updated = updated
			return nil, nil, e
		}
	}
	return projects, nil, nil
}

// Resolve every selected base before creating any branch or advancing a
// checkout. Report errors in project order regardless of network latency.
func (i *Inspector) planSession(ctx context.Context, projects []domain.ProjectRef, branch string, opts domain.SessionGitOptions) ([]*sessionPlan, error) {
	plans := make([]*sessionPlan, len(projects))
	count := 0
	for _, p := range projects {
		if ref, ok := opts.BaseByProject[p.CanonicalPath]; ok {
			count++
			if p.Kind != domain.ProjectKindRepo || (branch == "" && (!opts.SyncRepos || ref != "skip")) ||
				(branch != "" && !validSessionRef(ref)) {
				return nil, fmt.Errorf("%w: invalid project base", domain.ErrBadRequest)
			}
		}
	}
	if count != len(opts.BaseByProject) {
		return nil, fmt.Errorf("%w: unknown project base", domain.ErrBadRequest)
	}
	errs := make([]error, len(projects))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for idx, p := range projects {
		ref := opts.BaseByProject[p.CanonicalPath]
		if p.Kind != domain.ProjectKindRepo || ref == "skip" || (!opts.SyncRepos && count == 0) {
			continue
		}
		if err := ctx.Err(); err != nil {
			errs[idx] = err
			break
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			plans[idx], errs[idx] = i.planRepo(ctx, p, branch, ref, opts.SyncRepos)
			if errs[idx] == nil {
				errs[idx] = ctx.Err()
			}
		})
	}
	wg.Wait()
	if err := sessionPlanError(ctx, projects, errs); err != nil {
		return nil, err
	}
	return plans, nil
}

func preparationTimeout(p domain.ProjectRef) *domain.ProjectPreparationError {
	return &domain.ProjectPreparationError{Path: p.CanonicalPath, Reason: "update_failed", Message: "Git preparation timed out"}
}

// Cancellation belongs to the caller. A planning deadline, however, must
// not mask a concrete failure already reported by a project.
func sessionPlanError(ctx context.Context, projects []domain.ProjectRef, errs []error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	var timeout error
	for idx, err := range errs {
		if errors.Is(err, context.DeadlineExceeded) {
			if timeout == nil {
				timeout = preparationTimeout(projects[idx])
			}
			continue
		}
		if err != nil {
			return err
		}
	}
	return timeout
}

// Reject project options that can redirect the checkout or start external
// filters during status, merge or checkout. Network Git uses separate config.
func (i *Inspector) launchConfig(ctx context.Context, vp *verifiedProject) (string, error) {
	vp.sessionGit = true
	if vp.kind != domain.ProjectKindRepo {
		return "", domain.ErrForbidden
	}
	if info, err := vp.root.Lstat(".git/config"); err != nil || !info.Mode().IsRegular() {
		return "", domain.ErrForbidden
	}
	if _, err := vp.root.Lstat(".git/commondir"); !errors.Is(err, os.ErrNotExist) {
		return "", domain.ErrForbidden
	}
	res, err := i.runGit(ctx, vp, 256<<10, "config", "--no-includes", "--file", ".git/config", "--null", "--list")
	if err != nil || res.truncated {
		return "", preparationFailure(vp, err, "update_failed", "")
	}
	for line := range strings.SplitSeq(string(res.stdout), "\x00") {
		key, _, _ := strings.Cut(line, "\n")
		key = strings.ToLower(key)
		if key == "core.worktree" || key == "extensions.worktreeconfig" || key == "core.alternaterefscommand" ||
			strings.HasPrefix(key, "include.") || strings.HasPrefix(key, "includeif.") || strings.HasPrefix(key, "filter.") ||
			strings.HasSuffix(key, ".mergeoptions") || strings.HasSuffix(key, ".driver") {
			return "", preparationError(vp, "update_failed", "")
		}
	}
	return string(res.stdout), nil
}

func remoteURL(config, remote string) string {
	var urls []string
	for line := range strings.SplitSeq(config, "\x00") {
		key, val, _ := strings.Cut(line, "\n")
		if key == "remote."+remote+".url" {
			urls = append(urls, val)
		}
	}
	if len(urls) != 1 {
		return ""
	}
	url, _, _ := ValidateCloneURL(urls[0])
	return url
}

// Git supports multiple merge entries for octopus pulls. Only an
// unambiguous single upstream can be fast-forwarded automatically.
func singleUpstream(config string, head branchInfo) bool {
	if head.sha == "" || head.remote == "" || head.remote == "." || strings.Contains(head.remote, "/") ||
		!strings.HasPrefix(head.source, localPrefix) ||
		head.upstream != remotePrefix+head.remote+"/"+strings.TrimPrefix(head.source, localPrefix) {
		return false
	}
	prefix := "branch." + strings.TrimPrefix(head.name, localPrefix) + "."
	var remotes, merges int
	for line := range strings.SplitSeq(config, "\x00") {
		key, _, _ := strings.Cut(line, "\n")
		switch key {
		case prefix + "remote":
			remotes++
		case prefix + "merge":
			merges++
		}
	}
	return remotes == 1 && merges == 1
}

func (i *Inspector) planRepo(ctx context.Context, p domain.ProjectRef, task, ref string, refresh bool) (*sessionPlan, error) {
	vp, err := verifyProjectDir(p)
	if err != nil {
		return nil, err
	}
	defer vp.close()
	cfg, err := i.launchConfig(ctx, vp)
	if err != nil {
		return nil, err
	}
	plan := &sessionPlan{root: vp.rootInfo, gitDir: vp.gitDirInfo, config: cfg}
	if task != "" {
		local, err := i.branchInfo(ctx, vp, localPrefix+task)
		if err != nil {
			return nil, err
		}
		if local.sha != "" {
			plan.existing = true
			plan.base = local
			return plan, nil
		}
	}
	auto := ref == ""
	if auto && !refresh {
		sha, ok, err := i.resolveCommitSHA(ctx, vp, "HEAD")
		if err != nil || !ok {
			return nil, preparationFailure(vp, err, "base_missing", "HEAD")
		}
		plan.base = branchInfo{name: "HEAD", sha: sha}
		return plan, nil
	}
	if auto {
		plan.head, err = i.currentBranch(ctx, vp)
		if err != nil {
			return nil, err
		}
		ref = plan.head.upstream
		if !singleUpstream(cfg, plan.head) {
			return nil, preparationError(vp, "no_upstream", "")
		}
	}
	plan.base, err = i.branchInfo(ctx, vp, ref)
	if err != nil {
		return nil, preparationFailure(vp, err, "base_missing", ref)
	}
	if task == "" {
		if err := i.cleanCheckout(ctx, vp); err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(ref, remotePrefix) {
		remote, base, ok := strings.Cut(strings.TrimPrefix(ref, remotePrefix), "/")
		if !ok || remote == "" || base == "HEAD" || base == "" {
			return nil, preparationError(vp, "base_missing", ref)
		}
		plan.track = task != "" && task == base
		if refresh {
			if err := i.refreshSessionBase(ctx, vp, plan, remote, base, task); err != nil {
				return nil, err
			}
			if auto && plan.track {
				return nil, preparationError(vp, "remote_exists", ref)
			}
		}
	}
	if plan.base.sha == "" {
		return nil, preparationError(vp, "base_missing", ref)
	}
	if auto && plan.head.sha != plan.base.sha {
		res, err := i.runGit(ctx, vp, maxGitFileBytes, "merge-base", plan.head.sha, plan.base.sha)
		if err != nil && res.exitCode != 1 {
			return nil, preparationFailure(vp, err, "update_failed", ref)
		}
		ancestor := strings.TrimSpace(string(res.stdout))
		if err != nil || ancestor != plan.head.sha {
			if ancestor == plan.base.sha {
				if task == "" {
					plan.base = plan.head
					return plan, nil
				}
				return nil, preparationError(vp, "ahead", ref)
			}
			return nil, preparationError(vp, "diverged", ref)
		}
	}
	return plan, nil
}

func (i *Inspector) refreshSessionBase(ctx context.Context, vp *verifiedProject, plan *sessionPlan, remote, base, task string) error {
	url := remoteURL(plan.config, remote)
	if url == "" {
		return preparationError(vp, "fetch_failed", plan.base.name)
	}
	var other branchInfo
	if task != "" && task != base {
		var err error
		other, err = i.branchInfo(ctx, vp, remotePrefix+remote+"/"+task)
		if err != nil {
			return err
		}
	}
	head := plan.head.sha
	if head == "" {
		head = plan.base.sha
	}
	sha, taskSHA, err := i.fetchSessionRefs(ctx, vp, url, head, base, task)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return preparationError(vp, "fetch_failed", plan.base.name)
	}
	if err := i.checkPlan(ctx, vp, plan); err != nil {
		return err
	}
	if taskSHA != "" {
		if err := i.publishTracking(ctx, vp, other, taskSHA); err != nil {
			return err
		}
		return preparationError(vp, "remote_exists", other.name)
	}
	if sha == "" {
		return preparationError(vp, "base_missing", plan.base.name)
	}
	if err := i.publishTracking(ctx, vp, plan.base, sha); err != nil {
		return err
	}
	plan.base.sha = sha
	return nil
}

func (i *Inspector) checkPlan(ctx context.Context, vp *verifiedProject, plan *sessionPlan) error {
	if vp.kind != domain.ProjectKindRepo || !os.SameFile(plan.root, vp.rootInfo) || !os.SameFile(plan.gitDir, vp.gitDirInfo) {
		return domain.ErrForbidden
	}
	cfg, err := i.launchConfig(ctx, vp)
	if err != nil || cfg != plan.config {
		return preparationFailure(vp, err, "changed", plan.base.name)
	}
	if plan.head.name != "" {
		head, err := i.currentBranch(ctx, vp)
		if err != nil || head != plan.head {
			return preparationFailure(vp, err, "changed", plan.head.name)
		}
	}
	if plan.base.name == "HEAD" {
		sha, ok, err := i.resolveCommitSHA(ctx, vp, "HEAD")
		if err != nil || !ok || sha != plan.base.sha {
			return preparationFailure(vp, err, "changed", "HEAD")
		}
		return nil
	}
	base, err := i.branchInfo(ctx, vp, plan.base.name)
	if err != nil || base != plan.base {
		return preparationFailure(vp, err, "changed", plan.base.name)
	}
	return nil
}

func (i *Inspector) cleanCheckout(ctx context.Context, vp *verifiedProject) error {
	for _, name := range []string{"MERGE_HEAD", "REBASE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_START", "rebase-merge", "rebase-apply", "sequencer", "index.lock"} {
		if _, err := vp.root.Lstat(".git/" + name); !errors.Is(err, os.ErrNotExist) {
			return preparationError(vp, "dirty", "")
		}
	}
	status, err := i.runGit(ctx, vp, maxGitFileBytes, "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return preparationFailure(vp, err, "update_failed", "")
	}
	if status.truncated || len(status.stdout) > 0 {
		return preparationError(vp, "dirty", "")
	}
	return nil
}

func (i *Inspector) fastForward(ctx context.Context, p domain.ProjectRef, plan *sessionPlan) (bool, error) {
	vp, err := verifyProjectDir(p)
	if err != nil {
		return false, err
	}
	defer vp.close()
	if err := i.checkPlan(ctx, vp, plan); err != nil {
		return false, err
	}
	if err := i.cleanCheckout(ctx, vp); err != nil {
		return false, err
	}
	if head, err := i.currentBranch(ctx, vp); err != nil || head != plan.head {
		return false, preparationFailure(vp, err, "changed", plan.head.name)
	}
	_, mergeErr := i.runGitWithTimeout(ctx, vp, worktreeCreateGitTimeout, maxGitFileBytes,
		"merge", "--quiet", "--ff-only", "--no-autostash", "--no-overwrite-ignore", "--no-edit", "--no-stat", "--no-squash", "--no-verify-signatures", "--no-gpg-sign", "--", plan.base.sha)
	// A merge may have advanced HEAD even as the preparation deadline
	// expired. Only the read-back gets an independent, bounded lifetime.
	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	head, err := i.currentBranch(verifyCtx, vp)
	applied := err == nil && head.name == plan.head.name && head.sha == plan.base.sha
	if ctx.Err() != nil {
		return applied, ctx.Err()
	}
	if !applied || mergeErr != nil {
		return applied, preparationError(vp, "update_failed", plan.base.name)
	}
	return true, nil
}

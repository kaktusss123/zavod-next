package workspace

import (
	"bytes"
	"context"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// ListLinkedWorktrees returns verified linked Git worktrees belonging to p
// (excluding p itself and any worktree whose directory or reverse gitdir check fails).
func (i *Inspector) ListLinkedWorktrees(ctx context.Context, p domain.ProjectRef) ([]domain.ProjectRef, error) {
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
	if vp.kind != domain.ProjectKindRepo {
		return nil, nil
	}

	res, err := i.runGit(ctx, vp, maxGitFileBytes, "worktree", "list", "--porcelain")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}

	rawPaths := parseGitWorktreeListPaths(res.stdout)
	if len(rawPaths) == 0 {
		return nil, nil
	}

	seen := map[string]struct{}{
		vp.canonicalPath: {},
	}
	out := make([]domain.ProjectRef, 0, len(rawPaths))
	for _, rawPath := range rawPaths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		canonical, err := filepath.EvalSymlinks(rawPath)
		if err != nil {
			continue
		}
		canonical = filepath.Clean(canonical)
		if _, dup := seen[canonical]; dup {
			continue
		}
		seen[canonical] = struct{}{}

		candidate := domain.ProjectRef{
			Name:          filepath.Base(canonical),
			CanonicalPath: canonical,
			Kind:          domain.ProjectKindWorktree,
		}
		wtVP, err := verifyProjectDir(candidate)
		if err != nil {
			continue
		}
		wtKind := wtVP.kind
		wtCanonical := wtVP.canonicalPath
		wtVP.close()
		if wtKind != domain.ProjectKindWorktree {
			continue
		}
		candidate.CanonicalPath = wtCanonical
		out = append(out, candidate)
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

func parseGitWorktreeListPaths(raw []byte) []string {
	lines := bytes.Split(raw, []byte("\n"))
	var paths []string
	for _, line := range lines {
		line = bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(line, []byte("worktree ")) {
			p := strings.TrimSpace(string(line[len("worktree "):]))
			if p != "" {
				paths = append(paths, p)
			}
		}
	}
	return paths
}

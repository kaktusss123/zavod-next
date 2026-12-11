package workspace

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// maxWorktreeListBytes bounds stdout from `git worktree list --porcelain`
// (~1500+ worktree entries) while remaining safely capped.
const maxWorktreeListBytes = 256 * 1024

type porcelainWorktreeEntry struct {
	path    string
	headSHA string
	branch  string
}

// ListLinkedWorktrees returns verified linked Git worktrees belonging to p
// (excluding p itself, protected secret paths, and any worktree whose
// reverse gitdir or common-dir ownership check against p fails).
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

	res, err := i.runGit(ctx, vp, maxWorktreeListBytes, "worktree", "list", "--porcelain")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}

	entries := parseGitWorktreeListEntries(res.stdout)
	if len(entries) == 0 {
		return nil, nil
	}

	seen := map[string]struct{}{
		vp.canonicalPath: {},
	}
	out := make([]domain.WorkspaceWorktreeStatus, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		canonical, err := filepath.EvalSymlinks(entry.path)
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
		ownsParent := false
		if wtKind == domain.ProjectKindWorktree && wtVP.commonDirFile != nil {
			if commonInfo, statErr := wtVP.commonDirFile.Stat(); statErr == nil {
				ownsParent = os.SameFile(vp.gitDirInfo, commonInfo)
			}
		}
		wtVP.close()
		if !ownsParent || i.isProtectedSecretPath(wtCanonical) {
			continue
		}
		out = append(out, domain.WorkspaceWorktreeStatus{
			Name:    filepath.Base(wtCanonical),
			Path:    wtCanonical,
			Branch:  entry.branch,
			HeadSHA: entry.headSHA,
		})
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

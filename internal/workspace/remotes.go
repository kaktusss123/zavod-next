package workspace

import (
	"context"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const maxGitRemotesBytes = 64 * 1024

// ListGitRemotes inspects a verified Git repository/worktree strictly read-only
// and returns normalized remote (host, repoPath) pairs, preferring "origin" first.
func (i *Inspector) ListGitRemotes(ctx context.Context, p domain.ProjectRef) ([]domain.GitRemoteRef, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.Kind == domain.ProjectKindDir {
		return nil, nil
	}
	vp, err := verifyProjectDir(p)
	if err != nil {
		return nil, nil
	}
	defer vp.close()
	if vp.kind == domain.ProjectKindDir {
		return nil, nil
	}

	res, err := i.runGit(ctx, vp, maxGitRemotesBytes, "remote", "-v")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	return parseGitRemotesOutput(string(res.stdout)), nil
}

func parseGitRemotesOutput(stdout string) []domain.GitRemoteRef {
	lines := strings.Split(stdout, "\n")
	seen := make(map[string]struct{})
	var origin []domain.GitRemoteRef
	var others []domain.GitRemoteRef

	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		remoteName := fields[0]
		rawURL := fields[1]
		host, repoPath, ok := domain.ParseGitRemoteURL(rawURL)
		if !ok {
			continue
		}
		key := strings.ToLower(remoteName) + "|" + host + "|" + strings.ToLower(repoPath)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		ref := domain.GitRemoteRef{
			RemoteName: remoteName,
			Host:       host,
			RepoPath:   repoPath,
		}
		if remoteName == "origin" {
			origin = append(origin, ref)
		} else {
			others = append(others, ref)
		}
	}
	return append(origin, others...)
}

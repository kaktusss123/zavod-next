package workspace

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// ProjectHead reads just the local commit, without a fetch or a status scan.
func (i *Inspector) ProjectHead(ctx context.Context, p domain.ProjectRef) (string, error) {
	vp, err := verifyProjectDir(p)
	if err != nil {
		return "", err
	}
	defer vp.close()
	if vp.kind != p.Kind || vp.kind == domain.ProjectKindDir {
		return "", domain.ErrForbidden
	}
	vp.sessionGit = true
	out, err := i.runGit(ctx, vp, 128, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(out.stdout))
	if _, err := hex.DecodeString(sha); err != nil || out.truncated || len(sha) != 40 && len(sha) != 64 {
		return "", domain.ErrNotFound
	}
	return sha, nil
}

const (
	localPrefix        = "refs/heads/"
	remotePrefix       = "refs/remotes/"
	maxProjectBranches = 2000
)

// ProjectBranches reads local metadata only. The launch path resolves the
// selected refs again after fetching, independently of this bounded list.
func (i *Inspector) ProjectBranches(ctx context.Context, path string) (domain.ProjectBranches, error) {
	out := domain.ProjectBranches{Branches: []string{}}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	p, err := i.CanonicalizeProject(path)
	if err != nil {
		return out, err
	}
	vp, err := verifyProjectDir(p)
	if err != nil {
		return out, err
	}
	defer vp.close()
	vp.sessionGit = true
	out.Kind = vp.kind
	if vp.kind == domain.ProjectKindDir {
		return out, nil
	}

	head, err := i.currentBranch(ctx, vp)
	if err != nil {
		return out, err
	}
	out.Current = strings.TrimPrefix(head.name, localPrefix)
	out.Upstream = head.upstream

	list, err := i.runGit(ctx, vp, 512<<10, "for-each-ref", fmt.Sprintf("--count=%d", maxProjectBranches+1),
		"--format=%(refname)%00%(symref)", localPrefix, remotePrefix)
	if err != nil {
		return out, err
	}
	out.Truncated = list.truncated
	for idx, line := range strings.Split(strings.TrimSuffix(string(list.stdout), "\n"), "\n") {
		if idx == maxProjectBranches {
			out.Truncated = true
			break
		}
		if line == "" {
			continue
		}
		name, sym, ok := strings.Cut(line, "\x00")
		if !ok || sym != "" || ValidateGitRef(name) != nil {
			continue
		}
		out.Branches = append(out.Branches, name)
	}
	return out, nil
}

type branchInfo struct {
	name, sha, upstream, remote, source string
}

func validSessionRef(name string) bool {
	return ValidateGitRef(name) == nil && (strings.HasPrefix(name, localPrefix) || strings.HasPrefix(name, remotePrefix))
}

// Exact lookup avoids DWIM resolution, ambiguous short names and symbolic
// branches that would turn a tracking update into a write to another ref.
func (i *Inspector) branchInfo(ctx context.Context, vp *verifiedProject, name string) (branchInfo, error) {
	out := branchInfo{name: name}
	if !validSessionRef(name) {
		return out, domain.ErrBadRequest
	}
	res, err := i.runGit(ctx, vp, maxGitFileBytes, "for-each-ref", "--count=1",
		"--format=%(refname)%00%(objectname)%00%(upstream)%00%(upstream:remotename)%00%(upstream:remoteref)%00%(symref)", name)
	if err != nil {
		return out, err
	}
	fields := strings.Split(strings.TrimSuffix(string(res.stdout), "\n"), "\x00")
	if res.truncated || (fields[0] == name && (len(fields) != 6 || fields[5] != "")) {
		return out, domain.ErrBadRequest
	}
	if fields[0] == name {
		out.sha = fields[1]
		if strings.HasPrefix(fields[2], remotePrefix) {
			out.upstream, out.remote, out.source = fields[2], fields[3], fields[4]
		}
	}
	return out, nil
}

func (i *Inspector) currentBranch(ctx context.Context, vp *verifiedProject) (branchInfo, error) {
	res, err := i.runGit(ctx, vp, maxGitFileBytes, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		if res.exitCode == 1 {
			return branchInfo{}, nil
		}
		return branchInfo{}, err
	}
	return i.branchInfo(ctx, vp, strings.TrimSuffix(string(res.stdout), "\n"))
}

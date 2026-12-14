package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const minSingleFileDiffReadBytes = 8 << 10

type branchMetaCacheKey struct {
	canonicalPath string
	explicitBase  string
}

type branchMetaCache struct {
	mu      sync.Mutex
	entries map[branchMetaCacheKey]branchDiffMeta
}

func newBranchMetaCache() *branchMetaCache {
	return &branchMetaCache{
		entries: make(map[branchMetaCacheKey]branchDiffMeta),
	}
}

func (c *branchMetaCache) get(canonicalPath, explicitBase string) (branchDiffMeta, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	meta, ok := c.entries[branchMetaCacheKey{canonicalPath: canonicalPath, explicitBase: explicitBase}]
	return meta, ok
}

func (c *branchMetaCache) set(canonicalPath, explicitBase string, meta branchDiffMeta) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[branchMetaCacheKey{canonicalPath: canonicalPath, explicitBase: explicitBase}] = meta
}

type diffNameStatusEntry struct {
	status  byte
	oldPath string
	path    string
}

type diffPaginator struct {
	offset        int
	limit         int
	maxTotalBytes int

	seenIndex int
	page      []domain.DiffFile
	pageBytes int
	hasMore   bool
	truncated bool
	pageFull  bool
}

func newDiffPaginator(offset, limit, maxTotalBytes int) diffPaginator {
	return diffPaginator{
		offset:        offset,
		limit:         limit,
		maxTotalBytes: maxTotalBytes,
		page:          make([]domain.DiffFile, 0, min(limit, 32)),
	}
}

func (p *diffPaginator) done() bool {
	return p.pageFull && p.hasMore
}

func (p *diffPaginator) remainingBytes() int {
	if p.maxTotalBytes <= 0 {
		return 0
	}
	if len(p.page) == 0 {
		return p.maxTotalBytes
	}
	rem := p.maxTotalBytes - p.pageBytes
	if rem < 0 {
		return 0
	}
	return rem
}

// classifyNext classifies the next eligible item without loading its content:
//   - -1: before offset (advances seenIndex; caller skips loading)
//   - 0: inside active window (caller loads item and calls addLoaded)
//   - 1: page is already full (sets hasMore = true; caller stops traversal)
func (p *diffPaginator) classifyNext() int {
	if p.pageFull {
		p.hasMore = true
		return 1
	}
	if p.seenIndex < p.offset {
		p.seenIndex++
		return -1
	}
	return 0
}

func (p *diffPaginator) addLoaded(f domain.DiffFile) bool {
	patchLen := len(f.Patch)

	if len(p.page) > 0 && p.maxTotalBytes > 0 && p.pageBytes+patchLen > p.maxTotalBytes {
		p.truncated = true
		p.hasMore = true
		p.pageFull = true
		return true
	}
	if len(p.page) == 0 && p.maxTotalBytes > 0 && patchLen > p.maxTotalBytes {
		f.Patch, _ = truncatePatchString(f.Patch, p.maxTotalBytes)
		f.Truncated = true
		p.truncated = true
	}
	if f.Truncated {
		p.truncated = true
	}

	p.page = append(p.page, f)
	p.pageBytes += len(f.Patch)
	p.seenIndex++

	if len(p.page) >= p.limit {
		p.pageFull = true
	}
	return p.done()
}

func (p *diffPaginator) result(fingerprint string) domain.WorkspaceDiff {
	files := p.page
	if files == nil {
		files = []domain.DiffFile{}
	}
	nextCursor := ""
	if p.hasMore {
		nextOffset := strconv.Itoa(p.offset + len(files))
		if fingerprint != "" {
			nextCursor = nextOffset + "." + fingerprint
		} else {
			nextCursor = nextOffset
		}
	}
	return domain.WorkspaceDiff{
		Files:      files,
		Truncated:  p.truncated,
		NextCursor: nextCursor,
	}
}

// LocalDiff reads local git diffs across attached projects or a single filtered project,
// supporting working tree, branch commits, full branch net diff, and single-commit modes
// with streaming pagination and size limits.
// It never performs git mutations and never reads workspace.json.
func (i *Inspector) LocalDiff(
	ctx context.Context,
	projects []domain.ProjectRef,
	opts domain.DiffOpts,
) (domain.WorkspaceDiff, error) {
	if err := ctx.Err(); err != nil {
		return domain.WorkspaceDiff{}, err
	}

	mode, err := normalizeDiffMode(opts.Mode)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}
	baseRef := strings.TrimSpace(opts.Base)
	if baseRef != "" {
		if err := ValidateGitRef(baseRef); err != nil {
			return domain.WorkspaceDiff{}, err
		}
	}
	commitRef := strings.TrimSpace(opts.Commit)
	if mode == domain.DiffModeCommit {
		if commitRef == "" {
			return domain.WorkspaceDiff{}, fmt.Errorf("%w: commit is required for mode=commit", domain.ErrBadRequest)
		}
		if err := ValidateGitRef(commitRef); err != nil {
			return domain.WorkspaceDiff{}, err
		}
	}

	offset, expectedFP, err := parseDiffCursor(opts.Cursor)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultDiffLimit
	}
	if limit > MaxDiffLimit {
		limit = MaxDiffLimit
	}

	targets, err := selectDiffProjects(projects, opts.Project)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}

	gitTargets := 0
	for _, p := range targets {
		if p.Kind != domain.ProjectKindDir {
			gitTargets++
		}
	}

	metaCache := newBranchMetaCache()

	// In working-tree mode, probe dirty status and branch metadata in parallel
	// for every target (including single-target queries) so clean trees skip
	// sequential diff commands and dirty trees skip empty staged/unstaged/untracked passes.
	var workingProbes []workingDiffProbe
	if mode == domain.DiffModeWorking && len(targets) >= 1 {
		workingProbes = i.probeWorkingDiffTargets(ctx, targets, baseRef, metaCache)
		if err := ctx.Err(); err != nil {
			return domain.WorkspaceDiff{}, err
		}
	}

	var (
		hasMeta       bool
		topMeta       branchDiffMeta
		topLeftRef    string
		topRightRef   string
		aheadTargets  int
		aheadMeta     branchDiffMeta
		commitMatched bool
	)

	pag := newDiffPaginator(offset, limit, i.maxDiffBytes)
	currentFP := ""
	if mode == domain.DiffModeCommit {
		matchedTarget, leftTree, rightTree, leftRef, rightRef, meta, found, findErr := i.findCommitTarget(ctx, targets, baseRef, commitRef, metaCache)
		if findErr != nil {
			return domain.WorkspaceDiff{}, findErr
		}
		if !found {
			return domain.WorkspaceDiff{}, fmt.Errorf("%w: commit %q not found", domain.ErrNotFound, commitRef)
		}
		currentFP = commitDiffFingerprint(commitRef, matchedTarget.Name, leftTree, rightTree)
		if expectedFP != "" && currentFP != expectedFP {
			return domain.WorkspaceDiff{}, fmt.Errorf("%w: diff cursor shifted", domain.ErrConflict)
		}
		vp, vpErr := verifyProjectDir(matchedTarget)
		if vpErr != nil {
			return domain.WorkspaceDiff{}, vpErr
		}
		diffErr := i.collectRangeDiffStreaming(ctx, vp, matchedTarget.Name, leftTree, rightTree, leftRef, rightRef, &pag)
		vp.close()
		if diffErr != nil {
			return domain.WorkspaceDiff{}, diffErr
		}
		commitMatched = true
		hasMeta = true
		topMeta = meta
		topLeftRef = leftRef
		topRightRef = rightRef
	} else {
		if expectedFP != "" {
			var fpErr error
			currentFP, fpErr = i.computeDiffFingerprint(ctx, targets, mode, baseRef, metaCache)
			if fpErr != nil {
				return domain.WorkspaceDiff{}, fpErr
			}
			if currentFP != expectedFP {
				return domain.WorkspaceDiff{}, fmt.Errorf("%w: diff cursor shifted", domain.ErrConflict)
			}
		}
		for idx, p := range targets {
			if err := ctx.Err(); err != nil {
				return domain.WorkspaceDiff{}, err
			}
			var probe workingDiffProbe
			if workingProbes != nil {
				probe = workingProbes[idx]
			}
			if pag.done() {
				if gitTargets > 1 && aheadTargets <= 1 && p.Kind != domain.ProjectKindDir {
					if vp, vpErr := verifyProjectDir(p); vpErr == nil {
						if vp.kind != domain.ProjectKindDir {
							if meta, metaErr := i.resolveBranchMetaCached(ctx, metaCache, vp, baseRef); metaErr == nil && meta.aheadCount > 0 {
								aheadTargets++
								if aheadTargets == 1 {
									aheadMeta = meta
								}
							}
						}
						vp.close()
					}
					continue
				}
				break
			}
			meta, leftRef, rightRef, matched, err := i.collectProjectDiffStreaming(ctx, p, mode, baseRef, probe, metaCache, &pag)
			if err != nil {
				return domain.WorkspaceDiff{}, err
			}
			if !matched {
				continue
			}
			if gitTargets == 1 && !hasMeta {
				hasMeta = true
				topMeta = meta
				topLeftRef = leftRef
				topRightRef = rightRef
			} else if gitTargets > 1 && meta.aheadCount > 0 {
				aheadTargets++
				if aheadTargets == 1 {
					aheadMeta = meta
				}
			}
		}
	}

	if mode == domain.DiffModeCommit && !commitMatched {
		return domain.WorkspaceDiff{}, fmt.Errorf("%w: commit %q not found", domain.ErrNotFound, commitRef)
	}

	if pag.hasMore && currentFP == "" {
		var fpErr error
		currentFP, fpErr = i.computeDiffFingerprint(ctx, targets, mode, baseRef, metaCache)
		if fpErr != nil {
			return domain.WorkspaceDiff{}, fpErr
		}
	}

	res := pag.result(currentFP)
	res.Mode = mode
	if hasMeta {
		res.BaseRef = topMeta.baseRef
		res.MergeBaseSHA = topMeta.mergeBaseSHA
		res.HeadSHA = topMeta.headSHA
		res.LeftRef = topLeftRef
		res.RightRef = topRightRef
		res.AheadCount = topMeta.aheadCount
		res.Commits = topMeta.commits
	} else if gitTargets > 1 && aheadTargets == 1 {
		// In multi-target views (e.g. clean primary repo + 1 active linked worktree),
		// surface branch commits and ahead count from the sole branch ahead of base.
		// Leave top-level LeftRef/RightRef empty because each DiffFile carries its own refs.
		res.BaseRef = aheadMeta.baseRef
		res.MergeBaseSHA = aheadMeta.mergeBaseSHA
		res.HeadSHA = aheadMeta.headSHA
		res.AheadCount = aheadMeta.aheadCount
		res.Commits = aheadMeta.commits
	}
	return res, nil
}

type workingDiffProbe struct {
	probed      bool
	hasStaged   bool
	hasUnstaged bool
	untracked   []string
}

func (p workingDiffProbe) isClean() bool {
	return p.probed && !p.hasStaged && !p.hasUnstaged && len(p.untracked) == 0
}

func (i *Inspector) probeWorkingDiffTargets(
	ctx context.Context,
	targets []domain.ProjectRef,
	explicitBase string,
	metaCache *branchMetaCache,
) []workingDiffProbe {
	probes := make([]workingDiffProbe, len(targets))
	if len(targets) == 1 {
		probes[0] = i.probeWorkingDiffTarget(ctx, targets[0], explicitBase, metaCache)
		return probes
	}
	const maxConcurrentProbes = 8
	sem := make(chan struct{}, min(len(targets), maxConcurrentProbes))
	var wg sync.WaitGroup
	for idx, p := range targets {
		sem <- struct{}{}
		wg.Add(1)
		go func(pos int, ref domain.ProjectRef) {
			defer wg.Done()
			defer func() { <-sem }()
			probes[pos] = i.probeWorkingDiffTarget(ctx, ref, explicitBase, metaCache)
		}(idx, p)
	}
	wg.Wait()
	return probes
}

func (i *Inspector) probeWorkingDiffTarget(
	ctx context.Context,
	p domain.ProjectRef,
	explicitBase string,
	metaCache *branchMetaCache,
) workingDiffProbe {
	vp, err := verifyProjectDir(p)
	if err != nil {
		return workingDiffProbe{}
	}
	defer vp.close()
	if vp.kind == domain.ProjectKindDir {
		return workingDiffProbe{probed: true}
	}

	statusArgs := i.appendProtectedExcludePathspec(
		[]string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=dirty"},
		vp.canonicalPath,
	)

	var (
		statusRes gitRunResult
		statusErr error
		meta      branchDiffMeta
		metaErr   error
		wg        sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		statusRes, statusErr = i.runGit(ctx, vp, i.maxDiffBytes, statusArgs...)
	}()
	go func() {
		defer wg.Done()
		meta, metaErr = i.resolveBranchMeta(ctx, vp, explicitBase)
	}()
	wg.Wait()

	if metaErr == nil && metaCache != nil {
		metaCache.set(vp.canonicalPath, explicitBase, meta)
	}
	if statusErr != nil || statusRes.truncated {
		return workingDiffProbe{}
	}
	counts := parsePorcelainV1ZFiltered(statusRes.stdout, func(entryPath string) bool {
		return i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(entryPath))
	})
	return workingDiffProbe{
		probed:      true,
		hasStaged:   counts.staged > 0,
		hasUnstaged: counts.unstaged > 0,
		untracked:   counts.untracked,
	}
}

const diffCursorFingerprintHexLen = 16

func parseDiffCursor(cursor string) (int, string, error) {
	trimmed := strings.TrimSpace(cursor)
	if trimmed == "" {
		return 0, "", nil
	}
	offsetStr, fp, hasFP := strings.Cut(trimmed, ".")
	n, err := strconv.Atoi(offsetStr)
	if err != nil || n < 0 {
		return 0, "", fmt.Errorf("%w: invalid diff cursor", domain.ErrBadRequest)
	}
	if !hasFP {
		return n, "", nil
	}
	if len(fp) != diffCursorFingerprintHexLen {
		return 0, "", fmt.Errorf("%w: invalid diff cursor", domain.ErrBadRequest)
	}
	if _, err := hex.DecodeString(fp); err != nil {
		return 0, "", fmt.Errorf("%w: invalid diff cursor", domain.ErrBadRequest)
	}
	return n, strings.ToLower(fp), nil
}

func commitDiffFingerprint(commitRef, projectName, leftTree, rightTree string) string {
	h := sha256.New()
	for _, part := range []string{string(domain.DiffModeCommit), commitRef, projectName, leftTree, rightTree} {
		_, _ = io.WriteString(h, part)
		_, _ = h.Write([]byte{0})
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

func (i *Inspector) runWorkingStatusForFingerprint(ctx context.Context, vp *verifiedProject) (gitRunResult, error) {
	statusArgs := i.appendProtectedExcludePathspec(
		[]string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=dirty"},
		vp.canonicalPath,
	)
	res, err := i.runGit(ctx, vp, i.maxDiffBytes, statusArgs...)
	if err != nil {
		return gitRunResult{}, wrapGitError("git status", res, err)
	}
	return res, nil
}

// computeDiffFingerprint hashes the ordered target set and each repository's
// relevant revisions (plus working-tree status for working/branch modes) so
// paginated continuation fails with ErrConflict if any repo shifts between pages.
func (i *Inspector) computeDiffFingerprint(
	ctx context.Context,
	targets []domain.ProjectRef,
	mode domain.DiffMode,
	explicitBase string,
	metaCache *branchMetaCache,
) (string, error) {
	h := sha256.New()
	writePart := func(s string) {
		_, _ = io.WriteString(h, s)
		_, _ = h.Write([]byte{0})
	}
	writePart(string(mode))
	writePart(explicitBase)
	writePart(strconv.Itoa(len(targets)))

	for _, p := range targets {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		vp, err := verifyProjectDir(p)
		if err != nil {
			return "", err
		}
		writePart(p.Name)
		writePart(string(vp.kind))
		writePart(vp.canonicalPath)
		if vp.kind == domain.ProjectKindDir {
			vp.close()
			continue
		}
		switch mode {
		case domain.DiffModeCommits:
			meta, metaErr := i.resolveBranchMetaCached(ctx, metaCache, vp, explicitBase)
			vp.close()
			if metaErr != nil {
				return "", metaErr
			}
			if meta.mergeBaseErr != nil {
				return "", meta.mergeBaseErr
			}
			writePart(meta.headSHA)
			writePart(meta.mergeBaseSHA)
		case domain.DiffModeBranch:
			meta, metaErr := i.resolveBranchMetaCached(ctx, metaCache, vp, explicitBase)
			if metaErr != nil {
				vp.close()
				return "", metaErr
			}
			if meta.mergeBaseErr != nil {
				vp.close()
				return "", meta.mergeBaseErr
			}
			statusRes, statusErr := i.runWorkingStatusForFingerprint(ctx, vp)
			vp.close()
			if statusErr != nil {
				return "", statusErr
			}
			writePart(meta.headSHA)
			writePart(meta.mergeBaseSHA)
			if statusRes.truncated {
				writePart("truncated")
			}
			_, _ = h.Write(statusRes.stdout)
			_, _ = h.Write([]byte{0})
		default:
			var (
				headSHA    string
				headCached bool
			)
			if metaCache != nil {
				if cached, ok := metaCache.get(vp.canonicalPath, explicitBase); ok {
					headSHA = cached.headSHA
					headCached = true
				}
			}
			if !headCached {
				var headErr error
				headSHA, _, headErr = i.resolveCommitSHA(ctx, vp, "HEAD")
				if headErr != nil {
					vp.close()
					return "", headErr
				}
			}
			statusRes, statusErr := i.runWorkingStatusForFingerprint(ctx, vp)
			vp.close()
			if statusErr != nil {
				return "", statusErr
			}
			writePart(headSHA)
			if statusRes.truncated {
				writePart("truncated")
			}
			_, _ = h.Write(statusRes.stdout)
			_, _ = h.Write([]byte{0})
		}
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8]), nil
}

func selectDiffProjects(projects []domain.ProjectRef, filter string) ([]domain.ProjectRef, error) {
	trimmed := strings.TrimSpace(filter)
	if trimmed == "" {
		return projects, nil
	}
	matched := make([]domain.ProjectRef, 0, 1)
	for _, p := range projects {
		if p.Name == trimmed {
			matched = append(matched, p)
		}
	}
	if len(matched) == 0 {
		return nil, fmt.Errorf("%w: project %q is not attached to session", domain.ErrForbidden, trimmed)
	}
	return matched, nil
}

func (i *Inspector) findCommitTarget(
	ctx context.Context,
	targets []domain.ProjectRef,
	explicitBase string,
	commitRef string,
	metaCache *branchMetaCache,
) (domain.ProjectRef, string, string, string, string, branchDiffMeta, bool, error) {
	type candidate struct {
		project   domain.ProjectRef
		leftTree  string
		rightTree string
		leftRef   string
		rightRef  string
		meta      branchDiffMeta
	}
	var fallback *candidate
	for _, p := range targets {
		if err := ctx.Err(); err != nil {
			return domain.ProjectRef{}, "", "", "", "", branchDiffMeta{}, false, err
		}
		vp, err := verifyProjectDir(p)
		if err != nil {
			return domain.ProjectRef{}, "", "", "", "", branchDiffMeta{}, false, err
		}
		if vp.kind == domain.ProjectKindDir {
			vp.close()
			continue
		}
		leftTree, rightTree, leftRef, rightRef, found, err := i.resolveCommitEndpoints(ctx, vp, commitRef)
		if err != nil {
			vp.close()
			return domain.ProjectRef{}, "", "", "", "", branchDiffMeta{}, false, err
		}
		if !found {
			vp.close()
			continue
		}
		meta, err := i.resolveBranchMetaCached(ctx, metaCache, vp, explicitBase)
		vp.close()
		if err != nil {
			return domain.ProjectRef{}, "", "", "", "", branchDiffMeta{}, false, err
		}
		onBranch := meta.headSHA == rightTree
		if !onBranch {
			for _, c := range meta.commits {
				if c.SHA == rightTree {
					onBranch = true
					break
				}
			}
		}
		if onBranch {
			return p, leftTree, rightTree, leftRef, rightRef, meta, true, nil
		}
		if fallback == nil {
			fallback = &candidate{
				project:   p,
				leftTree:  leftTree,
				rightTree: rightTree,
				leftRef:   leftRef,
				rightRef:  rightRef,
				meta:      meta,
			}
		}
	}
	if fallback != nil {
		return fallback.project, fallback.leftTree, fallback.rightTree, fallback.leftRef, fallback.rightRef, fallback.meta, true, nil
	}
	return domain.ProjectRef{}, "", "", "", "", branchDiffMeta{}, false, nil
}

func (i *Inspector) collectProjectDiffStreaming(
	ctx context.Context,
	p domain.ProjectRef,
	mode domain.DiffMode,
	explicitBase string,
	probe workingDiffProbe,
	metaCache *branchMetaCache,
	pag *diffPaginator,
) (branchDiffMeta, string, string, bool, error) {
	vp, err := verifyProjectDir(p)
	if err != nil {
		return branchDiffMeta{}, "", "", false, err
	}
	defer vp.close()

	if vp.kind == domain.ProjectKindDir {
		return branchDiffMeta{}, "", "", false, nil
	}

	if mode == domain.DiffModeCommits {
		var (
			meta    branchDiffMeta
			hasMeta bool
		)
		if metaCache != nil {
			meta, hasMeta = metaCache.get(vp.canonicalPath, explicitBase)
		}
		if !hasMeta {
			resolved, baseErr := i.resolveBranchBase(ctx, vp, explicitBase)
			if baseErr != nil {
				return branchDiffMeta{}, "", "", false, baseErr
			}
			if !resolved.complete && resolved.meta.mergeBaseErr == nil &&
				resolved.meta.headSHA != "" && resolved.meta.mergeBaseSHA != "" &&
				resolved.meta.mergeBaseSHA != resolved.meta.headSHA {
				var (
					commitsMeta branchDiffMeta
					commitsErr  error
					diffErr     error
					wg          sync.WaitGroup
				)
				wg.Add(2)
				go func() {
					defer wg.Done()
					commitsMeta, commitsErr = i.fetchBranchCommits(ctx, vp, resolved)
				}()
				go func() {
					defer wg.Done()
					diffErr = i.collectRangeDiffStreaming(
						ctx,
						vp,
						p.Name,
						resolved.meta.mergeBaseSHA,
						resolved.meta.headSHA,
						resolved.meta.mergeBaseSHA,
						resolved.meta.headSHA,
						pag,
					)
				}()
				wg.Wait()
				if commitsErr != nil {
					return branchDiffMeta{}, "", "", false, commitsErr
				}
				if diffErr != nil {
					return branchDiffMeta{}, "", "", false, diffErr
				}
				if metaCache != nil {
					metaCache.set(vp.canonicalPath, explicitBase, commitsMeta)
				}
				return commitsMeta, commitsMeta.mergeBaseSHA, commitsMeta.headSHA, true, nil
			}
			var metaErr error
			meta, metaErr = i.fetchBranchCommits(ctx, vp, resolved)
			if metaErr != nil {
				return branchDiffMeta{}, "", "", false, metaErr
			}
			if metaCache != nil {
				metaCache.set(vp.canonicalPath, explicitBase, meta)
			}
		}
		if meta.mergeBaseErr != nil {
			return branchDiffMeta{}, "", "", false, meta.mergeBaseErr
		}
		if meta.headSHA == "" || meta.mergeBaseSHA == "" || meta.mergeBaseSHA == meta.headSHA {
			return meta, meta.mergeBaseSHA, meta.headSHA, true, nil
		}
		if err := i.collectRangeDiffStreaming(ctx, vp, p.Name, meta.mergeBaseSHA, meta.headSHA, meta.mergeBaseSHA, meta.headSHA, pag); err != nil {
			return branchDiffMeta{}, "", "", false, err
		}
		return meta, meta.mergeBaseSHA, meta.headSHA, true, nil
	}

	meta, err := i.resolveBranchMetaCached(ctx, metaCache, vp, explicitBase)
	if err != nil {
		return branchDiffMeta{}, "", "", false, err
	}

	switch mode {
	case domain.DiffModeBranch:
		if meta.mergeBaseErr != nil {
			return branchDiffMeta{}, "", "", false, meta.mergeBaseErr
		}
		if meta.headSHA == "" {
			if err := i.collectWorkingDiffStreaming(ctx, vp, p.Name, "", workingDiffProbe{}, pag); err != nil {
				return branchDiffMeta{}, "", "", false, err
			}
			return meta, "", "", true, nil
		}
		baseTree := meta.mergeBaseSHA
		if baseTree == "" {
			baseTree = meta.headSHA
		}
		if err := i.collectRangeDiffStreaming(ctx, vp, p.Name, baseTree, "", baseTree, "", pag); err != nil {
			return branchDiffMeta{}, "", "", false, err
		}
		if !pag.done() {
			if err := i.collectUntrackedDiffStreaming(ctx, vp, p.Name, pag); err != nil {
				return branchDiffMeta{}, "", "", false, err
			}
		}
		return meta, baseTree, "", true, nil

	default:
		if probe.isClean() {
			return meta, meta.headSHA, "", true, nil
		}
		if err := i.collectWorkingDiffStreaming(ctx, vp, p.Name, meta.headSHA, probe, pag); err != nil {
			return branchDiffMeta{}, "", "", false, err
		}
		return meta, meta.headSHA, "", true, nil
	}
}

func (i *Inspector) collectWorkingDiffStreaming(
	ctx context.Context,
	vp *verifiedProject,
	projectName string,
	headSHA string,
	probe workingDiffProbe,
	pag *diffPaginator,
) error {
	// 1. Staged changes: lightweight --name-status -z first, fetching patches only inside the active page window.
	// Record staged paths so unstaged diffs for paths already modified in the index do not mislabel HEAD as their left side.
	stagedPaths := make(map[string]struct{})
	if !probe.probed || probe.hasStaged {
		if err := i.collectTrackedDiffStreaming(ctx, vp, projectName, true, headSHA, stagedPaths, pag); err != nil {
			return err
		}
		if pag.done() {
			return nil
		}
	}

	// 2. Unstaged changes.
	if !probe.probed || probe.hasUnstaged {
		if err := i.collectTrackedDiffStreaming(ctx, vp, projectName, false, headSHA, stagedPaths, pag); err != nil {
			return err
		}
		if pag.done() {
			return nil
		}
	}

	// 3. Untracked files discovered via porcelain v1 -z and read strictly via os.OpenRoot only inside the page window.
	if probe.probed {
		if len(probe.untracked) == 0 {
			return nil
		}
		return i.collectUntrackedPathsStreaming(ctx, vp, projectName, probe.untracked, pag)
	}
	return i.collectUntrackedDiffStreaming(ctx, vp, projectName, pag)
}

func (i *Inspector) collectTrackedDiffStreaming(
	ctx context.Context,
	vp *verifiedProject,
	projectName string,
	staged bool,
	headSHA string,
	stagedPaths map[string]struct{},
	pag *diffPaginator,
) error {
	listArgs := []string{"diff"}
	op := "git diff"
	if staged {
		listArgs = append(listArgs, "--cached")
		op = "git diff --cached"
	}
	listArgs = append(listArgs, "--name-status", "-z", "--find-renames", "--ignore-submodules=dirty")
	listArgs = i.appendProtectedExcludePathspec(listArgs, vp.canonicalPath)

	listRes, listErr := i.runGit(ctx, vp, i.maxDiffBytes, listArgs...)
	if listErr != nil {
		return wrapGitError(op, listRes, listErr)
	}
	if listRes.truncated {
		pag.truncated = true
	}

	entries := parseNameStatusZ(listRes.stdout, listRes.truncated)
	if staged && stagedPaths != nil {
		for _, entry := range entries {
			stagedPaths[entry.path] = struct{}{}
			if entry.oldPath != "" {
				stagedPaths[entry.oldPath] = struct{}{}
			}
		}
	}

	resolveEntryHeadSHA := func(entry diffNameStatusEntry) string {
		entryHeadSHA := headSHA
		if !staged && stagedPaths != nil {
			if _, isStaged := stagedPaths[entry.path]; isStaged {
				entryHeadSHA = ""
			} else if entry.oldPath != "" {
				if _, isOldStaged := stagedPaths[entry.oldPath]; isOldStaged {
					entryHeadSHA = ""
				}
			}
		}
		return entryHeadSHA
	}

	baseArgs := make([]string, 0, 9)
	baseArgs = append(baseArgs, "diff")
	if staged {
		baseArgs = append(baseArgs, "--cached")
	}
	baseArgs = append(baseArgs, "--no-ext-diff", "--no-textconv", "--find-renames", "--ignore-submodules=dirty", "--unified=3", "--diff-filter=ADMRC")

	spec := batchDiffSpec{
		op:          op,
		projectName: projectName,
		staged:      staged,
		baseArgs:    baseArgs,
		decorateFile: func(entry diffNameStatusEntry, df *domain.DiffFile) {
			if entryHeadSHA := resolveEntryHeadSHA(entry); entryHeadSHA != "" && df.Status != domain.DiffFileStatusAdded {
				df.LeftRef = entryHeadSHA
			}
		},
		fetchFallback: func(ctx context.Context, entry diffNameStatusEntry, gitOutLimit int) (domain.DiffFile, bool, error) {
			return i.fetchSingleFileDiff(ctx, vp, projectName, staged, resolveEntryHeadSHA(entry), entry, gitOutLimit)
		},
	}
	return i.collectEntriesDiffStreaming(ctx, vp, entries, spec, pag)
}

func (i *Inspector) collectUntrackedDiffStreaming(
	ctx context.Context,
	vp *verifiedProject,
	projectName string,
	pag *diffPaginator,
) error {
	statusArgs := i.appendProtectedExcludePathspec(
		[]string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=dirty"},
		vp.canonicalPath,
	)
	statusRes, statusErr := i.runGit(ctx, vp, i.maxDiffBytes, statusArgs...)
	if statusErr != nil {
		return wrapGitError("git status", statusRes, statusErr)
	}
	if statusRes.truncated {
		pag.truncated = true
	}

	counts := parsePorcelainV1ZFiltered(statusRes.stdout, func(entryPath string) bool {
		return i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(entryPath))
	})
	return i.collectUntrackedPathsStreaming(ctx, vp, projectName, counts.untracked, pag)
}

func (i *Inspector) collectUntrackedPathsStreaming(
	ctx context.Context,
	vp *verifiedProject,
	projectName string,
	rawPaths []string,
	pag *diffPaginator,
) error {
	untracked := append([]string(nil), rawPaths...)
	sort.Strings(untracked)
	for _, relPath := range untracked {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(relPath)) {
			continue
		}
		// Validate path containment and regular-file eligibility without opening or reading file contents.
		if !isEligibleUntrackedFile(vp.root, relPath) {
			continue
		}
		decision := pag.classifyNext()
		if decision < 0 {
			continue
		}
		if decision > 0 {
			return nil
		}

		df, ok, err := buildUntrackedDiffFile(
			ctx,
			vp.root,
			projectName,
			relPath,
			i.singleFileUntrackedReadLimit(pag),
			i.maxFilePatchBytes,
		)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if pag.addLoaded(df) {
			return nil
		}
	}
	return nil
}

func (i *Inspector) singleFileGitOutLimit(pag *diffPaginator) int {
	capBytes := i.maxFilePatchBytes
	if pag.maxTotalBytes > 0 {
		if len(pag.page) == 0 {
			capBytes = min(capBytes, pag.maxTotalBytes)
		} else {
			capBytes = min(capBytes, pag.remainingBytes()+64)
		}
	}
	return max(capBytes, minSingleFileDiffReadBytes)
}

func (i *Inspector) singleFileUntrackedReadLimit(pag *diffPaginator) int {
	limit := i.maxFilePatchBytes
	if pag.maxTotalBytes > 0 {
		if len(pag.page) == 0 {
			limit = min(limit, max(pag.maxTotalBytes, binarySniffLimit))
		} else {
			limit = min(limit, max(pag.remainingBytes()+1, binarySniffLimit))
		}
	}
	return limit
}

func (i *Inspector) fetchSingleFileDiff(
	ctx context.Context,
	vp *verifiedProject,
	projectName string,
	staged bool,
	headSHA string,
	entry diffNameStatusEntry,
	gitOutLimit int,
) (domain.DiffFile, bool, error) {
	args := make([]string, 0, 10)
	args = append(args, "diff")
	op := "git diff"
	if staged {
		args = append(args, "--cached")
		op = "git diff --cached"
	}
	args = append(args, "--no-ext-diff", "--no-textconv", "--find-renames", "--ignore-submodules=dirty", "--unified=3")
	// A literal directory pathspec can match changes to its descendants.
	// Keep only the requested change kind, including both sections for T.
	switch entry.status {
	case 'A', 'D', 'M', 'T', 'R', 'C':
		args = append(args, "--diff-filter="+string(entry.status))
	}
	args = append(args, "--")
	if (entry.status == 'R' || entry.status == 'C') && entry.oldPath != "" && entry.oldPath != entry.path {
		args = append(args, ":(literal)"+entry.oldPath, ":(literal)"+entry.path)
	} else {
		args = append(args, ":(literal)"+entry.path)
	}

	res, err := i.runGit(ctx, vp, gitOutLimit, args...)
	if err != nil {
		return domain.DiffFile{}, false, wrapGitError(op, res, err)
	}

	file, ok := parseTrackedPatch(projectName, staged, entry, string(res.stdout), res.truncated, i.maxFilePatchBytes)
	if ok && headSHA != "" && file.Status != domain.DiffFileStatusAdded {
		file.LeftRef = headSHA
	}
	return file, ok, nil
}

func parseNameStatusZ(raw []byte, rawTruncated bool) []diffNameStatusEntry {
	if len(raw) == 0 {
		return nil
	}
	if rawTruncated {
		lastNul := bytes.LastIndexByte(raw, 0)
		if lastNul < 0 {
			return nil
		}
		raw = raw[:lastNul+1]
	}

	tokens := bytes.Split(raw, []byte{0})
	if len(tokens) > 0 && len(tokens[len(tokens)-1]) == 0 {
		tokens = tokens[:len(tokens)-1]
	}

	entries := make([]diffNameStatusEntry, 0, len(tokens)/2)
	for idx := 0; idx < len(tokens); {
		statusTok := string(tokens[idx])
		if statusTok == "" {
			idx++
			continue
		}
		code := statusTok[0]
		if code == 'R' || code == 'C' {
			if idx+2 >= len(tokens) {
				break
			}
			oldP := string(tokens[idx+1])
			newP := string(tokens[idx+2])
			if newP != "" {
				entries = append(entries, diffNameStatusEntry{
					status:  code,
					oldPath: oldP,
					path:    newP,
				})
			}
			idx += 3
			continue
		}
		if idx+1 >= len(tokens) {
			break
		}
		p := string(tokens[idx+1])
		if p != "" {
			entries = append(entries, diffNameStatusEntry{
				status: code,
				path:   p,
			})
		}
		idx += 2
	}
	return entries
}

func isEligibleUntrackedFile(root *os.Root, relPath string) bool {
	if relPath == "" || hasTraversalSegment(relPath) {
		return false
	}
	info, err := root.Stat(filepath.FromSlash(relPath))
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

func buildUntrackedDiffFile(
	ctx context.Context,
	root *os.Root,
	projectName, relPath string,
	readLimitBytes, maxPatchBytes int,
) (domain.DiffFile, bool, error) {
	if hasTraversalSegment(relPath) {
		return domain.DiffFile{}, false, nil
	}

	f, err := root.Open(filepath.FromSlash(relPath))
	if err != nil {
		// Reject symlinks escaping the root or vanished files without failing the diff.
		return domain.DiffFile{}, false, nil
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return domain.DiffFile{}, false, nil
	}

	if readLimitBytes <= 0 || (maxPatchBytes > 0 && readLimitBytes > maxPatchBytes) {
		readLimitBytes = maxPatchBytes
	}

	data, fileTruncated, err := readBoundedWithContext(ctx, f, int64(readLimitBytes))
	if err != nil {
		if ctx.Err() != nil {
			return domain.DiffFile{}, false, ctx.Err()
		}
		return domain.DiffFile{}, false, nil
	}

	if isBinarySample(data, binarySniffLimit, fileTruncated) {
		return domain.DiffFile{
			ProjectName: projectName,
			Path:        relPath,
			Status:      domain.DiffFileStatusUntracked,
			Staged:      false,
			Binary:      true,
			Patch:       fmt.Sprintf("Binary file %s (untracked)\n", relPath),
		}, true, nil
	}

	if fileTruncated {
		data = trimIncompleteTrailingUTF8(data)
	}

	patch, additions, patchTruncated := formatUntrackedPatch(relPath, string(data), maxPatchBytes)
	return domain.DiffFile{
		ProjectName: projectName,
		Path:        relPath,
		Status:      domain.DiffFileStatusUntracked,
		Staged:      false,
		Binary:      false,
		Additions:   additions,
		Deletions:   0,
		Patch:       patch,
		Truncated:   fileTruncated || patchTruncated,
	}, true, nil
}

func formatUntrackedPatch(relPath, content string, maxPatchBytes int) (string, int, bool) {
	if content == "" {
		patch := fmt.Sprintf("diff --git a/%s b/%s\nnew file mode 100644\n", relPath, relPath)
		return truncatePatch(patch, maxPatchBytes)
	}

	lines := strings.Split(content, "\n")
	trailingNewline := strings.HasSuffix(content, "\n")
	if trailingNewline {
		lines = lines[:len(lines)-1]
	}

	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n", relPath, relPath)
	b.WriteString("new file mode 100644\n")
	b.WriteString("--- /dev/null\n")
	fmt.Fprintf(&b, "+++ b/%s\n", relPath)
	fmt.Fprintf(&b, "@@ -0,0 +1,%d @@\n", len(lines))
	for _, line := range lines {
		b.WriteByte('+')
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if !trailingNewline {
		b.WriteString("\\ No newline at end of file\n")
	}

	patch, truncated := truncatePatchString(b.String(), maxPatchBytes)
	return patch, len(lines), truncated
}

func truncatePatch(patch string, maxBytes int) (string, int, bool) {
	p, trunc := truncatePatchString(patch, maxBytes)
	return p, 0, trunc
}

func truncatePatchString(patch string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(patch) <= maxBytes {
		return patch, false
	}
	trimmed := trimIncompleteTrailingUTF8([]byte(patch[:maxBytes]))
	return string(trimmed), true
}

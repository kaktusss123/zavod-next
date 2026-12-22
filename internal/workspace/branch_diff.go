package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	emptyTreeSHA1      = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	emptyTreeSHA256    = "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	maxDiffCommitsList = 50
	maxGitLogBytes     = 256 * 1024
	maxGitRefLength    = 256
)

type branchDiffMeta struct {
	baseRef      string
	mergeBaseSHA string
	mergeBaseErr error
	headSHA      string
	aheadCount   int
	commits      []domain.DiffCommit
}

// ValidateGitRef validates a user-supplied Git revision or branch name against
// option injection, range expressions, reflog expressions, and unsafe characters.
func ValidateGitRef(ref string) error {
	if ref == "" || strings.TrimSpace(ref) != ref {
		return fmt.Errorf("%w: invalid git ref", domain.ErrBadRequest)
	}
	if len(ref) > maxGitRefLength {
		return fmt.Errorf("%w: git ref is too long", domain.ErrBadRequest)
	}
	if strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, ".") || strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, "/") {
		return fmt.Errorf("%w: invalid git ref %q", domain.ErrBadRequest, ref)
	}
	if strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.Contains(ref, "//") || strings.Contains(ref, "/.") || strings.HasSuffix(ref, ".lock") {
		return fmt.Errorf("%w: invalid git ref %q", domain.ErrBadRequest, ref)
	}
	for _, r := range ref {
		if r <= 0x20 || r == 0x7f {
			return fmt.Errorf("%w: invalid git ref %q", domain.ErrBadRequest, ref)
		}
		switch r {
		case ':', '?', '*', '[', '\\', '~', '^':
			return fmt.Errorf("%w: invalid git ref %q", domain.ErrBadRequest, ref)
		}
	}
	return nil
}

func normalizeDiffMode(mode domain.DiffMode) (domain.DiffMode, error) {
	switch mode {
	case "", domain.DiffModeWorking:
		return domain.DiffModeWorking, nil
	case domain.DiffModeCommits, domain.DiffModeBranch, domain.DiffModeCommit:
		return mode, nil
	default:
		return "", fmt.Errorf("%w: unsupported diff mode %q", domain.ErrBadRequest, mode)
	}
}

func emptyTreeForSHA(sha string) string {
	if len(sha) == 64 {
		return emptyTreeSHA256
	}
	return emptyTreeSHA1
}

func (i *Inspector) resolveCommitSHA(ctx context.Context, vp *verifiedProject, ref string) (string, bool, error) {
	res, err := i.runGit(ctx, vp, maxGitFileBytes, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		if errors.Is(err, domain.ErrForbidden) || ctx.Err() != nil || (vp.sessionGit && errors.Is(err, context.DeadlineExceeded)) {
			return "", false, err
		}
		return "", false, nil
	}
	sha := strings.TrimSpace(string(res.stdout))
	if sha == "" {
		return "", false, nil
	}
	return sha, true, nil
}

func (i *Inspector) resolveBranchMetaCached(
	ctx context.Context,
	cache *branchMetaCache,
	vp *verifiedProject,
	explicitBase string,
) (branchDiffMeta, error) {
	if cache != nil {
		if meta, ok := cache.get(vp.canonicalPath, explicitBase); ok {
			return meta, nil
		}
	}
	meta, err := i.resolveBranchMeta(ctx, vp, explicitBase)
	if err != nil {
		return branchDiffMeta{}, err
	}
	if cache != nil {
		cache.set(vp.canonicalPath, explicitBase, meta)
	}
	return meta, nil
}

type resolvedBranchBase struct {
	meta     branchDiffMeta
	baseSHA  string
	complete bool
}

func (i *Inspector) resolveBranchBase(ctx context.Context, vp *verifiedProject, explicitBase string) (resolvedBranchBase, error) {
	if explicitBase != "" {
		if err := ValidateGitRef(explicitBase); err != nil {
			return resolvedBranchBase{}, err
		}
	}

	var (
		headSHA   string
		hasHead   bool
		headErr   error
		baseRef   string
		baseSHA   string
		baseFound bool
		baseErr   error
	)

	if explicitBase != "" {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			headSHA, hasHead, headErr = i.resolveCommitSHA(ctx, vp, "HEAD")
		}()
		go func() {
			defer wg.Done()
			baseSHA, baseFound, baseErr = i.resolveCommitSHA(ctx, vp, explicitBase)
		}()
		wg.Wait()

		if headErr != nil {
			return resolvedBranchBase{}, headErr
		}
		if !hasHead {
			return resolvedBranchBase{complete: true}, nil
		}
		if baseErr != nil {
			return resolvedBranchBase{}, baseErr
		}
		if !baseFound {
			return resolvedBranchBase{}, fmt.Errorf("%w: base ref %q not found", domain.ErrBadRequest, explicitBase)
		}
		baseRef = explicitBase
	} else {
		var (
			branchRes  gitRunResult
			branchErr  error
			forEachRes gitRunResult
			forEachErr error
			wg         sync.WaitGroup
		)
		wg.Add(3)
		go func() {
			defer wg.Done()
			headSHA, hasHead, headErr = i.resolveCommitSHA(ctx, vp, "HEAD")
		}()
		go func() {
			defer wg.Done()
			branchRes, branchErr = i.runGit(ctx, vp, maxGitFileBytes, "symbolic-ref", "--quiet", "--short", "HEAD")
		}()
		go func() {
			defer wg.Done()
			forEachRes, forEachErr = i.runGit(
				ctx,
				vp,
				maxMetaReadBytes,
				"for-each-ref",
				"--format=%(refname)%09%(symref:short)%09%(objecttype)%09%(*objecttype)%09%(objectname)%09%(*objectname)",
				"refs/remotes/origin/HEAD",
				"refs/heads/main",
				"refs/remotes/origin/main",
				"refs/heads/master",
				"refs/remotes/origin/master",
				"refs/heads/develop",
				"refs/remotes/origin/develop",
			)
		}()
		wg.Wait()

		if headErr != nil {
			return resolvedBranchBase{}, headErr
		}
		if !hasHead {
			return resolvedBranchBase{complete: true}, nil
		}
		currentBranch := ""
		if branchErr == nil {
			currentBranch = strings.TrimSpace(string(branchRes.stdout))
		} else if errors.Is(branchErr, domain.ErrForbidden) || ctx.Err() != nil {
			return resolvedBranchBase{}, branchErr
		}

		var detectErr error
		baseRef, baseSHA, detectErr = i.parseOrFallbackDefaultBaseRef(ctx, vp, currentBranch, forEachRes, forEachErr)
		if detectErr != nil {
			return resolvedBranchBase{}, detectErr
		}
	}

	meta := branchDiffMeta{
		headSHA: headSHA,
		baseRef: baseRef,
	}
	if meta.baseRef == "" {
		return resolvedBranchBase{meta: meta, complete: true}, nil
	}

	histKey := branchHistoryCacheKey{
		commonGitDir: commonGitDirPath(vp),
		headSHA:      meta.headSHA,
		baseRef:      meta.baseRef,
		baseSHA:      baseSHA,
	}
	if cached, ok := i.branchHistCache.get(histKey); ok {
		meta.mergeBaseSHA = cached.mergeBaseSHA
		meta.aheadCount = cached.aheadCount
		meta.commits = cached.commits
		return resolvedBranchBase{meta: meta, baseSHA: baseSHA, complete: true}, nil
	}

	if baseSHA != "" && baseSHA == meta.headSHA {
		meta.mergeBaseSHA = meta.headSHA
		i.branchHistCache.set(histKey, cachedBranchHistory{
			mergeBaseSHA: meta.mergeBaseSHA,
		})
		return resolvedBranchBase{meta: meta, baseSHA: baseSHA, complete: true}, nil
	}

	// Pass the resolved immutable SHAs rather than mutable ref names so concurrent ref
	// movement cannot poison branchHistCache with a mismatched merge-base, and avoid
	// negative-caching merge-base failures (which may be transient or resolved by unshallowing).
	mergeBaseTarget := baseSHA
	if mergeBaseTarget == "" {
		mergeBaseTarget = meta.baseRef
	}
	mbRes, mbErr := i.runGit(ctx, vp, maxGitFileBytes, "merge-base", mergeBaseTarget, meta.headSHA)
	if mbErr != nil {
		if errors.Is(mbErr, domain.ErrForbidden) || ctx.Err() != nil {
			return resolvedBranchBase{}, mbErr
		}
		meta.mergeBaseErr = fmt.Errorf("%w: cannot find common ancestor between %q and HEAD", domain.ErrBadRequest, meta.baseRef)
		return resolvedBranchBase{meta: meta, baseSHA: baseSHA, complete: true}, nil
	}
	meta.mergeBaseSHA = strings.TrimSpace(string(mbRes.stdout))
	if meta.mergeBaseSHA == "" {
		return resolvedBranchBase{meta: meta, baseSHA: baseSHA, complete: true}, nil
	}
	if meta.mergeBaseSHA == meta.headSHA {
		i.branchHistCache.set(histKey, cachedBranchHistory{
			mergeBaseSHA: meta.mergeBaseSHA,
		})
		return resolvedBranchBase{meta: meta, baseSHA: baseSHA, complete: true}, nil
	}
	return resolvedBranchBase{meta: meta, baseSHA: baseSHA, complete: false}, nil
}

func (i *Inspector) fetchBranchCommits(ctx context.Context, vp *verifiedProject, resolved resolvedBranchBase) (branchDiffMeta, error) {
	meta := resolved.meta
	if resolved.complete || meta.mergeBaseSHA == "" || meta.mergeBaseSHA == meta.headSHA {
		return meta, nil
	}

	histKey := branchHistoryCacheKey{
		commonGitDir: commonGitDirPath(vp),
		headSHA:      meta.headSHA,
		baseRef:      meta.baseRef,
		baseSHA:      resolved.baseSHA,
	}

	rangeSpec := meta.mergeBaseSHA + ".." + meta.headSHA
	logRes, logErr := i.runGit(
		ctx,
		vp,
		maxGitLogBytes,
		"log",
		"--no-show-signature",
		fmt.Sprintf("--max-count=%d", maxDiffCommitsList),
		"--format=%H%x1f%h%x1f%s%x1f%an%x1f%aI",
		rangeSpec,
	)
	if logErr != nil {
		if errors.Is(logErr, domain.ErrForbidden) || ctx.Err() != nil {
			return branchDiffMeta{}, logErr
		}
		return meta, nil
	}
	meta.commits = parseGitLogCommits(logRes.stdout, logRes.truncated)
	if !logRes.truncated && len(meta.commits) < maxDiffCommitsList {
		meta.aheadCount = len(meta.commits)
		i.branchHistCache.set(histKey, cachedBranchHistory{
			mergeBaseSHA: meta.mergeBaseSHA,
			aheadCount:   meta.aheadCount,
			commits:      meta.commits,
		})
		return meta, nil
	}

	if countRes, countErr := i.runGit(ctx, vp, maxGitFileBytes, "rev-list", "--count", rangeSpec); countErr == nil {
		if n, parseErr := strconv.Atoi(strings.TrimSpace(string(countRes.stdout))); parseErr == nil && n > 0 {
			meta.aheadCount = n
		} else {
			meta.aheadCount = len(meta.commits)
		}
		i.branchHistCache.set(histKey, cachedBranchHistory{
			mergeBaseSHA: meta.mergeBaseSHA,
			aheadCount:   meta.aheadCount,
			commits:      meta.commits,
		})
	} else if errors.Is(countErr, domain.ErrForbidden) || ctx.Err() != nil {
		return branchDiffMeta{}, countErr
	} else {
		meta.aheadCount = len(meta.commits)
	}
	return meta, nil
}

func (i *Inspector) resolveBranchMeta(ctx context.Context, vp *verifiedProject, explicitBase string) (branchDiffMeta, error) {
	resolved, err := i.resolveBranchBase(ctx, vp, explicitBase)
	if err != nil {
		return branchDiffMeta{}, err
	}
	if resolved.complete {
		return resolved.meta, nil
	}
	return i.fetchBranchCommits(ctx, vp, resolved)
}

var defaultBaseRefSpecs = []struct {
	fullRef   string
	shortName string
}{
	{fullRef: "refs/heads/main", shortName: "main"},
	{fullRef: "refs/remotes/origin/main", shortName: "origin/main"},
	{fullRef: "refs/heads/master", shortName: "master"},
	{fullRef: "refs/remotes/origin/master", shortName: "origin/master"},
	{fullRef: "refs/heads/develop", shortName: "develop"},
	{fullRef: "refs/remotes/origin/develop", shortName: "origin/develop"},
}

func (i *Inspector) parseOrFallbackDefaultBaseRef(
	ctx context.Context,
	vp *verifiedProject,
	currentBranch string,
	res gitRunResult,
	err error,
) (string, string, error) {
	if err != nil {
		if errors.Is(err, domain.ErrForbidden) || ctx.Err() != nil {
			return "", "", err
		}
		return "", "", nil
	}
	if res.truncated {
		return i.detectDefaultBaseRefExact(ctx, vp, currentBranch)
	}

	fullToShort := make(map[string]string, len(defaultBaseRefSpecs))
	for _, spec := range defaultBaseRefSpecs {
		fullToShort[spec.fullRef] = spec.shortName
	}

	var originHead string
	present := make(map[string]string, len(defaultBaseRefSpecs)+1)
	for line := range strings.SplitSeq(strings.TrimRight(string(res.stdout), "\r\n"), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 4 {
			continue
		}
		refName := parts[0]
		symrefShort := strings.TrimSpace(parts[1])
		objType := strings.TrimSpace(parts[2])
		derefType := strings.TrimSpace(parts[3])
		if objType != "commit" && derefType != "commit" {
			continue
		}
		var commitSHA string
		if len(parts) >= 6 && derefType == "commit" {
			commitSHA = strings.TrimSpace(parts[5])
		}
		if commitSHA == "" && len(parts) >= 5 && objType == "commit" {
			commitSHA = strings.TrimSpace(parts[4])
		}
		if refName == "refs/remotes/origin/HEAD" {
			if symrefShort != "" && ValidateGitRef(symrefShort) == nil {
				originHead = symrefShort
				present[symrefShort] = commitSHA
			}
			continue
		}
		if shortName, ok := fullToShort[refName]; ok {
			present[shortName] = commitSHA
		}
	}

	for _, cand := range defaultBaseCandidates(originHead, currentBranch) {
		if sha, ok := present[cand]; ok {
			return cand, sha, nil
		}
	}
	return "", "", nil
}

func defaultBaseCandidates(originHead, currentBranch string) []string {
	candidates := make([]string, 0, 10)
	seen := make(map[string]struct{}, 10)
	addCandidate := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || ValidateGitRef(ref) != nil {
			return
		}
		if _, dup := seen[ref]; dup {
			return
		}
		seen[ref] = struct{}{}
		candidates = append(candidates, ref)
	}

	if originHead != "" {
		addCandidate(originHead)
	}

	switch currentBranch {
	case "main", "master", "develop":
		addCandidate("origin/" + currentBranch)
	}

	for _, spec := range defaultBaseRefSpecs {
		if spec.shortName != currentBranch {
			addCandidate(spec.shortName)
		}
	}
	for _, spec := range defaultBaseRefSpecs {
		if spec.shortName == currentBranch {
			addCandidate(spec.shortName)
		}
	}
	return candidates
}

// detectDefaultBaseRefExact resolves candidate default base refs individually
// when git for-each-ref output is truncated by large prefix subtrees (e.g. many
// refs/heads/develop/* branches).
func (i *Inspector) detectDefaultBaseRefExact(ctx context.Context, vp *verifiedProject, currentBranch string) (string, string, error) {
	originHead := ""
	if originHeadRes, err := i.runGit(ctx, vp, maxGitFileBytes, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		originHead = strings.TrimSpace(string(originHeadRes.stdout))
	} else if errors.Is(err, domain.ErrForbidden) || ctx.Err() != nil {
		return "", "", err
	}

	for _, cand := range defaultBaseCandidates(originHead, currentBranch) {
		if sha, ok, err := i.resolveCommitSHA(ctx, vp, cand); err != nil {
			return "", "", err
		} else if ok {
			return cand, sha, nil
		}
	}
	return "", "", nil
}

func parseGitLogCommits(raw []byte, rawTruncated bool) []domain.DiffCommit {
	if len(raw) == 0 {
		return nil
	}
	if rawTruncated {
		lastNL := bytes.LastIndexByte(raw, '\n')
		if lastNL < 0 {
			return nil
		}
		raw = raw[:lastNL]
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\r\n"), "\n")
	commits := make([]domain.DiffCommit, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\x1f")
		if len(parts) < 5 {
			continue
		}
		authoredAt, _ := time.Parse(time.RFC3339, strings.TrimSpace(parts[4]))
		commits = append(commits, domain.DiffCommit{
			SHA:        parts[0],
			ShortSHA:   parts[1],
			Subject:    parts[2],
			AuthorName: parts[3],
			AuthoredAt: authoredAt,
		})
	}
	return commits
}

func (i *Inspector) resolveCommitEndpoints(
	ctx context.Context,
	vp *verifiedProject,
	commitRef string,
) (leftTree, rightTree, leftRef, rightRef string, found bool, err error) {
	commitSHA, ok, err := i.resolveCommitSHA(ctx, vp, commitRef)
	if err != nil {
		return "", "", "", "", false, err
	}
	if !ok {
		return "", "", "", "", false, nil
	}
	parentSHA, hasParent, err := i.resolveCommitSHA(ctx, vp, commitSHA+"^1")
	if err != nil {
		return "", "", "", "", false, err
	}
	if hasParent {
		return parentSHA, commitSHA, parentSHA, commitSHA, true, nil
	}
	return emptyTreeForSHA(commitSHA), commitSHA, "", commitSHA, true, nil
}

func (i *Inspector) collectRangeDiffStreaming(
	ctx context.Context,
	vp *verifiedProject,
	projectName string,
	leftTree string,
	rightTree string,
	leftRef string,
	rightRef string,
	pag *diffPaginator,
) error {
	cacheable := leftTree != "" && rightTree != "" &&
		pag.seenIndex == 0 && len(pag.page) == 0 && !pag.pageFull && !pag.hasMore && !pag.truncated
	var cacheKey rangeDiffCacheKey
	if cacheable {
		cacheKey = rangeDiffCacheKey{
			commonGitDir:      commonGitDirPath(vp),
			projectName:       projectName,
			protectedRel:      i.protectedExcludeRel(vp.canonicalPath),
			leftTree:          leftTree,
			rightTree:         rightTree,
			leftRef:           leftRef,
			rightRef:          rightRef,
			offset:            pag.offset,
			limit:             pag.limit,
			maxDiffBytes:      pag.maxTotalBytes,
			maxFilePatchBytes: i.maxFilePatchBytes,
		}
		if cached, ok := i.rangeDiffCache.get(cacheKey); ok {
			if err := vp.verifyUnchanged(); err != nil {
				return err
			}
			pag.page = slices.Clone(cached.files)
			pag.pageBytes = cached.pageBytes
			pag.seenIndex = cached.seenIndex
			pag.hasMore = cached.hasMore
			pag.truncated = cached.truncated
			pag.pageFull = cached.pageFull
			return nil
		}
	}

	listArgs := []string{"diff", "--name-status", "-z", "--find-renames", "--ignore-submodules=dirty", leftTree}
	if rightTree != "" {
		listArgs = append(listArgs, rightTree)
	}
	listArgs = i.appendProtectedExcludePathspec(listArgs, vp.canonicalPath)

	listRes, listErr := i.runGit(ctx, vp, i.maxDiffBytes, listArgs...)
	if listErr != nil {
		return wrapGitError("git diff", listRes, listErr)
	}
	if listRes.truncated {
		pag.truncated = true
	}

	entries := parseNameStatusZ(listRes.stdout, listRes.truncated)
	baseArgs := make([]string, 0, 10)
	baseArgs = append(baseArgs, "diff", "--no-ext-diff", "--no-textconv", "--find-renames", "--ignore-submodules=dirty", "--unified=3", "--diff-filter=ADMRC", leftTree)
	if rightTree != "" {
		baseArgs = append(baseArgs, rightTree)
	}
	spec := batchDiffSpec{
		op:          "git diff",
		projectName: projectName,
		staged:      false,
		baseArgs:    baseArgs,
		decorateFile: func(_ diffNameStatusEntry, df *domain.DiffFile) {
			if df.Status != domain.DiffFileStatusAdded {
				df.LeftRef = leftRef
			}
			if df.Status != domain.DiffFileStatusDeleted {
				df.RightRef = rightRef
			}
		},
		fetchFallback: func(ctx context.Context, entry diffNameStatusEntry, gitOutLimit int) (domain.DiffFile, bool, error) {
			return i.fetchRangeFileDiff(ctx, vp, projectName, leftTree, rightTree, leftRef, rightRef, entry, gitOutLimit)
		},
	}
	if err := i.collectEntriesDiffStreaming(ctx, vp, entries, spec, pag); err != nil {
		return err
	}
	if cacheable && ctx.Err() == nil {
		i.rangeDiffCache.set(cacheKey, cachedRangeDiffPage{
			files:     pag.page,
			pageBytes: pag.pageBytes,
			seenIndex: pag.seenIndex,
			hasMore:   pag.hasMore,
			truncated: pag.truncated,
			pageFull:  pag.pageFull,
		})
	}
	return nil
}

func (i *Inspector) fetchRangeFileDiff(
	ctx context.Context,
	vp *verifiedProject,
	projectName string,
	leftTree string,
	rightTree string,
	leftRef string,
	rightRef string,
	entry diffNameStatusEntry,
	gitOutLimit int,
) (domain.DiffFile, bool, error) {
	args := make([]string, 0, 12)
	args = append(args, "diff", "--no-ext-diff", "--no-textconv", "--find-renames", "--ignore-submodules=dirty", "--unified=3")
	switch entry.status {
	case 'A', 'D', 'M', 'T', 'R', 'C':
		args = append(args, "--diff-filter="+string(entry.status))
	}
	args = append(args, leftTree)
	if rightTree != "" {
		args = append(args, rightTree)
	}
	args = append(args, "--")
	if (entry.status == 'R' || entry.status == 'C') && entry.oldPath != "" && entry.oldPath != entry.path {
		args = append(args, ":(literal)"+entry.oldPath, ":(literal)"+entry.path)
	} else {
		args = append(args, ":(literal)"+entry.path)
	}

	res, err := i.runGit(ctx, vp, gitOutLimit, args...)
	if err != nil {
		return domain.DiffFile{}, false, wrapGitError("git diff", res, err)
	}

	file, ok := parseTrackedPatch(projectName, false, entry, string(res.stdout), res.truncated, i.maxFilePatchBytes)
	if !ok {
		return domain.DiffFile{}, false, nil
	}
	if file.Status != domain.DiffFileStatusAdded {
		file.LeftRef = leftRef
	}
	if file.Status != domain.DiffFileStatusDeleted {
		file.RightRef = rightRef
	}
	return file, true, nil
}

// ReadAuthorizedFileAtRef reads a regular file blob at a validated Git revision strictly
// inside one of the attached Git projects' CanonicalPath roots.
func (i *Inspector) ReadAuthorizedFileAtRef(
	ctx context.Context,
	projects []domain.ProjectRef,
	reqPath string,
	ref string,
) (domain.FileContent, error) {
	if err := ctx.Err(); err != nil {
		return domain.FileContent{}, err
	}
	if err := ValidateGitRef(ref); err != nil {
		return domain.FileContent{}, err
	}
	if strings.TrimSpace(reqPath) == "" {
		return domain.FileContent{}, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	if strings.ContainsRune(reqPath, '\x00') {
		return domain.FileContent{}, fmt.Errorf("%w: path contains NUL byte", domain.ErrForbidden)
	}
	if hasTraversalSegment(reqPath) {
		return domain.FileContent{}, fmt.Errorf("%w: path traversal is not allowed", domain.ErrForbidden)
	}

	project, relSlash, displayPath, err := resolveAuthorizedProjectPath(projects, reqPath)
	if err != nil {
		return domain.FileContent{}, err
	}

	vp, err := verifyProjectDir(project)
	if err != nil {
		return domain.FileContent{}, err
	}
	defer vp.close()

	if vp.kind == domain.ProjectKindDir {
		return domain.FileContent{}, fmt.Errorf("%w: project %q is not a git repository", domain.ErrBadRequest, project.Name)
	}
	if i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(relSlash)) {
		return domain.FileContent{}, fmt.Errorf("%w: path is inside protected secret storage", domain.ErrForbidden)
	}

	commitSHA, ok, err := i.resolveCommitSHA(ctx, vp, ref)
	if err != nil {
		return domain.FileContent{}, err
	}
	if !ok {
		return domain.FileContent{}, fmt.Errorf("%w: git ref %q not found", domain.ErrNotFound, ref)
	}

	lsRes, lsErr := i.runGit(ctx, vp, maxGitFileBytes, "ls-tree", "-l", "-z", commitSHA, "--", ":(literal)"+relSlash)
	if lsErr != nil {
		return domain.FileContent{}, wrapGitError("git ls-tree", lsRes, lsErr)
	}
	entryBytes := bytes.TrimSuffix(lsRes.stdout, []byte{0})
	if len(entryBytes) == 0 {
		return domain.FileContent{}, fmt.Errorf("%w: %s not found at ref %s", domain.ErrNotFound, relSlash, ref)
	}
	// If multiple records somehow matched, inspect the exact matching path only.
	var mode, objType, objSHA string
	var sizeBytes int64
	foundEntry := false
	for _, rec := range bytes.Split(entryBytes, []byte{0}) {
		metaPart, pathPart, hasTab := bytes.Cut(rec, []byte{'\t'})
		if !hasTab || string(pathPart) != relSlash {
			continue
		}
		fields := strings.Fields(string(metaPart))
		if len(fields) < 4 {
			continue
		}
		mode = fields[0]
		objType = fields[1]
		objSHA = fields[2]
		sizeBytes, _ = strconv.ParseInt(fields[3], 10, 64)
		foundEntry = true
		break
	}
	if !foundEntry {
		return domain.FileContent{}, fmt.Errorf("%w: %s not found at ref %s", domain.ErrNotFound, relSlash, ref)
	}
	if mode == "120000" {
		return domain.FileContent{}, fmt.Errorf("%w: only regular files can be read", domain.ErrForbidden)
	}
	if objType != "blob" {
		return domain.FileContent{}, fmt.Errorf("%w: path is not a regular file at ref %s", domain.ErrBadRequest, ref)
	}

	blobRes, blobErr := i.runGit(ctx, vp, int(i.maxFileReadBytes), "cat-file", "blob", objSHA)
	if blobErr != nil {
		return domain.FileContent{}, wrapGitError("git cat-file", blobRes, blobErr)
	}

	data := blobRes.stdout
	truncated := blobRes.truncated
	if sizeBytes < int64(len(data)) {
		sizeBytes = int64(len(data))
	}

	if isBinarySample(data, binarySniffLimit, truncated) {
		return domain.FileContent{
			Path:      displayPath,
			Ref:       ref,
			SizeBytes: sizeBytes,
			Binary:    true,
			Truncated: false,
			Content:   "",
		}, nil
	}
	if truncated {
		data = trimIncompleteTrailingUTF8(data)
	}

	return domain.FileContent{
		Path:      displayPath,
		Ref:       ref,
		SizeBytes: sizeBytes,
		Binary:    false,
		Truncated: truncated,
		Content:   string(data),
	}, nil
}

// OpenAuthorizedFileAtRef opens a regular file blob at a validated Git revision
// for unlimited streaming reads strictly inside one of the attached Git projects.
func (i *Inspector) OpenAuthorizedFileAtRef(
	ctx context.Context,
	projects []domain.ProjectRef,
	reqPath string,
	ref string,
) (domain.FileStream, error) {
	if err := ctx.Err(); err != nil {
		return domain.FileStream{}, err
	}
	if err := ValidateGitRef(ref); err != nil {
		return domain.FileStream{}, err
	}
	if strings.TrimSpace(reqPath) == "" {
		return domain.FileStream{}, fmt.Errorf("%w: path is required", domain.ErrBadRequest)
	}
	if strings.ContainsRune(reqPath, '\x00') {
		return domain.FileStream{}, fmt.Errorf("%w: path contains NUL byte", domain.ErrForbidden)
	}
	if hasTraversalSegment(reqPath) {
		return domain.FileStream{}, fmt.Errorf("%w: path traversal is not allowed", domain.ErrForbidden)
	}

	project, relSlash, displayPath, err := resolveAuthorizedProjectPath(projects, reqPath)
	if err != nil {
		return domain.FileStream{}, err
	}

	vp, err := verifyProjectDir(project)
	if err != nil {
		return domain.FileStream{}, err
	}
	closeVP := true
	defer func() {
		if closeVP {
			vp.close()
		}
	}()

	if vp.kind == domain.ProjectKindDir {
		return domain.FileStream{}, fmt.Errorf("%w: project %q is not a git repository", domain.ErrBadRequest, project.Name)
	}
	if i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(relSlash)) {
		return domain.FileStream{}, fmt.Errorf("%w: path is inside protected secret storage", domain.ErrForbidden)
	}

	commitSHA, ok, err := i.resolveCommitSHA(ctx, vp, ref)
	if err != nil {
		return domain.FileStream{}, err
	}
	if !ok {
		return domain.FileStream{}, fmt.Errorf("%w: git ref %q not found", domain.ErrNotFound, ref)
	}

	lsRes, lsErr := i.runGit(ctx, vp, maxGitFileBytes, "ls-tree", "-l", "-z", commitSHA, "--", ":(literal)"+relSlash)
	if lsErr != nil {
		return domain.FileStream{}, wrapGitError("git ls-tree", lsRes, lsErr)
	}
	entryBytes := bytes.TrimSuffix(lsRes.stdout, []byte{0})
	if len(entryBytes) == 0 {
		return domain.FileStream{}, fmt.Errorf("%w: %s not found at ref %s", domain.ErrNotFound, relSlash, ref)
	}

	var mode, objType, objSHA string
	var sizeBytes int64 = -1
	foundEntry := false
	for _, rec := range bytes.Split(entryBytes, []byte{0}) {
		metaPart, pathPart, hasTab := bytes.Cut(rec, []byte{'\t'})
		if !hasTab || string(pathPart) != relSlash {
			continue
		}
		fields := strings.Fields(string(metaPart))
		if len(fields) < 4 {
			continue
		}
		mode = fields[0]
		objType = fields[1]
		objSHA = fields[2]
		if parsed, parseErr := strconv.ParseInt(fields[3], 10, 64); parseErr == nil && parsed >= 0 {
			sizeBytes = parsed
		}
		foundEntry = true
		break
	}
	if !foundEntry {
		return domain.FileStream{}, fmt.Errorf("%w: %s not found at ref %s", domain.ErrNotFound, relSlash, ref)
	}
	if mode == "120000" {
		return domain.FileStream{}, fmt.Errorf("%w: only regular files can be read", domain.ErrForbidden)
	}
	if objType != "blob" {
		return domain.FileStream{}, fmt.Errorf("%w: path is not a regular file at ref %s", domain.ErrBadRequest, ref)
	}

	cmdCtx, cancelCmd := context.WithCancel(ctx)
	cmd, err := i.prepareGitCommand(cmdCtx, vp, []string{"cat-file", "blob", objSHA})
	if err != nil {
		cancelCmd()
		return domain.FileStream{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancelCmd()
		return domain.FileStream{}, err
	}
	var stderrBuf limitedWriter
	stderrBuf.limit = maxGitStderrBytes
	cmd.Stderr = &stderrBuf
	if err := vp.verifyUnchanged(); err != nil {
		cancelCmd()
		return domain.FileStream{}, err
	}
	if err := cmd.Start(); err != nil {
		cancelCmd()
		return domain.FileStream{}, err
	}

	head := make([]byte, 512)
	n, readErr := io.ReadFull(stdout, head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		cancelCmd()
		_ = stdout.Close()
		_ = cmd.Wait()
		return domain.FileStream{}, readErr
	}
	head = head[:n]
	if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
		waitErr := cmd.Wait()
		cancelCmd()
		if waitErr != nil {
			return domain.FileStream{}, wrapGitError("git cat-file", gitRunResult{stderr: stderrBuf.buf.String()}, waitErr)
		}
		name := path.Base(relSlash)
		return domain.FileStream{
			Name:      name,
			Path:      displayPath,
			MimeType:  detectStreamMimeType(name, head),
			SizeBytes: int64(len(head)),
			Reader:    io.NopCloser(bytes.NewReader(head)),
		}, nil
	}

	closeVP = false
	name := path.Base(relSlash)
	return domain.FileStream{
		Name:      name,
		Path:      displayPath,
		MimeType:  detectStreamMimeType(name, head),
		SizeBytes: sizeBytes,
		Reader: &gitBlobStreamReader{
			r:      io.MultiReader(bytes.NewReader(head), stdout),
			stdout: stdout,
			waitFn: func() error {
				if waitErr := cmd.Wait(); waitErr != nil {
					return wrapGitError("git cat-file", gitRunResult{stderr: stderrBuf.buf.String()}, waitErr)
				}
				return nil
			},
			abortFn: cancelCmd,
			cleanup: vp.close,
		},
	}, nil
}

type gitBlobStreamReader struct {
	r       io.Reader
	stdout  io.Closer
	waitFn  func() error
	abortFn func()
	cleanup func()

	once    sync.Once
	waitErr error
}

func (g *gitBlobStreamReader) finish(abort bool) error {
	g.once.Do(func() {
		if abort {
			g.abortFn()
		}
		_ = g.stdout.Close()
		err := g.waitFn()
		g.abortFn()
		g.cleanup()
		if !abort {
			g.waitErr = err
		}
	})
	return g.waitErr
}

func (g *gitBlobStreamReader) Read(p []byte) (int, error) {
	n, err := g.r.Read(p)
	if errors.Is(err, io.EOF) {
		if waitErr := g.finish(false); waitErr != nil {
			return 0, waitErr
		}
	}
	return n, err
}

func (g *gitBlobStreamReader) Close() error {
	return g.finish(true)
}

func resolveAuthorizedProjectPath(projects []domain.ProjectRef, reqPath string) (domain.ProjectRef, string, string, error) {
	if filepath.IsAbs(reqPath) {
		cleanReq := filepath.Clean(reqPath)
		var (
			matchedProj domain.ProjectRef
			matchedRoot string
			matchedRel  string
		)
		for _, p := range projects {
			if strings.TrimSpace(p.CanonicalPath) == "" || !filepath.IsAbs(p.CanonicalPath) {
				continue
			}
			cleanRoot := filepath.Clean(p.CanonicalPath)
			rel, err := filepath.Rel(cleanRoot, cleanReq)
			if err != nil {
				continue
			}
			if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			if len(cleanRoot) > len(matchedRoot) {
				matchedProj = p
				matchedRoot = cleanRoot
				matchedRel = rel
			}
		}
		if matchedRoot == "" {
			return domain.ProjectRef{}, "", "", fmt.Errorf("%w: path is outside authorized git projects", domain.ErrForbidden)
		}
		if matchedRel == "." {
			return domain.ProjectRef{}, "", "", fmt.Errorf("%w: path refers to a directory", domain.ErrBadRequest)
		}
		return matchedProj, filepath.ToSlash(matchedRel), cleanReq, nil
	}

	normalized := strings.ReplaceAll(reqPath, "\\", "/")
	cleanRel := path.Clean(normalized)
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." ||
		strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
		return domain.ProjectRef{}, "", "", fmt.Errorf("%w: invalid relative path", domain.ErrForbidden)
	}
	firstSeg, rest, hasSlash := strings.Cut(cleanRel, "/")
	if !hasSlash || rest == "" {
		return domain.ProjectRef{}, "", "", fmt.Errorf("%w: path is outside authorized git projects", domain.ErrForbidden)
	}
	for _, p := range projects {
		if p.Name != "" && p.CanonicalPath != "" && p.Name == firstSeg {
			return p, rest, cleanRel, nil
		}
	}
	return domain.ProjectRef{}, "", "", fmt.Errorf("%w: path is outside authorized git projects", domain.ErrForbidden)
}

package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const minSingleFileDiffReadBytes = 8 << 10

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

func (p *diffPaginator) result() domain.WorkspaceDiff {
	files := p.page
	if files == nil {
		files = []domain.DiffFile{}
	}
	nextCursor := ""
	if p.hasMore {
		nextCursor = strconv.Itoa(p.offset + len(files))
	}
	return domain.WorkspaceDiff{
		Files:      files,
		Truncated:  p.truncated,
		NextCursor: nextCursor,
	}
}

// LocalDiff reads local git diffs (staged, unstaged, and untracked files) across
// attached projects or a single filtered project, with streaming pagination and size limits.
// It never performs git mutations and never reads workspace.json.
func (i *Inspector) LocalDiff(
	ctx context.Context,
	projects []domain.ProjectRef,
	opts domain.DiffOpts,
) (domain.WorkspaceDiff, error) {
	if err := ctx.Err(); err != nil {
		return domain.WorkspaceDiff{}, err
	}

	offset, err := parseDiffCursor(opts.Cursor)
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

	// When inspecting multiple repos/worktrees, quickly check in parallel which ones
	// have any dirty entries so clean worktrees skip the 3 sequential git commands.
	var skipClean []bool
	if len(targets) > 1 {
		skipClean = i.probeCleanDiffTargets(ctx, targets)
		if err := ctx.Err(); err != nil {
			return domain.WorkspaceDiff{}, err
		}
	}

	pag := newDiffPaginator(offset, limit, i.maxDiffBytes)
	for idx, p := range targets {
		if err := ctx.Err(); err != nil {
			return domain.WorkspaceDiff{}, err
		}
		if pag.done() {
			break
		}
		if skipClean != nil && skipClean[idx] {
			continue
		}
		if err := i.collectProjectDiffStreaming(ctx, p, &pag); err != nil {
			return domain.WorkspaceDiff{}, err
		}
	}

	return pag.result(), nil
}

func (i *Inspector) probeCleanDiffTargets(ctx context.Context, targets []domain.ProjectRef) []bool {
	const maxConcurrentProbes = 8
	clean := make([]bool, len(targets))
	sem := make(chan struct{}, min(len(targets), maxConcurrentProbes))
	var wg sync.WaitGroup
	for idx, p := range targets {
		sem <- struct{}{}
		wg.Add(1)
		go func(pos int, ref domain.ProjectRef) {
			defer wg.Done()
			defer func() { <-sem }()
			clean[pos] = i.isDefinitelyCleanRepo(ctx, ref)
		}(idx, p)
	}
	wg.Wait()
	return clean
}

func (i *Inspector) isDefinitelyCleanRepo(ctx context.Context, p domain.ProjectRef) bool {
	vp, err := verifyProjectDir(p)
	if err != nil {
		return false
	}
	defer vp.close()
	if vp.kind == domain.ProjectKindDir {
		return true
	}
	statusArgs := i.appendProtectedExcludePathspec(
		[]string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=dirty"},
		vp.canonicalPath,
	)
	res, err := i.runGit(ctx, vp, i.maxDiffBytes, statusArgs...)
	if err != nil || res.truncated {
		return false
	}
	counts := parsePorcelainV1ZFiltered(res.stdout, func(entryPath string) bool {
		return i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(entryPath))
	})
	return counts.staged == 0 && counts.unstaged == 0 && len(counts.untracked) == 0
}

func parseDiffCursor(cursor string) (int, error) {
	trimmed := strings.TrimSpace(cursor)
	if trimmed == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: invalid diff cursor", domain.ErrBadRequest)
	}
	return n, nil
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

func (i *Inspector) collectProjectDiffStreaming(
	ctx context.Context,
	p domain.ProjectRef,
	pag *diffPaginator,
) error {
	vp, err := verifyProjectDir(p)
	if err != nil {
		return err
	}
	defer vp.close()

	if vp.kind == domain.ProjectKindDir {
		return nil
	}

	// 1. Staged changes: lightweight --name-status -z first, fetching patches only inside the active page window.
	if err := i.collectTrackedDiffStreaming(ctx, vp, p.Name, true, pag); err != nil {
		return err
	}
	if pag.done() {
		return nil
	}

	// 2. Unstaged changes.
	if err := i.collectTrackedDiffStreaming(ctx, vp, p.Name, false, pag); err != nil {
		return err
	}
	if pag.done() {
		return nil
	}

	// 3. Untracked files discovered via porcelain v1 -z and read strictly via os.OpenRoot only inside the page window.
	return i.collectUntrackedDiffStreaming(ctx, vp, p.Name, pag)
}

func (i *Inspector) collectTrackedDiffStreaming(
	ctx context.Context,
	vp *verifiedProject,
	projectName string,
	staged bool,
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
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(entry.path)) ||
			(entry.oldPath != "" && i.isProtectedRootRel(vp.canonicalPath, filepath.FromSlash(entry.oldPath))) {
			continue
		}
		decision := pag.classifyNext()
		if decision < 0 {
			continue
		}
		if decision > 0 {
			return nil
		}

		df, ok, err := i.fetchSingleFileDiff(ctx, vp, projectName, staged, entry, i.singleFileGitOutLimit(pag))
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
	sort.Strings(counts.untracked)
	for _, relPath := range counts.untracked {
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

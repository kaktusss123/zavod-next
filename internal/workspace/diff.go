package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const minSingleFileDiffReadBytes = 8 << 10

type diffNameStatusEntry struct {
	status  byte
	oldPath string
	path    string
}

type largeTrackedPatchError struct {
	path   string
	binary bool
}

func (e *largeTrackedPatchError) Error() string {
	return fmt.Sprintf("%s: Git patch for %q exceeds the snapshot copy budget", e.Unwrap(), e.path)
}

func (*largeTrackedPatchError) Unwrap() error { return domain.ErrPayloadTooLarge }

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

	pag := newDiffPaginator(offset, limit, i.maxDiffBytes)
	for _, p := range targets {
		if err := ctx.Err(); err != nil {
			return domain.WorkspaceDiff{}, err
		}
		if pag.done() {
			break
		}
		if err := i.collectProjectDiffStreaming(ctx, p, &pag); err != nil {
			return domain.WorkspaceDiff{}, err
		}
	}

	return pag.result(), nil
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
	listArgs = append(listArgs, "--name-status", "-z", "--find-renames")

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
	statusRes, statusErr := i.runGit(
		ctx, vp, i.maxDiffBytes,
		"status", "--porcelain=v1", "-z", "--untracked-files=all",
	)
	if statusErr != nil {
		return wrapGitError("git status", statusRes, statusErr)
	}
	if statusRes.truncated {
		pag.truncated = true
	}

	var workRoot untrackedDiffSource = vp.root
	if vp.snapshot != nil {
		workRoot = vp.snapshot
	}
	counts := parsePorcelainV1Z(statusRes.stdout)
	sort.Strings(counts.untracked)
	for _, relPath := range counts.untracked {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Validate path containment and regular-file eligibility without opening or reading file contents.
		if !isEligibleUntrackedFile(workRoot, relPath) {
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
			workRoot,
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
	args = append(args, "--no-ext-diff", "--no-textconv", "--find-renames", "--unified=3", "--")
	if (entry.status == 'R' || entry.status == 'C') && entry.oldPath != "" && entry.oldPath != entry.path {
		args = append(args, entry.oldPath, entry.path)
	} else {
		args = append(args, entry.path)
	}

	res, err := i.runGit(ctx, vp, gitOutLimit, args...)
	if err != nil {
		var large *largeTrackedPatchError
		if !staged && entry.status == 'M' && errors.As(err, &large) && large.path == entry.path {
			return domain.DiffFile{
				ProjectName: projectName,
				Path:        entry.path,
				Status:      domain.DiffFileStatusModified,
				Binary:      large.binary,
				Truncated:   true,
			}, true, nil
		}
		return domain.DiffFile{}, false, wrapGitError(op, res, err)
	}

	files, _ := parseUnifiedDiff(projectName, staged, string(res.stdout), res.truncated, i.maxFilePatchBytes)
	if len(files) == 0 {
		return domain.DiffFile{}, false, nil
	}
	if len(files) == 1 {
		return files[0], true, nil
	}

	for _, f := range files {
		if f.Path == entry.path && (entry.oldPath == "" || f.OldPath == entry.oldPath) {
			return f, true, nil
		}
	}
	for _, f := range files {
		if f.Path == entry.path {
			return f, true, nil
		}
	}
	return files[0], true, nil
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

type untrackedDiffSource interface {
	Stat(name string) (os.FileInfo, error)
	Open(name string) (*os.File, error)
}

func isEligibleUntrackedFile(root untrackedDiffSource, relPath string) bool {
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
	root untrackedDiffSource,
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

func parseUnifiedDiff(
	projectName string,
	staged bool,
	raw string,
	rawTruncated bool,
	maxPatchBytes int,
) ([]domain.DiffFile, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}

	sections := splitDiffSections(raw)
	files := make([]domain.DiffFile, 0, len(sections))
	anyTruncated := false

	for idx, sec := range sections {
		df := parseSingleDiffSection(projectName, staged, sec)
		if idx == len(sections)-1 && rawTruncated {
			df.Truncated = true
		}
		if !df.Binary {
			var patchTrunc bool
			df.Patch, patchTrunc = truncatePatchString(df.Patch, maxPatchBytes)
			if patchTrunc {
				df.Truncated = true
			}
		}
		if df.Truncated {
			anyTruncated = true
		}
		files = append(files, df)
	}

	return files, anyTruncated
}

func splitDiffSections(raw string) []string {
	lines := strings.SplitAfter(raw, "\n")
	var (
		sections []string
		current  strings.Builder
	)
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			if current.Len() > 0 {
				sections = append(sections, current.String())
				current.Reset()
			}
		}
		if current.Len() > 0 || strings.HasPrefix(line, "diff --git ") {
			current.WriteString(line)
		}
	}
	if current.Len() > 0 {
		sections = append(sections, current.String())
	}
	return sections
}

func parseSingleDiffSection(projectName string, staged bool, sec string) domain.DiffFile {
	df := domain.DiffFile{
		ProjectName: projectName,
		Status:      domain.DiffFileStatusModified,
		Staged:      staged,
		Patch:       sec,
	}

	var (
		headerOld string
		headerNew string
		minusPath string
		plusPath  string
		inHunk    bool
	)

	lines := strings.Split(sec, "\n")
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			headerOld, headerNew = parseDiffGitHeaderPaths(line)
		case !inHunk && strings.HasPrefix(line, "new file mode "):
			df.Status = domain.DiffFileStatusAdded
		case !inHunk && strings.HasPrefix(line, "deleted file mode "):
			df.Status = domain.DiffFileStatusDeleted
		case !inHunk && strings.HasPrefix(line, "rename from "):
			df.Status = domain.DiffFileStatusRenamed
			df.OldPath = strings.TrimPrefix(line, "rename from ")
		case !inHunk && strings.HasPrefix(line, "rename to "):
			df.Status = domain.DiffFileStatusRenamed
			df.Path = strings.TrimPrefix(line, "rename to ")
		case !inHunk && strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ"):
			df.Binary = true
		case !inHunk && line == "GIT binary patch":
			df.Binary = true
		case !inHunk && strings.HasPrefix(line, "--- "):
			minusPath = trimDiffPrefix(strings.TrimPrefix(line, "--- "), "a/")
		case !inHunk && strings.HasPrefix(line, "+++ "):
			plusPath = trimDiffPrefix(strings.TrimPrefix(line, "+++ "), "b/")
		case strings.HasPrefix(line, "@@ "):
			inHunk = true
		case inHunk && strings.HasPrefix(line, "+"):
			df.Additions++
		case inHunk && strings.HasPrefix(line, "-"):
			df.Deletions++
		}
	}

	if df.Path == "" {
		switch {
		case plusPath != "" && plusPath != "/dev/null":
			df.Path = plusPath
		case minusPath != "" && minusPath != "/dev/null":
			df.Path = minusPath
		case headerNew != "":
			df.Path = headerNew
		default:
			df.Path = headerOld
		}
	}
	if df.Status == domain.DiffFileStatusRenamed && df.OldPath == "" {
		if minusPath != "" && minusPath != "/dev/null" {
			df.OldPath = minusPath
		} else {
			df.OldPath = headerOld
		}
	}

	if df.Binary {
		df.Patch = ""
	}
	return df
}

func parseDiffGitHeaderPaths(line string) (string, string) {
	rest := strings.TrimPrefix(line, "diff --git ")
	// Common case without rename: "a/<path> b/<path>"
	if strings.HasPrefix(rest, "a/") {
		withoutA := rest[2:]
		if idx := strings.Index(withoutA, " b/"); idx >= 0 {
			// Check if splitting in half matches identical paths (handles spaces in filenames).
			if len(rest)%2 == 1 {
				mid := len(rest) / 2
				if rest[mid] == ' ' && strings.HasPrefix(rest[mid+1:], "b/") {
					left := rest[2:mid]
					right := rest[mid+3:]
					if left == right {
						return left, right
					}
				}
			}
			return withoutA[:idx], withoutA[idx+3:]
		}
	}
	return "", ""
}

func trimDiffPrefix(raw, prefix string) string {
	// Git appends a trailing tab to filenames containing spaces in ---/+++ lines.
	clean := strings.TrimSuffix(raw, "\t")
	if clean == "/dev/null" {
		return "/dev/null"
	}
	return strings.TrimPrefix(clean, prefix)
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

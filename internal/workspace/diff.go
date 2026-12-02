package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// LocalDiff reads local git diffs (staged, unstaged, and untracked files) across
// attached projects or a single filtered project, with pagination and size limits.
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

	var (
		allFiles        []domain.DiffFile
		sourceTruncated bool
	)
	for _, p := range targets {
		if err := ctx.Err(); err != nil {
			return domain.WorkspaceDiff{}, err
		}
		files, truncated, projErr := i.collectProjectDiff(ctx, p)
		if projErr != nil {
			return domain.WorkspaceDiff{}, projErr
		}
		if truncated {
			sourceTruncated = true
		}
		allFiles = append(allFiles, files...)
	}

	return paginateDiffFiles(allFiles, offset, limit, i.maxDiffBytes, sourceTruncated), nil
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

func (i *Inspector) collectProjectDiff(ctx context.Context, p domain.ProjectRef) ([]domain.DiffFile, bool, error) {
	vp, err := verifyProjectDir(p)
	if err != nil {
		return nil, false, err
	}
	defer vp.close()

	if vp.kind == domain.ProjectKindDir {
		return nil, false, nil
	}

	var (
		collected []domain.DiffFile
		truncated bool
	)

	// 1. Staged changes (works for both normal repos, linked worktrees, and unborn repos).
	stagedRes, stagedErr := i.runGit(
		ctx, vp.canonicalPath, i.maxDiffBytes,
		"diff", "--cached", "--no-ext-diff", "--no-textconv", "--find-renames", "--unified=3",
	)
	if stagedErr != nil {
		return nil, false, fmt.Errorf("%s", formatGitError("git diff --cached", stagedRes, stagedErr))
	}
	stagedFiles, stagedTrunc := parseUnifiedDiff(p.Name, true, string(stagedRes.stdout), stagedRes.truncated, i.maxFilePatchBytes)
	collected = append(collected, stagedFiles...)
	truncated = truncated || stagedTrunc || stagedRes.truncated

	// 2. Unstaged changes.
	unstagedRes, unstagedErr := i.runGit(
		ctx, vp.canonicalPath, i.maxDiffBytes,
		"diff", "--no-ext-diff", "--no-textconv", "--find-renames", "--unified=3",
	)
	if unstagedErr != nil {
		return nil, false, fmt.Errorf("%s", formatGitError("git diff", unstagedRes, unstagedErr))
	}
	unstagedFiles, unstagedTrunc := parseUnifiedDiff(p.Name, false, string(unstagedRes.stdout), unstagedRes.truncated, i.maxFilePatchBytes)
	collected = append(collected, unstagedFiles...)
	truncated = truncated || unstagedTrunc || unstagedRes.truncated

	// 3. Untracked files discovered via porcelain v1 -z and read strictly via os.OpenRoot.
	statusRes, statusErr := i.runGit(
		ctx, vp.canonicalPath, i.maxDiffBytes,
		"status", "--porcelain=v1", "-z", "--untracked-files=all",
	)
	if statusErr != nil {
		return nil, false, fmt.Errorf("%s", formatGitError("git status", statusRes, statusErr))
	}
	counts := parsePorcelainV1Z(statusRes.stdout)
	sort.Strings(counts.untracked)
	for _, relPath := range counts.untracked {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		df, ok := buildUntrackedDiffFile(ctx, vp.root, p.Name, relPath, i.maxFilePatchBytes)
		if !ok {
			continue
		}
		if df.Truncated {
			truncated = true
		}
		collected = append(collected, df)
	}
	if statusRes.truncated {
		truncated = true
	}

	return collected, truncated, nil
}

func buildUntrackedDiffFile(
	ctx context.Context,
	root *os.Root,
	projectName, relPath string,
	maxPatchBytes int,
) (domain.DiffFile, bool) {
	if hasTraversalSegment(relPath) {
		return domain.DiffFile{}, false
	}

	f, err := root.Open(filepath.FromSlash(relPath))
	if err != nil {
		// Reject symlinks escaping the root or vanished files without failing the diff.
		return domain.DiffFile{}, false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return domain.DiffFile{}, false
	}

	data, fileTruncated, err := readBoundedWithContext(ctx, f, int64(maxPatchBytes))
	if err != nil {
		return domain.DiffFile{}, false
	}

	if isBinarySample(data, binarySniffLimit, fileTruncated) {
		return domain.DiffFile{
			ProjectName: projectName,
			Path:        relPath,
			Status:      domain.DiffFileStatusUntracked,
			Staged:      false,
			Binary:      true,
			Patch:       fmt.Sprintf("Binary file %s (untracked)\n", relPath),
		}, true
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
	}, true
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

func paginateDiffFiles(
	allFiles []domain.DiffFile,
	offset, limit, maxTotalBytes int,
	sourceTruncated bool,
) domain.WorkspaceDiff {
	if offset >= len(allFiles) {
		return domain.WorkspaceDiff{
			Files:     []domain.DiffFile{},
			Truncated: sourceTruncated,
		}
	}

	page := make([]domain.DiffFile, 0, min(limit, len(allFiles)-offset))
	totalBytes := 0
	pageTruncated := sourceTruncated

	for idx := offset; idx < len(allFiles) && len(page) < limit; idx++ {
		f := allFiles[idx]
		patchLen := len(f.Patch)

		if len(page) > 0 && maxTotalBytes > 0 && totalBytes+patchLen > maxTotalBytes {
			pageTruncated = true
			break
		}
		if len(page) == 0 && maxTotalBytes > 0 && patchLen > maxTotalBytes {
			f.Patch, _ = truncatePatchString(f.Patch, maxTotalBytes)
			f.Truncated = true
			pageTruncated = true
		}
		if f.Truncated {
			pageTruncated = true
		}
		page = append(page, f)
		totalBytes += len(f.Patch)
	}

	nextIdx := offset + len(page)
	nextCursor := ""
	if nextIdx < len(allFiles) {
		nextCursor = strconv.Itoa(nextIdx)
	}

	return domain.WorkspaceDiff{
		Files:      page,
		Truncated:  pageTruncated,
		NextCursor: nextCursor,
	}
}

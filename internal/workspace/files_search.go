package workspace

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	defaultFileSearchLimit = 30
	maxFileSearchLimit     = 100
	maxGitLsFilesBytes     = 4 << 20
	maxDirWalkEntries      = 4000
	maxDirWalkDepth        = 6
)

var skippedWalkDirs = map[string]struct{}{
	".git":          {},
	"node_modules":  {},
	".venv":         {},
	"venv":          {},
	"dist":          {},
	"build":         {},
	"target":        {},
	"__pycache__":   {},
	".cache":        {},
	".mypy_cache":   {},
	".pytest_cache": {},
	".next":         {},
	".svelte-kit":   {},
	"vendor":        {},
}

type scoredFileMatch struct {
	match         domain.ProjectFileMatch
	canonicalRoot string
	score         int
	depth         int
}

// SearchProjectFiles lists and ranks files inside the provided authorized project
// directories for composer `@` autocomplete. Git repositories use `git ls-files`
// (respecting .gitignore); plain directories use a bounded os.OpenRoot walk.
// Protected secret storage paths are always excluded.
func (i *Inspector) SearchProjectFiles(
	ctx context.Context,
	projects []domain.ProjectRef,
	query string,
	limit int,
) (domain.ProjectFileSearchResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.ProjectFileSearchResult{}, err
	}
	if limit <= 0 {
		limit = defaultFileSearchLimit
	}
	if limit > maxFileSearchLimit {
		limit = maxFileSearchLimit
	}

	trimmedQuery := strings.TrimSpace(query)
	lowerQuery := strings.ToLower(trimmedQuery)
	tokens := strings.Fields(lowerQuery)
	includeHidden := false
	for _, tok := range tokens {
		if strings.HasPrefix(tok, ".") || strings.Contains(tok, "/.") {
			includeHidden = true
			break
		}
	}

	secretDir, _ := i.SecretFilesDir()
	seenRoots := make(map[string]struct{}, len(projects))
	scored := make([]scoredFileMatch, 0, min(limit*2, 128))
	truncated := false

	for _, p := range projects {
		if err := ctx.Err(); err != nil {
			return domain.ProjectFileSearchResult{}, err
		}
		vp, err := verifyProjectDir(p)
		if err != nil {
			continue
		}
		if i.isProtectedSecretPath(vp.canonicalPath) {
			vp.close()
			continue
		}
		if _, dup := seenRoots[vp.canonicalPath]; dup {
			vp.close()
			continue
		}
		seenRoots[vp.canonicalPath] = struct{}{}

		var relPaths []string
		var projTruncated bool
		if vp.kind != domain.ProjectKindDir {
			relPaths, projTruncated, err = i.listGitProjectFiles(ctx, vp, secretDir)
		} else {
			relPaths, projTruncated, err = i.walkPlainProjectFiles(ctx, vp, secretDir, includeHidden)
		}
		canonicalRoot := vp.canonicalPath
		vp.close()
		if err != nil {
			if ctx.Err() != nil {
				return domain.ProjectFileSearchResult{}, ctx.Err()
			}
			continue
		}
		if projTruncated {
			truncated = true
		}

		projName := p.Name
		if projName == "" {
			projName = filepath.Base(canonicalRoot)
		}
		projLower := strings.ToLower(projName)

		for _, rel := range relPaths {
			score, ok := scoreProjectFilePath(projLower, rel, lowerQuery, tokens)
			if !ok {
				continue
			}
			scored = append(scored, scoredFileMatch{
				match: domain.ProjectFileMatch{
					ProjectName: projName,
					Path:        rel,
					FullPath:    filepath.Join(canonicalRoot, filepath.FromSlash(rel)),
				},
				canonicalRoot: canonicalRoot,
				score:         score,
				depth:         strings.Count(rel, "/"),
			})
		}
	}

	sort.Slice(scored, func(a, b int) bool {
		if scored[a].score != scored[b].score {
			return scored[a].score > scored[b].score
		}
		if scored[a].depth != scored[b].depth {
			return scored[a].depth < scored[b].depth
		}
		if len(scored[a].match.Path) != len(scored[b].match.Path) {
			return len(scored[a].match.Path) < len(scored[b].match.Path)
		}
		if scored[a].match.ProjectName != scored[b].match.ProjectName {
			return scored[a].match.ProjectName < scored[b].match.ProjectName
		}
		return scored[a].match.Path < scored[b].match.Path
	})

	// Run full symlink/inode protected-secret check and working-tree existence check
	// only on the top ranked candidates instead of across tens of thousands of files.
	files := make([]domain.ProjectFileMatch, 0, min(len(scored), limit))
	for _, item := range scored {
		if i.isProtectedRootRel(item.canonicalRoot, filepath.FromSlash(item.match.Path)) {
			continue
		}
		info, statErr := os.Stat(item.match.FullPath)
		if statErr != nil || info.IsDir() {
			continue
		}
		if len(files) >= limit {
			truncated = true
			break
		}
		files = append(files, item.match)
	}
	return domain.ProjectFileSearchResult{
		Files:     files,
		Truncated: truncated,
	}, nil
}

func (i *Inspector) listGitProjectFiles(ctx context.Context, vp *verifiedProject, secretDir string) ([]string, bool, error) {
	args := i.appendProtectedExcludePathspec(
		[]string{"ls-files", "--cached", "--others", "--exclude-standard", "-z"},
		vp.canonicalPath,
	)
	res, err := i.runGit(ctx, vp, maxGitLsFilesBytes, args...)
	if err != nil {
		return nil, false, err
	}
	raw := res.stdout
	if res.truncated {
		lastNul := bytes.LastIndexByte(raw, 0)
		if lastNul < 0 {
			return nil, true, nil
		}
		raw = raw[:lastNul+1]
	}

	parts := bytes.Split(raw, []byte{0})
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		rel := string(part)
		if hasTraversalSegment(rel) || strings.HasPrefix(rel, "/") || !utf8.ValidString(rel) {
			continue
		}
		if secretDir != "" && isSameOrSubpath(filepath.Join(vp.canonicalPath, filepath.FromSlash(rel)), secretDir) {
			continue
		}
		if _, dup := seen[rel]; dup {
			continue
		}
		seen[rel] = struct{}{}
		out = append(out, rel)
	}
	return out, res.truncated, nil
}

func (i *Inspector) walkPlainProjectFiles(
	ctx context.Context,
	vp *verifiedProject,
	secretDir string,
	includeHidden bool,
) ([]string, bool, error) {
	type queueItem struct {
		rel   string
		depth int
	}
	queue := []queueItem{{rel: ".", depth: 0}}
	out := make([]string, 0, 128)
	visited := 0
	truncated := false

	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		cur := queue[0]
		queue = queue[1:]

		f, err := vp.root.Open(cur.rel)
		if err != nil {
			continue
		}
		entries, readErr := f.ReadDir(maxDirWalkEntries - visited + 1)
		_ = f.Close()
		if readErr != nil && len(entries) == 0 {
			continue
		}

		for _, entry := range entries {
			visited++
			if visited > maxDirWalkEntries {
				truncated = true
				return out, truncated, nil
			}
			name := entry.Name()
			if name == "" || name == "." || name == ".." {
				continue
			}
			if !includeHidden && strings.HasPrefix(name, ".") {
				continue
			}

			childRel := name
			if cur.rel != "." {
				childRel = cur.rel + "/" + name
			}
			if secretDir != "" && isSameOrSubpath(filepath.Join(vp.canonicalPath, filepath.FromSlash(childRel)), secretDir) {
				continue
			}

			typ := entry.Type()
			if typ&os.ModeSymlink != 0 {
				continue
			}
			if entry.IsDir() {
				if _, skip := skippedWalkDirs[name]; skip {
					continue
				}
				if cur.depth+1 <= maxDirWalkDepth {
					queue = append(queue, queueItem{rel: childRel, depth: cur.depth + 1})
				} else {
					truncated = true
				}
				continue
			}
			if typ.IsRegular() {
				out = append(out, childRel)
			}
		}
	}
	return out, truncated, nil
}

func scoreProjectFilePath(projLower, rel, lowerQuery string, tokens []string) (int, bool) {
	if len(tokens) == 0 {
		depth := strings.Count(rel, "/")
		return 100 - depth*5, true
	}
	relLower := strings.ToLower(rel)
	baseLower := relLower
	if idx := strings.LastIndexByte(relLower, '/'); idx >= 0 {
		baseLower = relLower[idx+1:]
	}
	combined := projLower + "/" + relLower

	totalScore := 0
	for _, tok := range tokens {
		switch {
		case baseLower == tok:
			totalScore += 1000
		case strings.HasPrefix(baseLower, tok):
			totalScore += 700
		case strings.Contains(baseLower, tok):
			totalScore += 500
		case strings.Contains("/"+relLower, "/"+tok):
			totalScore += 320
		case strings.Contains(combined, tok):
			totalScore += 180
		case len(tokens) == 1 && isSubsequence(tok, baseLower):
			totalScore += 120
		case len(tokens) == 1 && isSubsequence(tok, relLower):
			totalScore += 60
		default:
			return 0, false
		}
	}

	if lowerQuery != "" && baseLower == lowerQuery {
		totalScore += 400
	} else if lowerQuery != "" && strings.HasPrefix(baseLower, lowerQuery) {
		totalScore += 200
	}

	depth := strings.Count(rel, "/")
	totalScore -= depth * 3
	totalScore -= len(rel) / 10
	return totalScore, true
}

func isSubsequence(needle, haystack string) bool {
	if needle == "" {
		return true
	}
	ni := 0
	for hi := 0; hi < len(haystack) && ni < len(needle); hi++ {
		if haystack[hi] == needle[ni] {
			ni++
		}
	}
	return ni == len(needle)
}

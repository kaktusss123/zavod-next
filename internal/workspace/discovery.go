package workspace

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxRecentCatalogEntries   = 50
	maxDiscoveredTotal        = 100
	maxEntriesScannedPerRoot  = 200
	maxDirectoryListingResult = 250
	maxQuickDiscoveryRoots    = 6
)

var standardDevRootNames = []string{
	"repos",
	"projects",
	"Projects",
	"work",
	"code",
	"src",
	"dev",
	"workspace",
}

var _ domain.ProjectDiscoverer = (*Inspector)(nil)

// BuildProjectCatalog enriches persisted recent projects with live stat/kind info,
// performs a bounded depth-1 scan of recent parent directories and standard dev roots,
// and returns quick-jump roots for filesystem browsing.
func (i *Inspector) BuildProjectCatalog(ctx context.Context, recent []domain.RecentProjectRecord) (domain.ProjectCatalog, error) {
	if err := ctx.Err(); err != nil {
		return domain.ProjectCatalog{}, err
	}

	homeDir := i.resolveHomeDir()
	catalog := domain.ProjectCatalog{
		HomeDir:    homeDir,
		Recent:     []domain.ProjectCatalogEntry{},
		Discovered: []domain.ProjectCatalogEntry{},
		Roots:      []domain.DirectoryRoot{},
	}

	seenPaths := make(map[string]struct{}, len(recent)+maxDiscoveredTotal)
	seenPathInfos := make([]os.FileInfo, 0, len(recent)+maxDiscoveredTotal)
	hasSeenPath := func(path string, info os.FileInfo) bool {
		if _, dup := seenPaths[path]; dup {
			return true
		}
		if info != nil {
			for _, prev := range seenPathInfos {
				if os.SameFile(prev, info) {
					return true
				}
			}
		}
		return false
	}
	markSeenPath := func(path string, info os.FileInfo) {
		seenPaths[path] = struct{}{}
		if info != nil {
			seenPathInfos = append(seenPathInfos, info)
		}
	}

	candidateRoots := make([]string, 0, len(standardDevRootNames)+8)
	seenRoots := make(map[string]struct{}, len(standardDevRootNames)+8)
	seenRootInfos := make([]os.FileInfo, 0, len(standardDevRootNames)+8)
	var homeDirInfo os.FileInfo
	if homeDir != "" {
		homeDirInfo, _ = os.Stat(homeDir)
	}

	addCandidateRoot := func(dir string) {
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		if clean == "/" || clean == "/tmp" || clean == "/private/tmp" || (homeDir != "" && clean == homeDir) {
			return
		}
		resolved, info, ok := i.canonicalExistingDirInfo(clean)
		if !ok || resolved == "/" || resolved == "/tmp" || resolved == "/private/tmp" || (homeDir != "" && resolved == homeDir) {
			return
		}
		if homeDirInfo != nil && os.SameFile(homeDirInfo, info) {
			return
		}
		if i.isProtectedSecretPath(resolved) {
			return
		}
		if _, exists := seenRoots[resolved]; exists {
			return
		}
		for _, prev := range seenRootInfos {
			if os.SameFile(prev, info) {
				return
			}
		}
		seenRoots[resolved] = struct{}{}
		seenRootInfos = append(seenRootInfos, info)
		candidateRoots = append(candidateRoots, resolved)
	}

	// 0. User-configured project roots take precedence in discovery and quick roots.
	configuredRoots, _ := i.projectSettings()
	for _, rawRoot := range configuredRoots {
		trimmed := strings.TrimSpace(rawRoot)
		if trimmed == "" {
			continue
		}
		normalized, err := normalizeBrowsePath(trimmed, homeDir)
		if err != nil {
			continue
		}
		addCandidateRoot(normalized)
	}

	// 1. Recent entries (already ordered by recency from Store).
	for _, rec := range recent {
		if err := ctx.Err(); err != nil {
			return domain.ProjectCatalog{}, err
		}
		if len(catalog.Recent) >= maxRecentCatalogEntries {
			break
		}
		if strings.TrimSpace(rec.CanonicalPath) == "" {
			continue
		}
		clean := filepath.Clean(rec.CanonicalPath)
		if !filepath.IsAbs(clean) {
			continue
		}
		if i.isProtectedSecretPath(clean) || i.isSessionWorktreePath(clean) {
			continue
		}

		exists := false
		kind := rec.Kind
		if kind == "" {
			kind = domain.ProjectKindDir
		}
		var info os.FileInfo
		if st, err := os.Stat(clean); err == nil && st.IsDir() {
			exists = true
			info = st
			kind = classifyDirKind(clean)
			addCandidateRoot(filepath.Dir(clean))
		}
		if hasSeenPath(clean, info) {
			continue
		}
		markSeenPath(clean, info)

		entry := domain.ProjectCatalogEntry{
			Path:   clean,
			Name:   displayBaseName(clean),
			Kind:   kind,
			Exists: exists,
		}
		if !rec.LastUsedAt.IsZero() {
			ts := rec.LastUsedAt.UTC()
			entry.LastUsedAt = &ts
		}
		catalog.Recent = append(catalog.Recent, entry)
	}

	// 2. Standard developer roots directly under homeDir, matched against actual on-disk
	// entries so case-insensitive filesystems preserve real casing and avoid duplicate roots.
	if homeDir != "" {
		if entries, err := os.ReadDir(homeDir); err == nil {
			byName := make(map[string]string, len(entries))
			for _, de := range entries {
				name := de.Name()
				if name == "" || strings.HasPrefix(name, ".") {
					continue
				}
				byName[name] = name
			}
			for _, wanted := range standardDevRootNames {
				if actual, ok := byName[wanted]; ok {
					addCandidateRoot(filepath.Join(homeDir, actual))
				}
			}
		}
	}

	// 3. Depth-1 scan of candidate parent/dev roots (all non-hidden subdirs).
	for _, rootDir := range candidateRoots {
		if err := ctx.Err(); err != nil {
			return domain.ProjectCatalog{}, err
		}
		if len(catalog.Discovered) >= maxDiscoveredTotal {
			break
		}
		i.scanDiscoveryRoot(ctx, rootDir, false, hasSeenPath, markSeenPath, &catalog.Discovered)
	}

	// 4. Direct children of homeDir: only git repos and worktrees to avoid Library/Desktop clutter.
	if homeDir != "" && len(catalog.Discovered) < maxDiscoveredTotal {
		i.scanDiscoveryRoot(ctx, homeDir, true, hasSeenPath, markSeenPath, &catalog.Discovered)
	}

	sort.Slice(catalog.Discovered, func(a, b int) bool {
		aGit := catalog.Discovered[a].Kind == domain.ProjectKindRepo || catalog.Discovered[a].Kind == domain.ProjectKindWorktree
		bGit := catalog.Discovered[b].Kind == domain.ProjectKindRepo || catalog.Discovered[b].Kind == domain.ProjectKindWorktree
		if aGit != bGit {
			return aGit
		}
		la := strings.ToLower(catalog.Discovered[a].Name)
		lb := strings.ToLower(catalog.Discovered[b].Name)
		if la != lb {
			return la < lb
		}
		if catalog.Discovered[a].Name != catalog.Discovered[b].Name {
			return catalog.Discovered[a].Name < catalog.Discovered[b].Name
		}
		return catalog.Discovered[a].Path < catalog.Discovered[b].Path
	})

	// 5. Quick-jump roots for FS browser: ~, up to 6 parent/dev roots, and /.
	addedQuickRoots := make(map[string]struct{}, maxQuickDiscoveryRoots+2)
	addQuickRoot := func(path, label string) {
		if path == "" {
			return
		}
		if _, ok := addedQuickRoots[path]; ok {
			return
		}
		addedQuickRoots[path] = struct{}{}
		catalog.Roots = append(catalog.Roots, domain.DirectoryRoot{
			Path:  path,
			Label: label,
		})
	}
	if homeDir != "" {
		addQuickRoot(homeDir, "~")
	}
	devCount := 0
	for _, rootDir := range candidateRoots {
		if devCount >= maxQuickDiscoveryRoots {
			break
		}
		addQuickRoot(rootDir, formatRootLabel(rootDir, homeDir))
		devCount++
	}
	addQuickRoot("/", "/")

	return catalog, nil
}

// ListDirectories returns a strictly read-only, bounded depth-1 directory listing for rawPath.
func (i *Inspector) ListDirectories(ctx context.Context, rawPath string, includeHidden bool) (domain.DirectoryListing, error) {
	if err := ctx.Err(); err != nil {
		return domain.DirectoryListing{}, err
	}

	homeDir := i.resolveHomeDir()
	target, err := normalizeBrowsePath(rawPath, homeDir)
	if err != nil {
		return domain.DirectoryListing{}, err
	}

	if i.isProtectedSecretPath(target) {
		return domain.DirectoryListing{}, fmt.Errorf("%w: secret storage directory cannot be browsed", domain.ErrForbidden)
	}

	canonical, err := filepath.EvalSymlinks(target)
	if err != nil {
		return domain.DirectoryListing{}, mapRootError(err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return domain.DirectoryListing{}, fmt.Errorf("resolve directory path: %w", err)
	}
	canonical = filepath.Clean(canonical)

	if i.isProtectedSecretPath(canonical) {
		return domain.DirectoryListing{}, fmt.Errorf("%w: secret storage directory cannot be browsed", domain.ErrForbidden)
	}

	info, err := os.Stat(canonical)
	if err != nil {
		return domain.DirectoryListing{}, mapRootError(err)
	}
	if !info.IsDir() {
		return domain.DirectoryListing{}, fmt.Errorf("%w: path is not a directory", domain.ErrBadRequest)
	}

	dirEntries, err := os.ReadDir(canonical)
	if err != nil {
		return domain.DirectoryListing{}, mapRootError(err)
	}

	dirs := make([]domain.DirectoryEntry, 0, min(len(dirEntries), maxDirectoryListingResult))
	for _, de := range dirEntries {
		if err := ctx.Err(); err != nil {
			return domain.DirectoryListing{}, err
		}
		name := de.Name()
		if name == "" || name == "." || name == ".." {
			continue
		}
		hidden := strings.HasPrefix(name, ".")
		if hidden && !includeHidden {
			continue
		}

		childRaw := filepath.Join(canonical, name)
		childCanonical, ok := i.resolveChildDir(de, childRaw)
		if !ok {
			continue
		}
		if i.isProtectedSecretPath(childCanonical) {
			continue
		}

		dirs = append(dirs, domain.DirectoryEntry{
			Path:   childCanonical,
			Name:   name,
			Kind:   classifyDirKind(childCanonical),
			Hidden: hidden,
		})
	}

	sort.Slice(dirs, func(a, b int) bool {
		if dirs[a].Hidden != dirs[b].Hidden {
			return !dirs[a].Hidden
		}
		la := strings.ToLower(dirs[a].Name)
		lb := strings.ToLower(dirs[b].Name)
		if la != lb {
			return la < lb
		}
		return dirs[a].Name < dirs[b].Name
	})

	truncated := false
	if len(dirs) > maxDirectoryListingResult {
		dirs = dirs[:maxDirectoryListingResult]
		truncated = true
	}

	parentPath := ""
	if canonical != "/" {
		parentPath = filepath.Dir(canonical)
	}

	return domain.DirectoryListing{
		CurrentPath: canonical,
		ParentPath:  parentPath,
		HomeDir:     homeDir,
		CurrentKind: classifyDirKind(canonical),
		Entries:     dirs,
		Truncated:   truncated,
	}, nil
}

func (i *Inspector) scanDiscoveryRoot(
	ctx context.Context,
	rootDir string,
	gitOnly bool,
	hasSeen func(string, os.FileInfo) bool,
	markSeen func(string, os.FileInfo),
	out *[]domain.ProjectCatalogEntry,
) {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return
	}
	inspected := 0
	for _, de := range entries {
		if ctx.Err() != nil || len(*out) >= maxDiscoveredTotal || inspected >= maxEntriesScannedPerRoot {
			return
		}
		name := de.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		inspected++

		childCanonical, ok := i.resolveChildDir(de, filepath.Join(rootDir, name))
		if !ok {
			continue
		}
		if i.isProtectedSecretPath(childCanonical) {
			continue
		}
		childInfo, _ := os.Stat(childCanonical)
		if hasSeen(childCanonical, childInfo) {
			continue
		}

		kind := classifyDirKind(childCanonical)
		if gitOnly && kind != domain.ProjectKindRepo && kind != domain.ProjectKindWorktree {
			continue
		}

		markSeen(childCanonical, childInfo)
		*out = append(*out, domain.ProjectCatalogEntry{
			Path:   childCanonical,
			Name:   displayBaseName(childCanonical),
			Kind:   kind,
			Exists: true,
		})
	}
}

func (i *Inspector) resolveChildDir(de os.DirEntry, childRaw string) (string, bool) {
	if de.IsDir() {
		resolved, err := filepath.EvalSymlinks(childRaw)
		if err != nil {
			return "", false
		}
		return filepath.Clean(resolved), true
	}
	if de.Type()&os.ModeSymlink == 0 {
		return "", false
	}
	info, err := os.Stat(childRaw)
	if err != nil || !info.IsDir() {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(childRaw)
	if err != nil {
		return "", false
	}
	return filepath.Clean(resolved), true
}

func (i *Inspector) resolveHomeDir() string {
	raw := strings.TrimSpace(i.homeDir)
	if raw == "" {
		var err error
		raw, err = os.UserHomeDir()
		if err != nil {
			return ""
		}
	}
	resolved, ok := i.canonicalExistingDir(raw)
	if !ok {
		return ""
	}
	return resolved
}

func (i *Inspector) canonicalExistingDir(raw string) (string, bool) {
	resolved, _, ok := i.canonicalExistingDirInfo(raw)
	return resolved, ok
}

func (i *Inspector) canonicalExistingDirInfo(raw string) (string, os.FileInfo, bool) {
	if strings.TrimSpace(raw) == "" {
		return "", nil, false
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", nil, false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", nil, false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", nil, false
	}
	return filepath.Clean(resolved), info, true
}

// classifyDirKind inspects .git without following symlinks or spawning subprocesses.
func classifyDirKind(dirPath string) domain.ProjectKind {
	dotGit := filepath.Join(dirPath, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return domain.ProjectKindDir
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return domain.ProjectKindDir
	}
	if info.IsDir() {
		return domain.ProjectKindRepo
	}
	if !info.Mode().IsRegular() {
		return domain.ProjectKindDir
	}
	f, err := os.Open(dotGit)
	if err != nil {
		return domain.ProjectKindDir
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxGitFileBytes))
	if err != nil {
		return domain.ProjectKindDir
	}
	if _, ok := parseGitDirPointer(string(data), dirPath); ok {
		return domain.ProjectKindWorktree
	}
	return domain.ProjectKindDir
}

func normalizeBrowsePath(rawPath, homeDir string) (string, error) {
	if rawPath == "" {
		if homeDir != "" {
			return homeDir, nil
		}
		return "/", nil
	}
	for _, r := range rawPath {
		if r <= 0x1f || r == 0x7f {
			return "", fmt.Errorf("%w: directory path contains control characters", domain.ErrBadRequest)
		}
	}
	if strings.ContainsRune(rawPath, '\\') {
		return "", fmt.Errorf("%w: backslash is not supported in directory path", domain.ErrBadRequest)
	}

	expanded := rawPath
	if rawPath == "~" {
		if homeDir == "" {
			return "", fmt.Errorf("%w: home directory is unavailable", domain.ErrBadRequest)
		}
		expanded = homeDir
	} else if strings.HasPrefix(rawPath, "~/") {
		if homeDir == "" {
			return "", fmt.Errorf("%w: home directory is unavailable", domain.ErrBadRequest)
		}
		expanded = homeDir + rawPath[1:]
	}

	if !strings.HasPrefix(expanded, "/") {
		return "", fmt.Errorf("%w: directory path must be absolute or start with ~", domain.ErrBadRequest)
	}

	// Accept trailing slash(es) on directories, but reject internal // or . / .. segments.
	trimmed := expanded
	for len(trimmed) > 1 && strings.HasSuffix(trimmed, "/") {
		trimmed = trimmed[:len(trimmed)-1]
	}
	if strings.Contains(trimmed, "//") {
		return "", fmt.Errorf("%w: directory path must not contain repeated slashes", domain.ErrBadRequest)
	}
	if trimmed != "/" {
		for _, seg := range strings.Split(trimmed[1:], "/") {
			if seg == "." || seg == ".." {
				return "", fmt.Errorf("%w: directory path must not contain dot segments", domain.ErrBadRequest)
			}
		}
	}

	return trimmed, nil
}

func (i *Inspector) isSessionWorktreePath(candidatePath string) bool {
	if strings.TrimSpace(i.dataDir) == "" || strings.TrimSpace(candidatePath) == "" {
		return false
	}
	absDataDir, err := filepath.Abs(i.dataDir)
	if err != nil {
		return false
	}
	sessionsBase := resolveCanonicalPrefix(filepath.Join(absDataDir, sessionsSubdir))
	resolvedCandidate := resolveCanonicalPrefix(candidatePath)
	rel, err := filepath.Rel(sessionsBase, resolvedCandidate)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	return len(parts) >= 3 && parts[1] == "worktrees"
}

func displayBaseName(cleanPath string) string {
	if cleanPath == "/" {
		return "/"
	}
	base := filepath.Base(cleanPath)
	if base == "" || base == "." {
		return cleanPath
	}
	return base
}

func formatRootLabel(dirPath, homeDir string) string {
	if homeDir != "" {
		if dirPath == homeDir {
			return "~"
		}
		if strings.HasPrefix(dirPath, homeDir+"/") {
			return "~" + dirPath[len(homeDir):]
		}
	}
	return dirPath
}

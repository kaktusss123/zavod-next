package workspace

import (
	"path/filepath"
	"slices"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxBranchHistoryCacheEntries = 64
	maxRangeDiffCacheEntries     = 16
	maxRangeDiffCacheTotalBytes  = 16 << 20
)

type branchHistoryCacheKey struct {
	commonGitDir string
	headSHA      string
	baseRef      string
	baseSHA      string
}

type cachedBranchHistory struct {
	mergeBaseSHA string
	aheadCount   int
	commits      []domain.DiffCommit
}

type branchHistoryCache struct {
	mu      sync.Mutex
	entries map[branchHistoryCacheKey]cachedBranchHistory
	order   []branchHistoryCacheKey
}

func newBranchHistoryCache() *branchHistoryCache {
	return &branchHistoryCache{
		entries: make(map[branchHistoryCacheKey]cachedBranchHistory, 16),
		order:   make([]branchHistoryCacheKey, 0, 16),
	}
}

func (c *branchHistoryCache) get(key branchHistoryCacheKey) (cachedBranchHistory, bool) {
	if c == nil || key.commonGitDir == "" || key.headSHA == "" || key.baseSHA == "" {
		return cachedBranchHistory{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	val, ok := c.entries[key]
	if !ok {
		return cachedBranchHistory{}, false
	}
	val.commits = slices.Clone(val.commits)
	return val, true
}

func (c *branchHistoryCache) set(key branchHistoryCacheKey, val cachedBranchHistory) {
	if c == nil || key.commonGitDir == "" || key.headSHA == "" || key.baseSHA == "" {
		return
	}
	stored := val
	stored.commits = slices.Clone(val.commits)

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; !exists {
		c.order = append(c.order, key)
	}
	c.entries[key] = stored
	for len(c.entries) > maxBranchHistoryCacheEntries && len(c.order) > 0 {
		oldest := c.order[0]
		copy(c.order, c.order[1:])
		c.order[len(c.order)-1] = branchHistoryCacheKey{}
		c.order = c.order[:len(c.order)-1]
		delete(c.entries, oldest)
	}
}

type rangeDiffCacheKey struct {
	commonGitDir      string
	projectName       string
	protectedRel      string
	leftTree          string
	rightTree         string
	leftRef           string
	rightRef          string
	offset            int
	limit             int
	maxDiffBytes      int
	maxFilePatchBytes int
}

type cachedRangeDiffPage struct {
	files     []domain.DiffFile
	pageBytes int
	seenIndex int
	hasMore   bool
	truncated bool
	pageFull  bool
}

type rangeDiffCacheEntry struct {
	key   rangeDiffCacheKey
	val   cachedRangeDiffPage
	bytes int
}

type rangeDiffCache struct {
	mu         sync.Mutex
	entries    []rangeDiffCacheEntry
	totalBytes int
}

func newRangeDiffCache() *rangeDiffCache {
	return &rangeDiffCache{
		entries: make([]rangeDiffCacheEntry, 0, maxRangeDiffCacheEntries),
	}
}

func (c *rangeDiffCache) get(key rangeDiffCacheKey) (cachedRangeDiffPage, bool) {
	if c == nil || key.commonGitDir == "" || key.leftTree == "" || key.rightTree == "" {
		return cachedRangeDiffPage{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for idx := range c.entries {
		if c.entries[idx].key == key {
			entry := c.entries[idx]
			if idx < len(c.entries)-1 {
				copy(c.entries[idx:], c.entries[idx+1:])
				c.entries[len(c.entries)-1] = entry
			}
			out := entry.val
			out.files = slices.Clone(out.files)
			return out, true
		}
	}
	return cachedRangeDiffPage{}, false
}

func (c *rangeDiffCache) set(key rangeDiffCacheKey, val cachedRangeDiffPage) {
	if c == nil || key.commonGitDir == "" || key.leftTree == "" || key.rightTree == "" {
		return
	}
	entryBytes := val.pageBytes
	for _, f := range val.files {
		entryBytes += len(f.Path) + len(f.OldPath) + 128
	}
	if entryBytes > maxRangeDiffCacheTotalBytes {
		return
	}

	stored := val
	stored.files = slices.Clone(val.files)

	c.mu.Lock()
	defer c.mu.Unlock()
	for idx := range c.entries {
		if c.entries[idx].key == key {
			c.totalBytes -= c.entries[idx].bytes
			c.entries = append(c.entries[:idx], c.entries[idx+1:]...)
			break
		}
	}
	c.entries = append(c.entries, rangeDiffCacheEntry{
		key:   key,
		val:   stored,
		bytes: entryBytes,
	})
	c.totalBytes += entryBytes
	for len(c.entries) > 1 && (len(c.entries) > maxRangeDiffCacheEntries || c.totalBytes > maxRangeDiffCacheTotalBytes) {
		c.totalBytes -= c.entries[0].bytes
		copy(c.entries, c.entries[1:])
		c.entries[len(c.entries)-1] = rangeDiffCacheEntry{}
		c.entries = c.entries[:len(c.entries)-1]
	}
}

func commonGitDirPath(vp *verifiedProject) string {
	if vp == nil {
		return ""
	}
	if vp.commonDirFile != nil {
		return filepath.Clean(vp.commonDirFile.Name())
	}
	return vp.gitDirPath
}

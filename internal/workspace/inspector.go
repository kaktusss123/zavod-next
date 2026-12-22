package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	// DefaultMaxUploadBytes is the default maximum attachment upload size.
	DefaultMaxUploadBytes = domain.DefaultMaxUploadBytes
	// DefaultMaxFileReadBytes is the default maximum bytes returned by ReadAuthorizedFile (2 MiB).
	DefaultMaxFileReadBytes int64 = 2 << 20
	// DefaultMaxDiffBytes is the default maximum git output / response diff byte budget (4 MiB).
	DefaultMaxDiffBytes = 4 << 20
	// DefaultMaxFilePatchBytes is the default maximum patch size per file in LocalDiff (256 KiB).
	DefaultMaxFilePatchBytes = 256 << 10
	// DefaultDiffLimit is the default page size for LocalDiff.
	DefaultDiffLimit = 50
	// MaxDiffLimit is the upper bound for LocalDiff page size.
	MaxDiffLimit = 200
	// DefaultGitTimeout is the default timeout for each read-only git subprocess.
	DefaultGitTimeout = 5 * time.Second

	binarySniffLimit   = 8 << 10
	maxGitStderrBytes  = 64 << 10
	maxMetaReadBytes   = 64 << 10
	maxGitFileBytes    = 4 << 10
	uploadCopyBufBytes = 32 << 10
)

var _ domain.WorkspaceInspector = (*Inspector)(nil)

// Option configures an Inspector instance.
type Option func(*Inspector)

// WithMaxUploadBytes overrides the maximum upload size in bytes.
func WithMaxUploadBytes(limit int64) Option {
	return func(i *Inspector) {
		if limit > 0 {
			i.maxUploadBytes = limit
		}
	}
}

// WithMaxDiffBytes overrides the git output and response diff byte budget.
func WithMaxDiffBytes(limit int) Option {
	return func(i *Inspector) {
		if limit > 0 {
			i.maxDiffBytes = limit
		}
	}
}

// WithMaxFilePatchBytes overrides the per-file patch size cap in LocalDiff.
func WithMaxFilePatchBytes(limit int) Option {
	return func(i *Inspector) {
		if limit > 0 {
			i.maxFilePatchBytes = limit
		}
	}
}

// WithGitBin overrides the git executable path (primarily for testing).
func WithGitBin(bin string) Option {
	return func(i *Inspector) {
		if strings.TrimSpace(bin) != "" {
			i.gitBin = bin
		}
	}
}

// WithClock overrides the clock used for timestamps (primarily for testing).
func WithClock(clock func() time.Time) Option {
	return func(i *Inspector) {
		if clock != nil {
			i.clock = clock
		}
	}
}

// WithHomeDir overrides the user home directory used for project discovery and `~` expansion.
func WithHomeDir(dir string) Option {
	return func(i *Inspector) {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			i.homeDir = trimmed
		}
	}
}

// WithCloneTimeouts overrides the stall and hard timeouts for async clone jobs (primarily for testing).
func WithCloneTimeouts(stallTimeout, hardTimeout time.Duration) Option {
	return func(i *Inspector) {
		if stallTimeout > 0 {
			i.cloneStallTimeout = stallTimeout
		}
		if hardTimeout > 0 {
			i.cloneHardTimeout = hardTimeout
		}
	}
}

// WithCloneRetention overrides how long completed or failed clone jobs remain visible (primarily for testing).
func WithCloneRetention(ttl time.Duration) Option {
	return func(i *Inspector) {
		if ttl > 0 {
			i.cloneRetentionTTL = ttl
		}
	}
}

// Inspector implements domain.WorkspaceInspector with os.OpenRoot containment
// and strictly read-only git inspection.
type Inspector struct {
	dataDir                string
	secretFilesDir         string
	homeDir                string
	maxUploadBytes         int64
	maxFileReadBytes       int64
	maxDiffBytes           int
	maxFilePatchBytes      int
	gitTimeout             time.Duration
	gitBin                 string
	clock                  func() time.Time
	cloneStallTimeout      time.Duration
	cloneHardTimeout       time.Duration
	cloneRetentionTTL      time.Duration
	cloneMu                sync.Mutex
	inFlightClones         map[string]struct{}
	cloneJobs              *cloneJobManager
	settingsMu             sync.RWMutex
	configuredProjectRoots []string
	configuredCloneDir     string
	preparingProjects      sync.Map
	branchHistCache        *branchHistoryCache
	rangeDiffCache         *rangeDiffCache
}

// New creates a WorkspaceInspector rooted at dataDir.
func New(dataDir string, opts ...Option) *Inspector {
	ins := &Inspector{
		dataDir:           strings.TrimSpace(dataDir),
		maxUploadBytes:    0,
		maxFileReadBytes:  DefaultMaxFileReadBytes,
		maxDiffBytes:      DefaultMaxDiffBytes,
		maxFilePatchBytes: DefaultMaxFilePatchBytes,
		gitTimeout:        DefaultGitTimeout,
		gitBin:            "git",
		clock:             func() time.Time { return time.Now().UTC() },
		cloneStallTimeout: defaultCloneStallTimeout,
		cloneHardTimeout:  defaultCloneHardTimeout,
		cloneRetentionTTL: defaultCloneJobRetentionTTL,
		branchHistCache:   newBranchHistoryCache(),
		rangeDiffCache:    newRangeDiffCache(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(ins)
		}
	}
	ins.cloneJobs = newCloneJobManager(ins)
	return ins
}

// SetProjectSettings updates configured project discovery roots and default
// clone target directory at runtime.
func (i *Inspector) SetProjectSettings(roots []string, cloneTargetDir string) {
	if i == nil {
		return
	}
	i.settingsMu.Lock()
	i.configuredProjectRoots = slices.Clone(roots)
	i.configuredCloneDir = strings.TrimSpace(cloneTargetDir)
	i.settingsMu.Unlock()
}

func (i *Inspector) projectSettings() ([]string, string) {
	if i == nil {
		return nil, ""
	}
	i.settingsMu.RLock()
	roots := slices.Clone(i.configuredProjectRoots)
	cloneDir := i.configuredCloneDir
	i.settingsMu.RUnlock()
	return roots, cloneDir
}

// Close cancels active background clone jobs and closes clone job subscriptions.
func (i *Inspector) Close() error {
	if i == nil {
		return nil
	}
	i.cloneMu.Lock()
	mgr := i.cloneJobs
	i.cloneMu.Unlock()
	if mgr != nil {
		mgr.close()
	}
	return nil
}

// mapRootError maps os.Root and filesystem errors to canonical domain errors.
// Any root escape, symlink breakout, or permission denial maps to domain.ErrForbidden.
func mapRootError(err error) error {
	if err == nil {
		return nil
	}
	if isRootEscapeOrForbidden(err) {
		return fmt.Errorf("%w: %w", domain.ErrForbidden, err)
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return fmt.Errorf("%w: %w", domain.ErrNotFound, err)
	}
	return err
}

func openVerifiedRoot(dir string) (*os.Root, error) {
	root, _, err := openVerifiedRootWithInfo(dir)
	return root, err
}

func openVerifiedRootWithInfo(dir string) (*os.Root, os.FileInfo, error) {
	root, info, err := openVerifiedRootWithRawError(dir)
	return root, info, mapRootError(err)
}

func openVerifiedRootWithRawError(dir string) (*os.Root, os.FileInfo, error) {
	if strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) {
		return nil, nil, fmt.Errorf("%w: root path must be absolute", domain.ErrForbidden)
	}
	cleanDir := filepath.Clean(dir)

	lstatInfo, err := os.Lstat(cleanDir)
	if err != nil {
		return nil, nil, err
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		return nil, nil, fmt.Errorf("%w: root directory must not be a symlink", domain.ErrForbidden)
	}
	if !lstatInfo.IsDir() {
		return nil, nil, fmt.Errorf("%w: root path is not a directory", domain.ErrBadRequest)
	}

	evalPath, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		return nil, nil, err
	}
	if filepath.Clean(evalPath) != cleanDir {
		return nil, nil, fmt.Errorf("%w: root directory symlink mismatch", domain.ErrForbidden)
	}

	root, err := os.OpenRoot(cleanDir)
	if err != nil {
		return nil, nil, err
	}

	rootDotInfo, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		return nil, nil, err
	}
	if !os.SameFile(lstatInfo, rootDotInfo) {
		_ = root.Close()
		return nil, nil, fmt.Errorf("%w: root directory identity changed", domain.ErrForbidden)
	}
	if err := checkOpenRootPath(root, cleanDir); err != nil {
		_ = root.Close()
		return nil, nil, err
	}

	return root, rootDotInfo, nil
}

// verifyOpenRootPath performs an additional Linux /proc/self/fd check proving that
// the already-opened root directory descriptor still resolves to expectedPath.
func verifyOpenRootPath(root *os.Root, expectedPath string) error {
	return mapRootError(checkOpenRootPath(root, expectedPath))
}

func checkOpenRootPath(root *os.Root, expectedPath string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	dirFile, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = dirFile.Close() }()

	return verifyOpenDirFilePath(dirFile, expectedPath)
}

func verifyOpenDirFilePath(dirFile *os.File, expectedPath string) error {
	if runtime.GOOS != "linux" || dirFile == nil {
		return nil
	}
	rawConn, err := dirFile.SyscallConn()
	if err != nil {
		return fmt.Errorf("inspect open directory descriptor: %w", err)
	}
	var (
		resolved string
		readErr  error
	)
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		resolved, readErr = os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
	}); ctrlErr != nil {
		return fmt.Errorf("control open directory descriptor: %w", ctrlErr)
	}
	if readErr != nil {
		// Fall back to Lstat + SameFile checks if /proc is unavailable.
		if errors.Is(readErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read open directory descriptor: %w", readErr)
	}
	if strings.HasSuffix(resolved, " (deleted)") || filepath.Clean(resolved) != filepath.Clean(expectedPath) {
		return fmt.Errorf("%w: open root path identity mismatch", domain.ErrForbidden)
	}
	return nil
}

func isRootEscapeOrForbidden(err error) bool {
	if errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EXDEV) ||
		errors.Is(err, syscall.ELOOP) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "escapes from parent") ||
		strings.Contains(msg, "outside") ||
		strings.Contains(msg, "invalid argument")
}

// isBinarySample checks the first sampleLimit bytes for NUL bytes or invalid UTF-8.
// When truncatedAtEnd is true (or len(buf) > sampleLimit), an incomplete trailing
// multi-byte UTF-8 sequence at the cut boundary is ignored so valid UTF-8 text is
// not misclassified as binary.
func isBinarySample(buf []byte, sampleLimit int, truncatedAtEnd bool) bool {
	sample := buf
	cutAtSample := len(buf) > sampleLimit
	if cutAtSample {
		sample = buf[:sampleLimit]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	if cutAtSample || truncatedAtEnd {
		sample = trimIncompleteTrailingUTF8(sample)
	}
	return !utf8.Valid(sample)
}

func trimIncompleteTrailingUTF8(b []byte) []byte {
	n := len(b)
	if n == 0 {
		return b
	}
	// Walk back at most utf8.UTFMax-1 bytes to find the start byte of a potentially
	// split multi-byte rune at the end of b.
	limit := max(n-utf8.UTFMax+1, 0)
	for i := n - 1; i >= limit; i-- {
		if b[i]&0xC0 != 0x80 {
			if b[i] >= 0x80 && !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			return b
		}
	}
	return b
}

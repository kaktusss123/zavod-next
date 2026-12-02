package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	// DefaultMaxUploadBytes is the default maximum attachment upload size (16 MiB).
	DefaultMaxUploadBytes int64 = 16 << 20
	// DefaultMaxFileReadBytes is the default maximum bytes returned by ReadAuthorizedFile (2 MiB).
	DefaultMaxFileReadBytes int64 = 2 << 20
	// DefaultMaxDiffBytes is the default maximum git output / response diff byte budget (2 MiB).
	DefaultMaxDiffBytes = 2 << 20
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

// WithMaxFileReadBytes overrides the maximum file read size in bytes.
func WithMaxFileReadBytes(limit int64) Option {
	return func(i *Inspector) {
		if limit > 0 {
			i.maxFileReadBytes = limit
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

// WithGitTimeout overrides the per-command timeout for read-only git invocations.
func WithGitTimeout(timeout time.Duration) Option {
	return func(i *Inspector) {
		if timeout > 0 {
			i.gitTimeout = timeout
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

// Inspector implements domain.WorkspaceInspector with os.OpenRoot containment
// and strictly read-only git inspection.
type Inspector struct {
	dataDir           string
	maxUploadBytes    int64
	maxFileReadBytes  int64
	maxDiffBytes      int
	maxFilePatchBytes int
	gitTimeout        time.Duration
	gitBin            string
	clock             func() time.Time
}

// New creates a WorkspaceInspector rooted at dataDir.
func New(dataDir string, opts ...Option) *Inspector {
	ins := &Inspector{
		dataDir:           strings.TrimSpace(dataDir),
		maxUploadBytes:    DefaultMaxUploadBytes,
		maxFileReadBytes:  DefaultMaxFileReadBytes,
		maxDiffBytes:      DefaultMaxDiffBytes,
		maxFilePatchBytes: DefaultMaxFilePatchBytes,
		gitTimeout:        DefaultGitTimeout,
		gitBin:            "git",
		clock:             func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(ins)
		}
	}
	return ins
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
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, mapRootError(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: root directory must not be a symlink", domain.ErrForbidden)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: root path is not a directory", domain.ErrBadRequest)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, mapRootError(err)
	}
	return root, nil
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

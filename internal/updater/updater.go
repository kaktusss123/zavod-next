package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/buildinfo"
	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	defaultMetaHTTPTimeout     = 20 * time.Second
	defaultDownloadHTTPTimeout = 10 * time.Minute
	defaultPublishRetryDelay   = 2 * time.Second
	maxCheckPublishAttempts    = 2
	maxApplyPublishAttempts    = 3
	activityReadTimeout        = 2 * time.Second
	schemaReadTimeout          = 2 * time.Second
	updateSubBufSize           = 16
	updateChannelFileName      = "update-channel"
)

// Config configures the built-in node update checker and self-updater.
type Config struct {
	Repo               string
	APIBaseURL         string
	DataDir            string
	Current            domain.UpdateBuildInfo
	ExecPath           string
	HTTPClient         *http.Client
	DownloadClient     *http.Client
	TokenResolver      func(context.Context) string
	ActivityFunc       func(context.Context) (domain.UpdateActivity, error)
	SchemaVersionFunc  func(context.Context) (int64, error)
	BinaryVerifier     func(ctx context.Context, stagedPath, expectedCommit string) error
	OnRestartReady     func(ctx context.Context, plan *RestartPlan) error
	Clock              func() time.Time
	PollInterval       time.Duration
	InitialCheckDelay  time.Duration
	RestartNotifyDelay time.Duration
	ProgressInterval   time.Duration
	Logger             *slog.Logger
}

type updateSub struct {
	svc     *Service
	id      uint64
	initial domain.NodeUpdateStatus
	ch      chan domain.NodeUpdateStatus

	mu     sync.Mutex
	closed bool
}

func (u *updateSub) Initial() domain.NodeUpdateStatus {
	return u.initial
}

func (u *updateSub) Events() <-chan domain.NodeUpdateStatus {
	return u.ch
}

func (u *updateSub) Close() {
	u.svc.unsubscribe(u)
}

func (u *updateSub) sendLatest(status domain.NodeUpdateStatus) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return
	}
	select {
	case u.ch <- status:
		return
	default:
	}
	// Coalesce stale buffered statuses so slow listeners never block updater transitions.
	select {
	case <-u.ch:
	default:
	}
	select {
	case u.ch <- status:
	default:
	}
}

func (u *updateSub) closeLocked() {
	u.mu.Lock()
	if !u.closed {
		u.closed = true
		close(u.ch)
	}
	u.mu.Unlock()
}

// Service manages update detection, UTC :00/:30 scheduling, self-update staging/verification,
// and live status subscriptions for a single node.
type Service struct {
	gh                 *githubClient
	dataDir            string
	current            domain.UpdateBuildInfo
	buildChannel       domain.UpdateChannel
	execPath           string
	canSelfUpdate      bool
	disabledReason     string
	activityFunc       func(context.Context) (domain.UpdateActivity, error)
	schemaVersionFunc  func(context.Context) (int64, error)
	verifyBinary       func(ctx context.Context, stagedPath, expectedCommit string) (buildinfo.Info, error)
	clock              func() time.Time
	pollInterval       time.Duration
	initialCheckDelay  time.Duration
	restartNotifyDelay time.Duration
	progressInterval   time.Duration
	retryDelay         time.Duration
	logger             *slog.Logger

	// Lock hierarchy: broadcastMu -> mu, broadcastMu -> subMu.
	broadcastMu sync.Mutex

	mu                sync.Mutex
	channel           domain.UpdateChannel
	state             domain.UpdateState
	autoCheckDisabled bool
	noStableReleases  bool
	available         *domain.UpdateRelease
	progress          *domain.UpdateProgress
	lastCheckedAt     *time.Time
	nextCheckAt       *time.Time
	lastError         string
	etag              string
	cachedRelease     *fetchedRelease
	checkDone         chan struct{}
	onRestartReady    func(ctx context.Context, plan *RestartPlan) error
	started           bool
	closed            bool
	baseCtx           context.Context
	baseCancel        context.CancelFunc

	subMu      sync.Mutex
	subsClosed bool
	nextSubID  uint64
	subs       map[uint64]*updateSub

	wg sync.WaitGroup
}

var _ domain.NodeUpdateService = (*Service)(nil)

// New constructs an updater Service. Capture ExecPath once at process startup
// before any binary replacement can occur.
func New(cfg Config) *Service {
	cur := cfg.Current
	if cur.Version == "" && cur.Commit == "" && cur.BuiltAt == "" {
		bi := buildinfo.Current()
		cur.Version = bi.Version
		cur.Commit = bi.Commit
		cur.BuiltAt = bi.BuiltAt
	}
	if cur.Version == "" {
		cur.Version = "dev"
	}
	if cur.Commit == "" {
		cur.Commit = "unknown"
	}
	if cur.OS == "" {
		cur.OS = runtime.GOOS
	}
	if cur.Arch == "" {
		cur.Arch = runtime.GOARCH
	}

	buildChannel := InferChannel(cur.Version)
	dataDir := strings.TrimSpace(cfg.DataDir)
	channel := buildChannel
	if buildChannel != domain.UpdateChannelDev && dataDir != "" {
		if saved, ok := loadSavedChannel(dataDir); ok {
			channel = saved
		}
	}
	execPath := strings.TrimSpace(cfg.ExecPath)
	if strings.HasSuffix(execPath, " (deleted)") {
		execPath = ""
	}
	canSelfUpdate, disabledReason := inspectSelfUpdateCapability(execPath, cur.OS, cur.Arch, buildChannel)

	repo := strings.TrimSpace(cfg.Repo)
	if repo == "" {
		repo = DefaultRepo
	}
	apiBaseURL := strings.TrimSpace(cfg.APIBaseURL)
	if apiBaseURL == "" {
		apiBaseURL = DefaultAPIBaseURL
	}
	metaClient := cfg.HTTPClient
	if metaClient == nil {
		metaClient = newDefaultHTTPClient(defaultMetaHTTPTimeout)
	}
	downloadClient := cfg.DownloadClient
	if downloadClient == nil {
		if cfg.HTTPClient != nil {
			downloadClient = cfg.HTTPClient
		} else {
			downloadClient = newDefaultHTTPClient(defaultDownloadHTTPTimeout)
		}
	}
	tokenResolver := cfg.TokenResolver
	if tokenResolver == nil {
		tokenResolver = DefaultTokenResolver
	}
	verifyBinary := defaultVerifyBinaryInfo
	if cfg.BinaryVerifier != nil {
		customVerifier := cfg.BinaryVerifier
		verifyBinary = func(ctx context.Context, stagedPath, expectedCommit string) (buildinfo.Info, error) {
			return buildinfo.Info{}, customVerifier(ctx, stagedPath, expectedCommit)
		}
	}
	clockFn := cfg.Clock
	if clockFn == nil {
		clockFn = func() time.Time { return time.Now().UTC() }
	}
	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	initialDelay := cfg.InitialCheckDelay
	if initialDelay == 0 {
		initialDelay = defaultInitialCheckDelay
	}
	restartDelay := cfg.RestartNotifyDelay
	if restartDelay == 0 {
		restartDelay = defaultRestartNotifyWait
	}
	progressInterval := cfg.ProgressInterval
	if progressInterval <= 0 {
		progressInterval = defaultProgressInterval
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	var nextCheck *time.Time
	if buildChannel != domain.UpdateChannelDev {
		t := NextScheduledCheck(clockFn().UTC())
		nextCheck = &t
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Service{
		gh: &githubClient{
			apiBaseURL:     apiBaseURL,
			repo:           repo,
			metaClient:     metaClient,
			downloadClient: downloadClient,
			tokenResolver:  tokenResolver,
		},
		dataDir:            dataDir,
		current:            cur,
		buildChannel:       buildChannel,
		channel:            channel,
		execPath:           execPath,
		canSelfUpdate:      canSelfUpdate,
		disabledReason:     disabledReason,
		activityFunc:       cfg.ActivityFunc,
		schemaVersionFunc:  cfg.SchemaVersionFunc,
		verifyBinary:       verifyBinary,
		clock:              clockFn,
		pollInterval:       pollInterval,
		initialCheckDelay:  initialDelay,
		restartNotifyDelay: restartDelay,
		progressInterval:   progressInterval,
		retryDelay:         defaultPublishRetryDelay,
		logger:             logger,
		state:              domain.UpdateStateIdle,
		nextCheckAt:        nextCheck,
		onRestartReady:     cfg.OnRestartReady,
		baseCtx:            baseCtx,
		baseCancel:         baseCancel,
		subs:               make(map[uint64]*updateSub),
	}
}

func inspectSelfUpdateCapability(execPath, goos, goarch string, channel domain.UpdateChannel) (bool, string) {
	if channel == domain.UpdateChannelDev {
		return false, "dev_build"
	}
	if _, ok := PlatformAssetName(goos, goarch); !ok {
		return false, "unsupported_platform"
	}
	if execPath == "" {
		return false, "exec_path_unavailable"
	}
	fi, err := os.Lstat(execPath)
	if err != nil {
		return false, "exec_not_accessible"
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return false, "exec_is_symlink"
	}
	if !fi.Mode().IsRegular() {
		return false, "exec_not_regular_file"
	}
	probe, err := os.CreateTemp(filepath.Dir(execPath), ".zavod-update-probe-*")
	if err != nil {
		return false, "exec_dir_not_writable"
	}
	probeName := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probeName)
	return true, ""
}

// SetOnRestartReady registers or updates the callback invoked once a verified update
// is ready for clean shutdown and in-place exec.
func (s *Service) SetOnRestartReady(fn func(ctx context.Context, plan *RestartPlan) error) {
	s.mu.Lock()
	s.onRestartReady = fn
	s.mu.Unlock()
}

// SetActivityFunc registers or updates the callback used to read live local session activity.
func (s *Service) SetActivityFunc(fn func(context.Context) (domain.UpdateActivity, error)) {
	s.mu.Lock()
	s.activityFunc = fn
	s.mu.Unlock()
}

// SetAutoCheckEnabled enables or disables scheduled UTC :00/:30 update checks
// and the startup initial check. Manual CheckForUpdates remains functional.
func (s *Service) SetAutoCheckEnabled(enabled bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	wantDisabled := !enabled
	if s.autoCheckDisabled == wantDisabled {
		s.mu.Unlock()
		return
	}
	s.autoCheckDisabled = wantDisabled
	if s.buildChannel != domain.UpdateChannelDev {
		if wantDisabled {
			s.nextCheckAt = nil
		} else {
			next := NextScheduledCheck(s.clock().UTC())
			s.nextCheckAt = &next
		}
	}
	s.mu.Unlock()

	s.broadcastCurrent(context.Background())
}

// Start launches the wall-clock :00/:30 scheduler and optional initial check.
// It is idempotent and stops when ctx is cancelled or Close is called.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started || s.closed {
		s.mu.Unlock()
		return
	}
	s.started = true
	if ctx != nil {
		stop := context.AfterFunc(ctx, s.baseCancel)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			<-s.baseCtx.Done()
			stop()
		}()
	}
	if s.buildChannel == domain.UpdateChannelDev {
		s.mu.Unlock()
		return
	}
	runInitialCheck := s.initialCheckDelay > 0 && !s.autoCheckDisabled
	if runInitialCheck {
		s.wg.Add(1)
	}
	s.wg.Add(1)
	s.mu.Unlock()

	if runInitialCheck {
		go func() {
			defer s.wg.Done()
			timer := time.NewTimer(s.initialCheckDelay)
			defer timer.Stop()
			select {
			case <-s.baseCtx.Done():
				return
			case <-timer.C:
				s.mu.Lock()
				disabled := s.autoCheckDisabled
				s.mu.Unlock()
				if disabled {
					return
				}
				_, _ = s.CheckForUpdates(s.baseCtx)
			}
		}()
	}

	go func() {
		defer s.wg.Done()
		s.runScheduleLoop()
	}()
}

// Close stops background checks and closes all active update subscriptions.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	s.baseCancel()
	s.wg.Wait()

	s.subMu.Lock()
	s.subsClosed = true
	for id, sub := range s.subs {
		sub.closeLocked()
		delete(s.subs, id)
	}
	s.subMu.Unlock()
	return nil
}

func (s *Service) runScheduleLoop() {
	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.baseCtx.Done():
			return
		case <-ticker.C:
			now := s.clock().UTC()
			shouldCheck := false

			s.mu.Lock()
			if !s.autoCheckDisabled && s.nextCheckAt != nil && !now.Before(*s.nextCheckAt) {
				next := NextScheduledCheck(now)
				s.nextCheckAt = &next
				shouldCheck = !isApplyingState(s.state)
			}
			s.mu.Unlock()

			if shouldCheck {
				_, _ = s.CheckForUpdates(s.baseCtx)
			}
		}
	}
}

// GetUpdateStatus returns the current update status snapshot with live local session activity.
func (s *Service) GetUpdateStatus(ctx context.Context) (domain.NodeUpdateStatus, error) {
	s.mu.Lock()
	status := s.snapshotLocked()
	s.mu.Unlock()
	status.Activity = s.readActivity(ctx)
	return status, nil
}

// CheckNow triggers an immediate single-flight check without modifying nextCheckAt.
func (s *Service) CheckNow(ctx context.Context) (domain.NodeUpdateStatus, error) {
	return s.CheckForUpdates(ctx)
}

// SetUpdateChannel persists a new release channel (edge or stable) for non-dev builds
// and immediately runs an update check on that channel without modifying nextCheckAt.
func (s *Service) SetUpdateChannel(ctx context.Context, channel domain.UpdateChannel) (domain.NodeUpdateStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.buildChannel == domain.UpdateChannelDev {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: dev builds cannot switch release channels", domain.ErrBadRequest)
	}
	if channel != domain.UpdateChannelEdge && channel != domain.UpdateChannelStable {
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: unsupported update channel %q", domain.ErrBadRequest, channel)
	}

	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return domain.NodeUpdateStatus{}, fmt.Errorf("%w: updater is shutting down", domain.ErrConflict)
		}
		if isApplyingState(s.state) {
			s.mu.Unlock()
			return domain.NodeUpdateStatus{}, fmt.Errorf("%w: cannot change channel while update is in progress", domain.ErrConflict)
		}
		if s.checkDone != nil {
			waitCh := s.checkDone
			s.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return domain.NodeUpdateStatus{}, ctx.Err()
			}
		}
		if s.channel == channel {
			status := s.snapshotLocked()
			s.mu.Unlock()
			status.Activity = s.readActivity(ctx)
			return status, nil
		}
		if s.dataDir != "" {
			if err := saveChannelAtomic(s.dataDir, channel); err != nil {
				s.mu.Unlock()
				return domain.NodeUpdateStatus{}, fmt.Errorf("persist update channel: %w", err)
			}
		}
		s.channel = channel
		s.etag = ""
		s.cachedRelease = nil
		s.available = nil
		s.noStableReleases = false
		s.lastError = ""
		s.state = domain.UpdateStateIdle
		s.mu.Unlock()
		break
	}

	s.broadcastCurrent(ctx)
	return s.CheckForUpdates(ctx)
}

// CheckForUpdates triggers an immediate single-flight update check without modifying nextCheckAt.
func (s *Service) CheckForUpdates(ctx context.Context) (domain.NodeUpdateStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.buildChannel == domain.UpdateChannelDev {
		now := s.clock().UTC()
		s.mu.Lock()
		s.lastCheckedAt = &now
		status := s.snapshotLocked()
		s.mu.Unlock()
		status.Activity = s.readActivity(ctx)
		return status, nil
	}

	s.mu.Lock()
	if s.closed {
		status := s.snapshotLocked()
		s.mu.Unlock()
		return status, nil
	}
	if isApplyingState(s.state) {
		status := s.snapshotLocked()
		s.mu.Unlock()
		status.Activity = s.readActivity(ctx)
		return status, nil
	}
	if s.checkDone != nil {
		waitCh := s.checkDone
		s.mu.Unlock()
		select {
		case <-waitCh:
			return s.GetUpdateStatus(ctx)
		case <-ctx.Done():
			return domain.NodeUpdateStatus{}, ctx.Err()
		}
	}

	done := make(chan struct{})
	s.checkDone = done
	s.state = domain.UpdateStateChecking
	reqChannel := s.channel
	etag := s.etag
	cached := s.cachedRelease
	s.mu.Unlock()

	s.broadcastCurrent(ctx)

	checkCtx, cancelCheck := context.WithTimeout(s.baseCtx, 30*time.Second)
	fetched, newETag, avail, err := s.checkReleaseWithRetry(checkCtx, reqChannel, etag, cached)
	cancelCheck()

	now := s.clock().UTC()
	s.mu.Lock()
	// Manual and scheduled checks NEVER overwrite nextCheckAt here; only the
	// wall-clock scheduler advances nextCheckAt at :00/:30 boundaries.
	if s.channel == reqChannel {
		s.lastCheckedAt = &now
		if !isApplyingState(s.state) {
			switch {
			case errors.Is(err, errNoStableRelease):
				s.etag = ""
				s.cachedRelease = nil
				s.available = nil
				s.noStableReleases = true
				s.lastError = ""
				s.state = domain.UpdateStateIdle
			case err != nil:
				if isTransientPublishError(err) {
					s.etag = ""
					s.cachedRelease = nil
				}
				s.noStableReleases = false
				s.lastError = err.Error()
				s.state = domain.UpdateStateError
			default:
				s.etag = newETag
				s.cachedRelease = fetched
				s.available = avail
				s.noStableReleases = false
				s.lastError = ""
				if avail != nil && !avail.IsDowngrade {
					s.state = domain.UpdateStateAvailable
				} else {
					s.state = domain.UpdateStateIdle
				}
			}
		}
	}
	close(done)
	s.checkDone = nil
	status := s.snapshotLocked()
	s.mu.Unlock()

	s.broadcastCurrent(ctx)
	status.Activity = s.readActivity(ctx)
	return status, nil
}

// ApplyUpdate validates eligibility and starts downloading, verifying, and applying
// the currently available release asynchronously.
func (s *Service) ApplyUpdate(ctx context.Context, opts domain.ApplyUpdateOptions) (domain.NodeUpdateStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: updater is shutting down", domain.ErrConflict)
	}
	if !s.canSelfUpdate {
		reason := s.disabledReason
		s.mu.Unlock()
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: self-update is disabled (%s)", domain.ErrBadRequest, reason)
	}
	if isApplyingState(s.state) {
		s.mu.Unlock()
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: update is already in progress", domain.ErrConflict)
	}
	if s.checkDone != nil {
		s.mu.Unlock()
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: update check is currently in progress", domain.ErrConflict)
	}
	if s.available == nil {
		s.mu.Unlock()
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: no update is available", domain.ErrConflict)
	}
	if s.available.IsDowngrade && !opts.AllowDowngrade {
		tag := s.available.Tag
		s.mu.Unlock()
		return domain.NodeUpdateStatus{}, fmt.Errorf("%w: release %s is older than current build; confirm downgrade explicitly", domain.ErrBadRequest, tag)
	}

	reqChannel := s.channel
	target := *s.available
	etag := s.etag
	cached := s.cachedRelease
	s.state = domain.UpdateStateDownloading
	s.lastError = ""
	s.progress = &domain.UpdateProgress{Phase: "downloading"}
	status := s.snapshotLocked()
	s.wg.Add(1)
	s.mu.Unlock()

	s.broadcastCurrent(ctx)
	status.Activity = s.readActivity(ctx)

	go func() {
		defer s.wg.Done()
		s.runApply(reqChannel, opts, target, etag, cached)
	}()

	return status, nil
}

func (s *Service) checkReleaseWithRetry(
	ctx context.Context,
	reqChannel domain.UpdateChannel,
	etag string,
	cached *fetchedRelease,
) (*fetchedRelease, string, *domain.UpdateRelease, error) {
	var (
		fetched *fetchedRelease
		newETag string
		avail   *domain.UpdateRelease
		err     error
	)
	for attempt := range maxCheckPublishAttempts {
		if attempt > 0 {
			etag = ""
			cached = nil
			if wErr := s.waitRetry(ctx, attempt); wErr != nil {
				return nil, "", nil, err
			}
		}
		fetched, newETag, err = s.gh.fetchRelease(ctx, reqChannel, etag, cached)
		if err == nil {
			avail, err = s.evaluateAvailability(reqChannel, fetched)
		}
		if err == nil || !isTransientPublishError(err) {
			return fetched, newETag, avail, err
		}
	}
	return fetched, newETag, avail, err
}

func (s *Service) waitRetry(ctx context.Context, attempt int) error {
	if s.retryDelay <= 0 {
		return ctx.Err()
	}
	delay := s.retryDelay * time.Duration(attempt)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func releaseAssetsChanged(prev, next *fetchedRelease, assetName string) bool {
	for _, name := range []string{"release-meta.json", "SHA256SUMS", assetName} {
		a, okA := prev.release.findAsset(name)
		b, okB := next.release.findAsset(name)
		if okA != okB {
			return true
		}
		if okA && (a.URL != b.URL || a.BrowserDownloadURL != b.BrowserDownloadURL || a.Size != b.Size) {
			return true
		}
	}
	return false
}

func (s *Service) probeReleaseDrift(
	ctx context.Context,
	reqChannel domain.UpdateChannel,
	prev *fetchedRelease,
	assetName string,
) (prefetched *fetchedRelease, prefetchedETag string, drifted, waitBeforeRetry bool) {
	probe, probeETag, err := s.gh.fetchRelease(ctx, reqChannel, "", nil)
	if err != nil {
		if isTransientPublishError(err) {
			return nil, "", true, true
		}
		return nil, "", false, false
	}
	if probe.info.Commit != prev.info.Commit || probe.info.Tag != prev.info.Tag {
		return probe, probeETag, true, false
	}
	if releaseAssetsChanged(prev, probe, assetName) {
		return nil, "", true, true
	}
	return nil, "", false, false
}

func (s *Service) stageAndVerifyRelease(
	ctx context.Context,
	rel *fetchedRelease,
	target domain.UpdateRelease,
	assetName, stagedPath string,
) (buildinfo.Info, bool, error) {
	token := s.gh.resolveToken(ctx)

	sumsAsset, ok := rel.release.findAsset("SHA256SUMS")
	if !ok {
		return buildinfo.Info{}, false, missingAssetError{msg: fmt.Sprintf("release %q is missing SHA256SUMS", rel.release.TagName)}
	}
	sumsRaw, err := s.gh.downloadAssetBytes(ctx, sumsAsset, token, maxMetadataBytes)
	if err != nil {
		return buildinfo.Info{}, false, fmt.Errorf("download SHA256SUMS: %w", err)
	}
	expectedSHA, err := ParseSHA256Sums(sumsRaw, assetName)
	if err != nil {
		return buildinfo.Info{}, false, err
	}

	binAsset, ok := rel.release.findAsset(assetName)
	if !ok {
		return buildinfo.Info{}, false, missingAssetError{msg: fmt.Sprintf("release %q is missing binary asset %s", rel.release.TagName, assetName)}
	}

	var (
		lastProgressAt time.Time
		lastBytes      int64
		lastTotal      int64
	)
	actualSHA, err := s.gh.downloadAssetToFile(ctx, binAsset, token, stagedPath, func(downloaded, total int64) {
		lastBytes = downloaded
		lastTotal = total
		now := s.clock()
		shouldEmit := lastProgressAt.IsZero() ||
			now.Sub(lastProgressAt) >= s.progressInterval ||
			(total > 0 && downloaded >= total)
		if !shouldEmit {
			return
		}
		lastProgressAt = now
		s.mu.Lock()
		s.progress = &domain.UpdateProgress{
			Phase:           "downloading",
			BytesDownloaded: downloaded,
			BytesTotal:      total,
		}
		s.mu.Unlock()
		s.broadcastCurrent(ctx)
	})
	if err != nil {
		return buildinfo.Info{}, false, fmt.Errorf("download %s: %w", assetName, err)
	}
	if lastTotal <= 0 {
		lastTotal = lastBytes
	}

	s.mu.Lock()
	s.state = domain.UpdateStateVerifying
	s.progress = &domain.UpdateProgress{
		Phase:           "verifying",
		BytesDownloaded: lastBytes,
		BytesTotal:      lastTotal,
	}
	s.mu.Unlock()
	s.broadcastCurrent(ctx)

	if !strings.EqualFold(actualSHA, expectedSHA) {
		return buildinfo.Info{}, true, fmt.Errorf("SHA-256 mismatch for %s (got %s, want %s)", assetName, actualSHA, expectedSHA)
	}
	if err := os.Chmod(stagedPath, 0o755); err != nil {
		return buildinfo.Info{}, false, fmt.Errorf("chmod staged binary: %w", err)
	}
	stagedInfo, err := s.verifyBinary(ctx, stagedPath, target.Commit)
	if err != nil {
		return buildinfo.Info{}, true, fmt.Errorf("verify staged binary: %w", err)
	}
	return stagedInfo, false, nil
}

func (s *Service) runApply(
	reqChannel domain.UpdateChannel,
	opts domain.ApplyUpdateOptions,
	target domain.UpdateRelease,
	initialETag string,
	initialCached *fetchedRelease,
) {
	applyCtx := s.baseCtx
	var plan *RestartPlan
	handedOff := false
	currentTarget := target
	cleanupPlan := func() {
		if plan != nil && !handedOff {
			plan.Cleanup()
			plan = nil
		}
	}
	defer cleanupPlan()

	fail := func(err error) {
		if err == nil {
			return
		}
		// Release the flock and remove staging artifacts BEFORE publishing Error so
		// an immediate retry never races against the previous attempt's lock or temp dir.
		cleanupPlan()
		s.logger.Warn("update apply failed", "tag", currentTarget.Tag, "commit", currentTarget.Commit, "err", err)
		s.mu.Lock()
		s.state = domain.UpdateStateError
		s.progress = nil
		s.lastError = err.Error()
		// Drop cached release metadata and ETag so a subsequent retry always fetches
		// fresh asset URLs instead of repeating against stale/deleted release asset IDs.
		if s.channel == reqChannel {
			s.etag = ""
			s.cachedRelease = nil
		}
		s.mu.Unlock()
		s.broadcastCurrent(context.Background())
	}

	assetName, ok := PlatformAssetName(s.current.OS, s.current.Arch)
	if !ok {
		fail(fmt.Errorf("unsupported platform %s/%s", s.current.OS, s.current.Arch))
		return
	}

	lockFile, err := acquireUpdateLock(s.execPath)
	if err != nil {
		fail(err)
		return
	}

	stageDir, err := os.MkdirTemp(filepath.Dir(s.execPath), ".zavod-update.*")
	if err != nil {
		(&RestartPlan{lockFile: lockFile}).Cleanup()
		fail(fmt.Errorf("create staging directory: %w", err))
		return
	}

	stagedPath := filepath.Join(stageDir, assetName)
	plan = &RestartPlan{
		ExecPath:      s.execPath,
		StageDir:      stageDir,
		StagedPath:    stagedPath,
		BackupPath:    s.execPath + ".prev",
		TargetRelease: currentTarget,
		lockFile:      lockFile,
	}

	etag := initialETag
	cached := initialCached
	var (
		prefetched     *fetchedRelease
		prefetchedETag string
		stagedInfo     buildinfo.Info
	)

	retryAfterTransient := func(attempt int) (bool, error) {
		if attempt+1 >= maxApplyPublishAttempts {
			return false, nil
		}
		etag = ""
		cached = nil
		if wErr := s.waitRetry(applyCtx, attempt+1); wErr != nil {
			return false, wErr
		}
		return true, nil
	}

	for attempt := range maxApplyPublishAttempts {
		if attempt > 0 {
			_ = os.Remove(stagedPath)
			s.mu.Lock()
			s.state = domain.UpdateStateDownloading
			s.progress = &domain.UpdateProgress{Phase: "downloading"}
			s.mu.Unlock()
			s.broadcastCurrent(applyCtx)
		}

		var (
			rel      *fetchedRelease
			newETag  string
			avail    *domain.UpdateRelease
			fetchErr error
		)
		if prefetched != nil {
			rel = prefetched
			newETag = prefetchedETag
			prefetched = nil
			prefetchedETag = ""
		} else {
			rel, newETag, fetchErr = s.gh.fetchRelease(applyCtx, reqChannel, etag, cached)
		}
		if fetchErr == nil {
			avail, fetchErr = s.evaluateAvailability(reqChannel, rel)
		}
		if fetchErr != nil {
			if isTransientPublishError(fetchErr) {
				retry, cancelErr := retryAfterTransient(attempt)
				if cancelErr != nil {
					fail(cancelErr)
					return
				}
				if retry {
					continue
				}
			}
			if errors.Is(fetchErr, errNoStableRelease) {
				s.mu.Lock()
				if s.channel == reqChannel {
					s.noStableReleases = true
					s.available = nil
				}
				s.mu.Unlock()
			}
			fail(fmt.Errorf("fetch release for apply: %w", fetchErr))
			return
		}

		now := s.clock().UTC()
		if avail == nil {
			cleanupPlan()
			s.mu.Lock()
			if s.channel == reqChannel {
				s.lastCheckedAt = &now
				s.etag = newETag
				s.cachedRelease = rel
				s.available = nil
				s.noStableReleases = false
				s.lastError = ""
				s.progress = nil
				s.state = domain.UpdateStateIdle
			}
			s.mu.Unlock()
			s.broadcastCurrent(context.Background())
			return
		}

		targetChanged := avail.Commit != currentTarget.Commit || avail.Tag != currentTarget.Tag
		currentTarget = *avail
		plan.TargetRelease = currentTarget

		s.mu.Lock()
		if s.channel == reqChannel {
			s.lastCheckedAt = &now
			s.etag = newETag
			s.cachedRelease = rel
			s.available = avail
			s.noStableReleases = false
		}
		s.mu.Unlock()

		if avail.IsDowngrade && !opts.AllowDowngrade {
			fail(fmt.Errorf("release %s is older than current build; confirm downgrade explicitly", avail.Tag))
			return
		}
		if targetChanged {
			s.broadcastCurrent(applyCtx)
		}

		var (
			driftEligible bool
			stageErr      error
		)
		stagedInfo, driftEligible, stageErr = s.stageAndVerifyRelease(applyCtx, rel, currentTarget, assetName, stagedPath)
		if stageErr == nil {
			break
		}
		if isTransientPublishError(stageErr) {
			retry, cancelErr := retryAfterTransient(attempt)
			if cancelErr != nil {
				fail(cancelErr)
				return
			}
			if retry {
				continue
			}
		}
		if driftEligible && attempt+1 < maxApplyPublishAttempts {
			nextRel, nextETag, drifted, shouldWait := s.probeReleaseDrift(applyCtx, reqChannel, rel, assetName)
			if drifted {
				etag = ""
				cached = nil
				prefetched = nextRel
				prefetchedETag = nextETag
				if shouldWait {
					if wErr := s.waitRetry(applyCtx, attempt+1); wErr != nil {
						fail(wErr)
						return
					}
				}
				continue
			}
		}
		fail(stageErr)
		return
	}

	if s.schemaVersionFunc != nil {
		schemaCtx, cancelSchema := context.WithTimeout(applyCtx, schemaReadTimeout)
		curSchema, sErr := s.schemaVersionFunc(schemaCtx)
		cancelSchema()
		if sErr != nil {
			fail(fmt.Errorf("read current DB schema version: %w", sErr))
			return
		}
		if curSchema <= 0 {
			fail(fmt.Errorf("current DB schema version is unknown (%d); refusing to apply release %s", curSchema, currentTarget.Tag))
			return
		}
		if stagedInfo.SchemaVersion <= 0 {
			fail(fmt.Errorf(
				"release %s did not report a supported DB schema version; cannot verify compatibility with current DB schema v%d",
				currentTarget.Tag, curSchema,
			))
			return
		}
		if stagedInfo.SchemaVersion < curSchema {
			fail(fmt.Errorf(
				"release %s uses DB schema v%d, older than current DB schema v%d; wait for a newer release",
				currentTarget.Tag, stagedInfo.SchemaVersion, curSchema,
			))
			return
		}
	}

	s.mu.Lock()
	s.state = domain.UpdateStateRestarting
	s.progress = &domain.UpdateProgress{Phase: "restarting"}
	onRestart := s.onRestartReady
	s.mu.Unlock()
	s.broadcastCurrent(context.Background())

	if s.restartNotifyDelay > 0 {
		timer := time.NewTimer(s.restartNotifyDelay)
		select {
		case <-applyCtx.Done():
			timer.Stop()
			fail(applyCtx.Err())
			return
		case <-timer.C:
		}
	}

	if onRestart == nil {
		fail(errors.New("restart handler is not configured"))
		return
	}

	handedOff = true
	if err := onRestart(applyCtx, plan); err != nil {
		handedOff = false
		fail(fmt.Errorf("prepare restart: %w", err))
		return
	}
}

// SubscribeUpdates registers a listener for live NodeUpdateStatus transitions
// and returns an atomic initial snapshot.
func (s *Service) SubscribeUpdates(ctx context.Context) (domain.UpdateSubscription, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	s.broadcastMu.Lock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.broadcastMu.Unlock()
		return nil, fmt.Errorf("%w: updater closed", domain.ErrConflict)
	}
	initial := s.snapshotLocked()
	s.mu.Unlock()

	sub := &updateSub{
		svc: s,
		ch:  make(chan domain.NodeUpdateStatus, updateSubBufSize),
	}
	s.subMu.Lock()
	if s.subsClosed {
		s.subMu.Unlock()
		s.broadcastMu.Unlock()
		return nil, fmt.Errorf("%w: updater closed", domain.ErrConflict)
	}
	s.nextSubID++
	sub.id = s.nextSubID
	s.subs[sub.id] = sub
	s.subMu.Unlock()
	s.broadcastMu.Unlock()

	initial.Activity = s.readActivity(ctx)
	sub.initial = initial
	return sub, nil
}

func (s *Service) unsubscribe(sub *updateSub) {
	if sub == nil {
		return
	}
	s.subMu.Lock()
	delete(s.subs, sub.id)
	s.subMu.Unlock()
	sub.closeLocked()
}

func (s *Service) broadcastCurrent(ctx context.Context) {
	s.broadcastMu.Lock()
	defer s.broadcastMu.Unlock()

	s.mu.Lock()
	status := s.snapshotLocked()
	s.mu.Unlock()

	status.Activity = s.readActivity(ctx)

	s.subMu.Lock()
	subs := make([]*updateSub, 0, len(s.subs))
	for _, sub := range s.subs {
		subs = append(subs, sub)
	}
	s.subMu.Unlock()

	for _, sub := range subs {
		sub.sendLatest(status)
	}
}

func (s *Service) readActivity(ctx context.Context) domain.UpdateActivity {
	s.mu.Lock()
	fn := s.activityFunc
	s.mu.Unlock()
	if fn == nil {
		return domain.UpdateActivity{}
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	aCtx, cancel := context.WithTimeout(ctx, activityReadTimeout)
	defer cancel()
	act, err := fn(aCtx)
	if err != nil {
		return domain.UpdateActivity{}
	}
	return act
}

func (s *Service) snapshotLocked() domain.NodeUpdateStatus {
	out := domain.NodeUpdateStatus{
		Channel:          s.channel,
		State:            s.state,
		CanSelfUpdate:    s.canSelfUpdate,
		DisabledReason:   s.disabledReason,
		NoStableReleases: s.noStableReleases,
		Current:          s.current,
		LastError:        s.lastError,
	}
	if s.available != nil {
		cp := *s.available
		if cp.PublishedAt != nil {
			t := *cp.PublishedAt
			cp.PublishedAt = &t
		}
		out.Available = &cp
	}
	if s.progress != nil {
		cp := *s.progress
		out.Progress = &cp
	}
	if s.lastCheckedAt != nil {
		t := *s.lastCheckedAt
		out.LastCheckedAt = &t
	}
	if s.nextCheckAt != nil {
		t := *s.nextCheckAt
		out.NextCheckAt = &t
	}
	return out
}

func (s *Service) evaluateAvailability(reqChannel domain.UpdateChannel, fetched *fetchedRelease) (*domain.UpdateRelease, error) {
	if fetched == nil {
		return nil, nil
	}
	assetName, hasPlatform := PlatformAssetName(s.current.OS, s.current.Arch)
	if hasPlatform {
		if _, ok := fetched.release.findAsset(assetName); !ok {
			return nil, missingAssetError{msg: fmt.Sprintf("release %q is missing binary asset %s", fetched.release.TagName, assetName)}
		}
		if _, ok := fetched.release.findAsset("SHA256SUMS"); !ok {
			return nil, missingAssetError{msg: fmt.Sprintf("release %q is missing SHA256SUMS", fetched.release.TagName)}
		}
	}

	switch reqChannel {
	case domain.UpdateChannelEdge:
		if !IsValidCommitSHA(s.current.Commit) {
			return nil, nil
		}
		if fetched.info.Commit == s.current.Commit {
			return nil, nil
		}
		cp := fetched.info
		curTime, curOK := parseBuildTimestamp(s.current.BuiltAt)
		remTime, remOK := releaseTimestamp(fetched.info)
		cp.IsDowngrade = curOK && (!remOK || remTime.Before(curTime))
		return &cp, nil

	case domain.UpdateChannelStable:
		remVer, remOK := ParseStableVersion(fetched.info.Tag)
		if !remOK {
			return nil, nil
		}
		if s.buildChannel == domain.UpdateChannelStable {
			curVer, curOK := ParseStableVersion(s.current.Version)
			if !curOK || CompareStableVersions(remVer, curVer) <= 0 {
				return nil, nil
			}
			cp := fetched.info
			cp.IsDowngrade = false
			return &cp, nil
		}
		// Switching from edge to stable: if already on the exact same commit, no swap is needed.
		if IsValidCommitSHA(s.current.Commit) && fetched.info.Commit == s.current.Commit {
			return nil, nil
		}
		cp := fetched.info
		curTime, curOK := parseBuildTimestamp(s.current.BuiltAt)
		remTime, remOK := releaseTimestamp(fetched.info)
		cp.IsDowngrade = !curOK || !remOK || !remTime.After(curTime)
		return &cp, nil

	default:
		return nil, nil
	}
}

func parseBuildTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func releaseTimestamp(rel domain.UpdateRelease) (time.Time, bool) {
	if t, ok := parseBuildTimestamp(rel.BuiltAt); ok {
		return t, true
	}
	if rel.PublishedAt != nil && !rel.PublishedAt.IsZero() {
		return rel.PublishedAt.UTC(), true
	}
	return time.Time{}, false
}

func loadSavedChannel(dataDir string) (domain.UpdateChannel, bool) {
	raw, err := os.ReadFile(filepath.Join(dataDir, updateChannelFileName))
	if err != nil {
		return "", false
	}
	switch domain.UpdateChannel(strings.TrimSpace(string(raw))) {
	case domain.UpdateChannelEdge:
		return domain.UpdateChannelEdge, true
	case domain.UpdateChannelStable:
		return domain.UpdateChannelStable, true
	default:
		return "", false
	}
}

func saveChannelAtomic(dataDir string, channel domain.UpdateChannel) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, ".update-channel-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.WriteString(string(channel) + "\n"); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(dataDir, updateChannelFileName)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func isApplyingState(st domain.UpdateState) bool {
	return st == domain.UpdateStateDownloading ||
		st == domain.UpdateStateVerifying ||
		st == domain.UpdateStateRestarting
}

func defaultVerifyBinaryInfo(ctx context.Context, stagedPath, expectedCommit string) (buildinfo.Info, error) {
	vCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(vCtx, stagedPath, "version", "--json", "--schema").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && vCtx.Err() == nil {
			// Older releases predate --schema; fall back to plain version --json.
			out, err = exec.CommandContext(vCtx, stagedPath, "version", "--json").Output()
		}
	}
	if err != nil {
		return buildinfo.Info{}, fmt.Errorf("execute staged binary version check: %w", err)
	}
	var info buildinfo.Info
	if err := json.Unmarshal(out, &info); err != nil {
		return buildinfo.Info{}, fmt.Errorf("parse staged binary version output: %w", err)
	}
	if strings.TrimSpace(info.Commit) != expectedCommit {
		return buildinfo.Info{}, fmt.Errorf("staged binary commit %q does not match expected %q", info.Commit, expectedCommit)
	}
	return info, nil
}

package engine

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

var _ domain.EngineService = (*Engine)(nil)

type sessionRuntime struct {
	mu sync.Mutex
	// writeMu serializes a nonblocking stdin write with changes that revoke its
	// authorization. Acquire it before mu, and release mu before writing.
	writeMu sync.Mutex
	// modeSyncMu serializes live permission mode updates outside commitPublishMu and mu.
	modeSyncMu sync.Mutex

	sessionID   string
	kind        domain.SessionKind
	initialized bool

	activeLaunchID  int64
	driverSession   domain.DriverSession
	idleSince       time.Time
	archiveRelease  bool
	launching       bool
	launchDone      chan struct{}
	stopDone        chan struct{}
	stopGen         uint64
	restarting      bool
	closingLaunchID int64
	passiveLaunchID int64
	closingTurnID   string

	exitedLaunchID      int64
	unconfirmedExit     bool
	unconfirmedLaunchID int64
	unconfirmedDS       domain.DriverSession

	status      domain.SessionStatus
	queuePaused bool
	stopping    bool
	deleted     bool

	turnActive     bool
	turnID         string
	recordedTurnID string // Most recently persisted turn, distinct from a reservation.
	reservedRuleID string // Current continuation's write permission, guarded by commitPublishMu.
	dispatching    bool
	queuePending   bool

	sandboxRestartRequired bool
	openDialogs            map[string]int64
	runningSubagents       map[string]int64

	crqDeltaBufs       map[crqDeltaKey]*crqDeltaBuffer
	crqDeltaTotalBytes int

	titleManual          bool
	autoRenameTriggered  bool
	autoRenameInFlight   bool
	autoRenameGen        uint64
	autoRenameCancel     context.CancelFunc
	manualRenameInFlight bool
	manualRenameGen      uint64
	manualRenameCancel   context.CancelFunc
}

func (rt *sessionRuntime) titleGeneratingLocked() bool {
	return rt.autoRenameInFlight || rt.manualRenameInFlight
}

func (rt *sessionRuntime) lockWriteState() {
	rt.writeMu.Lock()
	rt.mu.Lock()
}

func (rt *sessionRuntime) unlockWriteState() {
	rt.mu.Unlock()
	rt.writeMu.Unlock()
}

func newSessionRuntime(sessionID string) *sessionRuntime {
	return &sessionRuntime{
		sessionID:   sessionID,
		openDialogs: make(map[string]int64),
	}
}

func (rt *sessionRuntime) syncFromStoreLocked(sess domain.Session) {
	if rt.initialized {
		if rt.kind == "" && sess.Kind != "" {
			rt.kind = sess.Kind
		}
		return
	}
	rt.initialized = true
	rt.kind = sess.Kind
	rt.status = sess.Status
	rt.queuePaused = sess.QueuePaused
	rt.deleted = sess.DeletedAt != nil
}

// Engine is the single owner of session runtime transitions, two-phase delivery,
// non-blocking stop, queue dispatch, and post-commit event fan-out.
type Engine struct {
	cfg                 Config
	store               domain.Store
	intakeReceipts      intakeReceiptReader
	intakeCommands      intakeCommandStore
	intakeUploads       intakeUploadStore
	intakeRecovery      intakeRecoveryStore
	secretFiles         secretFileStore
	secretFingerprints  secretFingerprintStore
	secretStorage       domain.SecretFileStorage
	crqs                changeRequestStore
	schedules           scheduleStore
	scheduleLanes       map[string]*scheduleLane
	snoozeWake          snoozeWakeStore
	searchStore         domain.SessionSearchStore
	sessionReadStore    domain.SessionReadStore
	subagentWakeStore   domain.SubagentWakeStore
	nodeSettingsStore   domain.NodeSettingsStore
	storageStatsReader  domain.StorageStatsReader
	autoRenameStore     domain.SessionAutoRenameStore
	handoffStore        domain.SessionHandoffStore
	handoffStorage      domain.HandoffFileStorage
	forkStore           domain.SessionForkStore
	autoRenameSem       chan struct{}
	updateActivityStore domain.UpdateActivityStore
	updater             domain.NodeUpdateService
	snoozeNotifyCh      chan struct{}
	forge               domain.ForgeClient
	crqSem              chan struct{}
	crqRefreshMu        sync.Mutex
	crqRefreshing       map[string]bool
	crqLastRefresh      map[string]time.Time
	crqHistoryScanned   map[string]bool
	workspace           domain.WorkspaceInspector
	drivers             map[string]domain.HarnessDriver
	killer              ProcessKiller
	broker              *EventBroker

	metaMu     sync.RWMutex
	meta       domain.NodeMeta
	metaLoaded bool

	stateMu             sync.RWMutex
	shuttingDown        bool
	updateRestartFrozen bool
	onSessionStop       func(sessionID string)

	// commitPublishMu serializes fast local Store writes with their immediate non-blocking
	// broker fan-out so ShellDelta and StreamEvent arrive strictly in committed seq order.
	// It is NEVER held across driver, network, or workspace filesystem I/O.
	// Lock hierarchy: commitPublishMu -> sessionsMu -> rt.writeMu -> rt.mu -> metaMu -> stateMu -> broker.mu / titleStateMu.
	commitPublishMu sync.Mutex

	sessionsMu      sync.Mutex
	sessions        map[string]*sessionRuntime
	deletedRuntimes map[*sessionRuntime]struct{} // Process cleanup outlives the session row.

	manifestMu sync.Mutex
	manifests  map[string]*manifestSync

	inputIntakeMu sync.Mutex
	inputIntakes  map[inputIntakeKey]chan struct{}

	worktreeCacheMu sync.Mutex
	worktreeCache   map[string]*sessionWorktreeScanCache

	// harnessConfigMu serializes harness launch config reads, atomic disk writes,
	// and live driver updates. It is independent of commitPublishMu and sessionsMu.
	harnessConfigMu  sync.Mutex
	harnessLaunchCfg domain.NodeHarnessLaunchConfig

	nodeSettingsMu      sync.RWMutex
	nodeSettingsApplyMu sync.Mutex
	nodeSettings        domain.NodeSettings
	nodeSettingsVersion int64
	nodeSettingsLoaded  bool

	quotaCache quotaCache

	capsMu               sync.Mutex
	capsSubs             map[uint64]*capabilitiesSub
	nextCapsSubID        uint64
	capsClosed           bool
	capsObserversWired   bool
	capsBroadcastRunning bool
	capsBroadcastPending bool
	lastBroadcastCaps    []domain.Capabilities

	titleStateMu        sync.Mutex
	titleStateSubs      map[uint64]*titleStateSub
	nextTitleStateSubID uint64
	titleStateClosed    bool

	baseCtx    context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup
}

// New creates an Engine instance. Call Start(ctx) before serving live traffic to run crash recovery.
func New(cfg Config) (*Engine, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("%w: store is required", domain.ErrBadRequest)
	}
	cfg = cfg.withDefaults()
	drivers := make(map[string]domain.HarnessDriver, len(cfg.Drivers))
	for name, drv := range cfg.Drivers {
		if drv == nil {
			continue
		}
		key := name
		if key == "" {
			key = drv.Name()
		}
		drivers[key] = drv
	}

	intakeReceipts, _ := cfg.Store.(intakeReceiptReader)
	intakeCommands, _ := cfg.Store.(intakeCommandStore)
	intakeUploads, _ := cfg.Store.(intakeUploadStore)
	intakeRecovery, _ := cfg.Store.(intakeRecoveryStore)
	secretFiles, _ := cfg.Store.(secretFileStore)
	secretFingerprints, _ := cfg.Store.(secretFingerprintStore)
	secretStorage, _ := cfg.Workspace.(domain.SecretFileStorage)
	crqStore, _ := cfg.Store.(changeRequestStore)
	schedules, _ := cfg.Store.(scheduleStore)
	snoozeWake, _ := cfg.Store.(snoozeWakeStore)
	searchStore, _ := cfg.Store.(domain.SessionSearchStore)
	sessionReadStore, _ := cfg.Store.(domain.SessionReadStore)
	subagentWakeStore, _ := cfg.Store.(domain.SubagentWakeStore)
	nodeSettingsStore, _ := cfg.Store.(domain.NodeSettingsStore)
	storageStatsReader, _ := cfg.Store.(domain.StorageStatsReader)
	autoRenameStore, _ := cfg.Store.(domain.SessionAutoRenameStore)
	handoffStore, _ := cfg.Store.(domain.SessionHandoffStore)
	handoffStorage, _ := cfg.Workspace.(domain.HandoffFileStorage)
	forkStore, _ := cfg.Store.(domain.SessionForkStore)
	updateActivityStore, _ := cfg.Store.(domain.UpdateActivityStore)

	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Engine{
		cfg:                 cfg,
		store:               cfg.Store,
		intakeReceipts:      intakeReceipts,
		intakeCommands:      intakeCommands,
		intakeUploads:       intakeUploads,
		intakeRecovery:      intakeRecovery,
		secretFiles:         secretFiles,
		secretFingerprints:  secretFingerprints,
		secretStorage:       secretStorage,
		crqs:                crqStore,
		schedules:           schedules,
		scheduleLanes:       newScheduleLanes(),
		snoozeWake:          snoozeWake,
		searchStore:         searchStore,
		sessionReadStore:    sessionReadStore,
		subagentWakeStore:   subagentWakeStore,
		nodeSettingsStore:   nodeSettingsStore,
		storageStatsReader:  storageStatsReader,
		autoRenameStore:     autoRenameStore,
		handoffStore:        handoffStore,
		handoffStorage:      handoffStorage,
		forkStore:           forkStore,
		autoRenameSem:       make(chan struct{}, 3),
		updateActivityStore: updateActivityStore,
		updater:             cfg.Updater,
		nodeSettings:        domain.DefaultNodeSettings(),
		snoozeNotifyCh:      make(chan struct{}, 1),
		forge:               cfg.Forge,
		crqSem:              make(chan struct{}, 3),
		crqRefreshing:       make(map[string]bool),
		crqLastRefresh:      make(map[string]time.Time),
		crqHistoryScanned:   make(map[string]bool),
		workspace:           cfg.Workspace,
		drivers:             drivers,
		killer:              cfg.ProcessKiller,
		broker:              NewEventBroker(cfg.ShellSubscriberBuffer, cfg.SessionSubscriberBuffer),
		sessions:            make(map[string]*sessionRuntime),
		deletedRuntimes:     make(map[*sessionRuntime]struct{}),
		manifests:           make(map[string]*manifestSync),
		inputIntakes:        make(map[inputIntakeKey]chan struct{}),
		worktreeCache:       make(map[string]*sessionWorktreeScanCache),
		capsSubs:            make(map[uint64]*capabilitiesSub),
		titleStateSubs:      make(map[uint64]*titleStateSub),
		baseCtx:             baseCtx,
		baseCancel:          baseCancel,
	}, nil
}

// Start confirms orphaned CLI process groups are gone before recovering in-flight
// deliveries, turns and subagent streams from SQLite.
func (e *Engine) Start(ctx context.Context) error {
	meta, err := e.store.NodeMeta(ctx)
	if err != nil {
		return fmt.Errorf("load node meta: %w", err)
	}
	e.metaMu.Lock()
	e.meta = meta
	e.metaLoaded = true
	e.metaMu.Unlock()

	if err := e.loadHarnessLaunchConfigOnStart(); err != nil {
		return err
	}
	if err := e.loadNodeSettingsOnStart(ctx); err != nil {
		return err
	}

	leases, err := e.store.ListStaleLeases(ctx)
	if err != nil {
		return fmt.Errorf("list stale runtime leases: %w", err)
	}
	for _, lease := range leases {
		if err := e.killer.KillProcessGroup(ctx, lease); err != nil {
			return fmt.Errorf("kill stale lease session=%s launch=%d: %w", lease.SessionID, lease.LaunchAttemptID, err)
		}
		if err := e.store.ClearRuntimeLease(ctx, lease.SessionID, lease.LaunchAttemptID); err != nil {
			return fmt.Errorf("clear stale lease session=%s launch=%d: %w", lease.SessionID, lease.LaunchAttemptID, err)
		}
	}

	resumeCandidates, err := e.loadAndFilterUpdateResumePlan(ctx)
	if err != nil {
		e.cfg.Logger.Warn("load update resume plan before recovery", "err", err)
	}

	if _, err := e.store.MarkInflightUncertain(ctx); err != nil {
		return fmt.Errorf("mark inflight uncertain: %w", err)
	}

	if len(resumeCandidates) > 0 {
		e.resumeUpdatedSessionsOnStart(ctx, resumeCandidates)
	}

	if err := e.pruneSecretFilesOnStart(ctx); err != nil {
		return err
	}

	if err := e.recoverIntakeOnStart(ctx); err != nil {
		return err
	}
	if err := e.wakeExpiredSnoozesOnce(ctx); err != nil {
		return fmt.Errorf("wake expired snoozes on start: %w", err)
	}
	e.startIdleCleanup()
	e.startSnoozeWakeLoop()
	e.startSchedules()
	e.startChangeRequestPoller()
	e.wireCapabilitiesObservers()
	return nil
}

// Shutdown gracefully stops all active driver processes, marks running turns interrupted,
// waits for background workers, and closes all broker subscriptions.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.commitPublishMu.Lock()
	e.stateMu.Lock()
	e.shuttingDown = true
	e.stateMu.Unlock()
	e.commitPublishMu.Unlock()

	e.baseCancel()
	e.closeCapabilities()
	e.closeTitleStateSubs()

	e.sessionsMu.Lock()
	runtimes := make([]*sessionRuntime, 0, len(e.sessions))
	for _, rt := range e.sessions {
		runtimes = append(runtimes, rt)
	}
	e.sessionsMu.Unlock()

	firstErr := e.closeShutdownProcesses(ctx, runtimes)

	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		// A Delete may have handed its process to the launch or stop worker.
		// Retry any still-unconfirmed closes once that worker has finished.
		e.sessionsMu.Lock()
		deleted := make([]*sessionRuntime, 0, len(e.deletedRuntimes))
		for rt := range e.deletedRuntimes {
			deleted = append(deleted, rt)
		}
		e.sessionsMu.Unlock()

		if err := e.closeShutdownProcesses(ctx, deleted); firstErr == nil {
			firstErr = err
		}
		if firstErr == nil {
			for _, rt := range append(runtimes, deleted...) {
				rt.mu.Lock()
				unconfirmed, launchID := rt.unconfirmedExit, rt.unconfirmedLaunchID
				rt.mu.Unlock()
				if unconfirmed {
					firstErr = fmt.Errorf("%w: session %s launch %d exit unconfirmed", domain.ErrCloseFailed, rt.sessionID, launchID)
					break
				}
			}
		}
	case <-ctx.Done():
		if firstErr == nil {
			firstErr = ctx.Err()
		}
	}

	e.broker.CloseAll()
	if closer, ok := e.workspace.(interface{ Close() error }); ok {
		_ = closer.Close()
	}
	return firstErr
}

func (e *Engine) closeShutdownProcesses(ctx context.Context, runtimes []*sessionRuntime) error {
	type activeProc struct {
		rt       *sessionRuntime
		launchID int64
		ds       domain.DriverSession
		status   domain.SessionStatus
	}

	var procs []activeProc
	e.commitPublishMu.Lock()
	for _, rt := range runtimes {
		rt.lockWriteState()
		if rt.driverSession != nil {
			var status domain.SessionStatus
			switch {
			case rt.turnActive, rt.status == domain.SessionStatusRunning,
				rt.status == domain.SessionStatusStopping, rt.status == domain.SessionStatusWaitingInput:
				status = domain.SessionStatusInterrupted
			case rt.sandboxRestartRequired:
				status = rt.status
			}
			procs = append(procs, activeProc{
				rt: rt, launchID: rt.activeLaunchID, ds: rt.driverSession, status: status,
			})
			rt.rememberClosingTurnLocked(rt.activeLaunchID)
			rt.driverSession = nil
			rt.activeLaunchID = 0
			rt.turnActive = false
			rt.turnID = ""
			rt.stopping = true
		} else if rt.unconfirmedExit && rt.unconfirmedDS != nil {
			procs = append(procs, activeProc{
				rt:       rt,
				launchID: rt.unconfirmedLaunchID,
				ds:       rt.unconfirmedDS,
			})
			rt.unconfirmedDS = nil
			rt.stopping = true
		}
		rt.unlockWriteState()
	}
	e.commitPublishMu.Unlock()

	var closeWG sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	for _, p := range procs {
		closeWG.Add(1)
		go func(proc activeProc) {
			defer closeWG.Done()
			closeErr := proc.ds.Close(ctx)

			e.commitPublishMu.Lock()
			proc.rt.mu.Lock()
			confirmed := closeErr == nil || proc.rt.exitedLaunchID == proc.launchID
			if confirmed {
				proc.rt.unconfirmedExit = false
				proc.rt.unconfirmedLaunchID = 0
			} else {
				proc.rt.unconfirmedExit = true
				proc.rt.unconfirmedLaunchID = proc.launchID
				proc.rt.unconfirmedDS = proc.ds
			}
			status := proc.status
			if !confirmed && !proc.rt.deleted {
				status = domain.SessionStatusError
			}
			if proc.rt.deleted {
				status = ""
			}
			req := proc.rt.closingFinalizationLocked(proc.launchID, status, confirmed)
			proc.rt.mu.Unlock()

			finCtx, cancelFin := newFinalizationContext()
			finErr := e.finalizeRuntimeLocked(finCtx, req)
			cancelFin()
			proc.rt.mu.Lock()
			if finErr == nil {
				proc.rt.clearClosingLocked(proc.launchID, req)
			} else {
				proc.rt.unconfirmedExit = true
				proc.rt.unconfirmedLaunchID = proc.launchID
				proc.rt.unconfirmedDS = proc.ds
			}
			proc.rt.stopping = false
			proc.rt.mu.Unlock()
			e.forgetDeletedRuntime(proc.rt)
			e.commitPublishMu.Unlock()

			if finErr != nil || !confirmed {
				errMu.Lock()
				if firstErr == nil {
					firstErr = errors.Join(finErr, closeErr)
				}
				errMu.Unlock()
			}
		}(p)
	}
	closeWG.Wait()
	return firstErr
}

// NodeIdentity returns local node identity metadata without probing driver capabilities.
func (e *Engine) NodeIdentity(ctx context.Context) (domain.NodeInfo, error) {
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return domain.NodeInfo{}, err
	}
	e.nodeSettingsMu.RLock()
	displayName := e.nodeSettings.NodeDisplayName
	icon := e.nodeSettings.NodeIcon
	color := e.nodeSettings.NodeColor
	var newSessionDefaults *domain.NewSessionDefaults
	if d := e.nodeSettings.NewSessionDefaults; d != nil {
		copied := *d
		newSessionDefaults = &copied
	}
	workspaceSettings := e.nodeSettings.Workspace.Clone()
	e.nodeSettingsMu.RUnlock()
	return domain.NodeInfo{
		SupportsCommandIntake:        e.supportsIntake(),
		NodeID:                       meta.NodeID,
		Name:                         e.nodeName(meta),
		DisplayName:                  displayName,
		Icon:                         icon,
		Color:                        color,
		Platform:                     runtime.GOOS + "/" + runtime.GOARCH,
		Role:                         e.cfg.NodeRole,
		State:                        domain.NodeStateOnline,
		NodeEpoch:                    meta.NodeEpoch,
		SupportsFirstSendRecovery:    true,
		SupportsGuardedDelivery:      true,
		SupportsGuardedResume:        true,
		SupportsProjectDiscovery:     e.supportsProjectDiscovery(),
		SupportsProjectCloneJobs:     e.supportsProjectCloneJobs(),
		SupportsServerSnooze:         e.snoozeWake != nil,
		SupportsServerSearch:         e.searchStore != nil,
		SupportsNodeSettings:         e.nodeSettingsStore != nil,
		SupportsAgySharedPermissions: e.agyPermissions() != nil,
		SupportsUpdates:              e.updater != nil,
		SupportsQuotas:               true,
		SupportsSessionTask:          true,
		SupportsSessionReadAPI:       e.sessionReadStore != nil,
		SupportsSessionHandoff:       e.supportsSessionHandoff(),
		SupportsSessionFork:          e.supportsSessionFork(),
		SupportsSubagentSessions:     true,
		SupportsLiveTurnSettings:     true,
		AutoRenameEnabled:            e.isAutoRenameReady(),
		NewSessionDefaults:           newSessionDefaults,
		Workspace:                    workspaceSettings,
	}, nil
}

func (e *Engine) NodeInfo(ctx context.Context) (domain.NodeInfo, error) {
	return e.nodeInfo(ctx, false)
}

// IsIdleForStorageMaintenance reports whether the engine currently has no
// active launches, turns, restarts, pending dialogs, running subagents, or
// update-restart work in memory so SQLite storage maintenance can safely run
// an idle-window VACUUM.
func (e *Engine) IsIdleForStorageMaintenance(_ context.Context) bool {
	e.stateMu.RLock()
	if e.shuttingDown || e.updateRestartFrozen {
		e.stateMu.RUnlock()
		return false
	}
	e.stateMu.RUnlock()

	e.sessionsMu.Lock()
	if len(e.deletedRuntimes) > 0 {
		e.sessionsMu.Unlock()
		return false
	}
	runtimes := make([]*sessionRuntime, 0, len(e.sessions))
	for _, rt := range e.sessions {
		runtimes = append(runtimes, rt)
	}
	e.sessionsMu.Unlock()

	for _, rt := range runtimes {
		rt.mu.Lock()
		busy := rt.launching || rt.restarting || rt.stopping || rt.turnActive || rt.dispatching ||
			rt.queuePending || len(rt.openDialogs) > 0 || len(rt.runningSubagents) > 0 ||
			rt.status == domain.SessionStatusRunning ||
			rt.status == domain.SessionStatusStopping ||
			rt.status == domain.SessionStatusWaitingInput
		rt.mu.Unlock()
		if busy {
			return false
		}
	}
	return true
}

func (e *Engine) isShuttingDown() bool {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.shuttingDown
}

// isAdmissionClosed reports whether new work admission is closed due to either
// permanent engine shutdown or a temporary update-restart preparation freeze.
func (e *Engine) isAdmissionClosed() bool {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.shuttingDown || e.updateRestartFrozen
}

// admitWorker serializes WaitGroup registration with admission shutdown.
func (e *Engine) admitWorker() bool {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	if e.shuttingDown || e.updateRestartFrozen {
		return false
	}
	e.wg.Add(1)
	return true
}

func (e *Engine) hitFailpoint(ctx context.Context, point FailpointPoint, sessionID string) error {
	if e.cfg.Failpoint == nil {
		return nil
	}
	return e.cfg.Failpoint(ctx, point, sessionID)
}

func (e *Engine) NodeMeta(ctx context.Context) (domain.NodeMeta, error) {
	return e.nodeMeta(ctx)
}

func (e *Engine) nodeMeta(ctx context.Context) (domain.NodeMeta, error) {
	e.metaMu.RLock()
	if e.metaLoaded {
		meta := e.meta
		e.metaMu.RUnlock()
		return meta, nil
	}
	e.metaMu.RUnlock()

	meta, err := e.store.NodeMeta(ctx)
	if err != nil {
		return domain.NodeMeta{}, err
	}
	e.metaMu.Lock()
	e.meta = meta
	e.metaLoaded = true
	e.metaMu.Unlock()
	return meta, nil
}

func (e *Engine) getOrCreateRuntime(sessionID string) *sessionRuntime {
	e.sessionsMu.Lock()
	defer e.sessionsMu.Unlock()

	rt, ok := e.sessions[sessionID]
	if !ok {
		rt = newSessionRuntime(sessionID)
		e.sessions[sessionID] = rt
	}
	return rt
}

func (e *Engine) isSandboxRestartRequired(sessionID string) bool {
	e.sessionsMu.Lock()
	rt, ok := e.sessions[sessionID]
	e.sessionsMu.Unlock()
	if !ok {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.sandboxRestartRequired
}

func (e *Engine) isTitleGenerating(sessionID string) bool {
	e.sessionsMu.Lock()
	rt, ok := e.sessions[sessionID]
	e.sessionsMu.Unlock()
	if !ok {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.titleGeneratingLocked()
}

func newFinalizationContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), finalizationTimeout)
}

func newShellPublishContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), shellPublishTimeout)
}

func (e *Engine) updateSessionRuntimeLocked(
	ctx context.Context,
	sessionID string,
	status domain.SessionStatus,
) (domain.Session, domain.StreamEvent, error) {
	updated, ev, err := e.store.UpdateSessionRuntime(ctx, sessionID, status, nil)
	if err != nil {
		return domain.Session{}, domain.StreamEvent{}, err
	}
	e.publishSessionAndShell(ev)
	return updated, ev, nil
}

// publishSessionAndShell broadcasts a single-session committed event batch in order
// to session subscribers, emits one full ShellDelta at the final event's seq, and
// returns that seq. Must be called strictly AFTER the Store transaction committed.
func (e *Engine) publishSessionAndShell(events ...domain.StreamEvent) int64 {
	var last domain.StreamEvent
	for _, ev := range events {
		if ev.SessionID == "" {
			continue
		}
		e.broker.PublishSessionEvent(ev)
		last = ev
	}
	if last.SessionID != "" {
		e.publishShellUpsert(last.SessionID, last.Seq)
		e.scheduleEventChangeRequestScan(events)
	}
	return last.Seq
}

func (e *Engine) publishShellUpsert(sessionID string, seq int64) {
	if sessionID == "" {
		return
	}
	// Checked under EventBroker.mu strictly after commit, so active and activating
	// subscriptions are included. Any subscription registered later calls
	// prepareShellSub before starting its ListShellSnapshot transaction and therefore
	// observes this committed write directly.
	if !e.broker.HasShellSubscribers() {
		return
	}
	ctx, cancel := newShellPublishContext()
	defer cancel()

	meta, err := e.nodeMeta(ctx)
	if err != nil {
		e.cfg.Logger.Warn("load node metadata for shell publish; forcing shell resync", "sessionId", sessionID, "seq", seq, "err", err)
		e.broker.InvalidateShell()
		return
	}
	summary, err := e.store.GetShellSession(ctx, meta.NodeID, sessionID)
	if err != nil {
		e.cfg.Logger.Warn("load shell summary after commit; forcing shell resync", "sessionId", sessionID, "seq", seq, "err", err)
		e.broker.InvalidateShell()
		return
	}
	if summary.Kind == domain.SessionKindSubagent {
		return
	}
	summary.TitleGenerating = e.isTitleGenerating(sessionID)
	e.broker.PublishShell(domain.ShellDelta{
		NodeID:    meta.NodeID,
		NodeEpoch: meta.NodeEpoch,
		Seq:       seq,
		Upserts:   []domain.SessionSummary{summary},
	})
}

func (e *Engine) publishShellRemoval(sessionID string, seq int64) {
	if sessionID == "" {
		return
	}
	// Same post-commit EventBroker.mu guarantee as publishShellUpsert.
	if !e.broker.HasShellSubscribers() {
		return
	}
	ctx, cancel := newShellPublishContext()
	defer cancel()

	meta, err := e.nodeMeta(ctx)
	if err != nil {
		e.cfg.Logger.Warn("load node metadata for shell removal; forcing shell resync", "sessionId", sessionID, "seq", seq, "err", err)
		e.broker.InvalidateShell()
		return
	}
	e.broker.PublishShell(domain.ShellDelta{
		NodeID:     meta.NodeID,
		NodeEpoch:  meta.NodeEpoch,
		Seq:        seq,
		RemovedIDs: []string{sessionID},
	})
}

package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	defaultCloneStallTimeout     = 2 * time.Minute
	defaultCloneHardTimeout      = 15 * time.Minute
	defaultCloneJobRetentionTTL  = 5 * time.Minute
	defaultCloneProgressThrottle = 200 * time.Millisecond
	defaultCloneActivityThrottle = time.Second
	maxRetainedCloneJobs         = 10
	cloneSubBufSize              = 1
	cancelWaitTimeout            = 5 * time.Second
)

type cloneJobEntry struct {
	job             domain.ProjectCloneJob
	cancel          context.CancelFunc
	done            chan struct{}
	cancelled       bool
	cancelResult    domain.ProjectCloneJob
	lastBroadcastAt time.Time
}

type cloneJobSub struct {
	mgr     *cloneJobManager
	id      uint64
	initial []domain.ProjectCloneJob
	ch      chan []domain.ProjectCloneJob

	mu      sync.Mutex
	lastSeq uint64
	closed  bool
}

func (s *cloneJobSub) Initial() []domain.ProjectCloneJob {
	return cloneProjectCloneJobs(s.initial)
}

func (s *cloneJobSub) Events() <-chan []domain.ProjectCloneJob {
	return s.ch
}

func (s *cloneJobSub) Close() {
	s.mgr.unsubscribe(s)
}

func (s *cloneJobSub) sendLatest(seq uint64, jobs []domain.ProjectCloneJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || seq <= s.lastSeq {
		return
	}
	s.lastSeq = seq
	snap := cloneProjectCloneJobs(jobs)
	select {
	case s.ch <- snap:
		return
	default:
	}
	select {
	case <-s.ch:
	default:
	}
	select {
	case s.ch <- snap:
	default:
	}
}

func (s *cloneJobSub) closeChannel() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
	s.mu.Unlock()
}

type cloneJobManager struct {
	ins *Inspector

	mu         sync.Mutex
	closed     bool
	jobs       map[string]*cloneJobEntry
	order      []string
	subs       map[uint64]*cloneJobSub
	nextSubID  uint64
	snapSeq    uint64
	pruneTimer *time.Timer
}

func newCloneJobManager(ins *Inspector) *cloneJobManager {
	return &cloneJobManager{
		ins:  ins,
		jobs: make(map[string]*cloneJobEntry),
		subs: make(map[uint64]*cloneJobSub),
	}
}

func (i *Inspector) getCloneJobs() *cloneJobManager {
	i.cloneMu.Lock()
	defer i.cloneMu.Unlock()
	if i.cloneJobs == nil {
		i.cloneJobs = newCloneJobManager(i)
	}
	return i.cloneJobs
}

func (i *Inspector) nowUTC() time.Time {
	if i != nil && i.clock != nil {
		return i.clock().UTC()
	}
	return time.Now().UTC()
}

func (i *Inspector) effectiveCloneTimeouts() (stallTimeout, hardTimeout time.Duration) {
	stallTimeout = i.cloneStallTimeout
	if stallTimeout <= 0 {
		stallTimeout = defaultCloneStallTimeout
	}
	hardTimeout = i.cloneHardTimeout
	if hardTimeout <= 0 {
		hardTimeout = defaultCloneHardTimeout
	}
	if hardTimeout < stallTimeout {
		hardTimeout = stallTimeout
	}
	return stallTimeout, hardTimeout
}

func (i *Inspector) effectiveCloneRetentionTTL() time.Duration {
	if i.cloneRetentionTTL > 0 {
		return i.cloneRetentionTTL
	}
	return defaultCloneJobRetentionTTL
}

// StartCloneJob validates the clone target synchronously, then executes `git clone --progress`
// in the background owned by the node so closing a UI popover does not lose or abort it.
func (i *Inspector) StartCloneJob(ctx context.Context, req domain.CloneProjectRequest) (domain.ProjectCloneJob, error) {
	if err := ctx.Err(); err != nil {
		return domain.ProjectCloneJob{}, err
	}

	plan, err := i.prepareClonePlan(req)
	if err != nil {
		return domain.ProjectCloneJob{}, err
	}

	release, err := i.claimCloneDestination(plan.destPath)
	if err != nil {
		return domain.ProjectCloneJob{}, err
	}
	released := false
	releaseOnce := func() {
		if !released {
			released = true
			release()
		}
	}

	if err := checkDestinationFree(plan.destPath); err != nil {
		releaseOnce()
		return domain.ProjectCloneJob{}, err
	}

	stagingDir, err := os.MkdirTemp(plan.targetDir, ".zavod-clone-*")
	if err != nil {
		releaseOnce()
		return domain.ProjectCloneJob{}, sanitizeCloneError(mapRootError(err), "", plan.destPath)
	}

	mgr := i.getCloneJobs()
	now := i.nowUTC()
	jobCtx, cancel := context.WithCancel(context.Background())

	entry := &cloneJobEntry{
		job: domain.ProjectCloneJob{
			ID:          uuid.NewString(),
			URL:         plan.redactedURL,
			Destination: plan.destPath,
			FolderName:  plan.folderName,
			State:       domain.ProjectCloneStateRunning,
			Progress: &domain.ProjectCloneProgress{
				Phase: domain.ProjectClonePhaseConnecting,
			},
			StartedAt:      now,
			UpdatedAt:      now,
			LastActivityAt: now,
		},
		cancel:          cancel,
		done:            make(chan struct{}),
		lastBroadcastAt: now,
	}

	mgr.mu.Lock()
	if mgr.closed {
		mgr.mu.Unlock()
		cancel()
		_ = os.RemoveAll(stagingDir)
		releaseOnce()
		return domain.ProjectCloneJob{}, fmt.Errorf("%w: workspace inspector closed", domain.ErrConflict)
	}
	mgr.pruneExpiredLocked(now)
	mgr.removeTerminalByDestinationLocked(plan.destPath)
	mgr.jobs[entry.job.ID] = entry
	mgr.order = append([]string{entry.job.ID}, mgr.order...)
	initialJob := cloneProjectCloneJob(entry.job)
	seq, snap, subs := mgr.prepareBroadcastLocked()
	mgr.mu.Unlock()

	broadcastCloneSnapshot(subs, seq, snap)

	go mgr.runJob(jobCtx, entry, plan, stagingDir, releaseOnce)
	return initialJob, nil
}

// ListCloneJobs returns active and recently completed/failed clone jobs on this node.
func (i *Inspector) ListCloneJobs(ctx context.Context) ([]domain.ProjectCloneJob, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mgr := i.getCloneJobs()
	now := i.nowUTC()

	mgr.mu.Lock()
	pruned := mgr.pruneExpiredLocked(now)
	var (
		seq  uint64
		snap []domain.ProjectCloneJob
		subs []*cloneJobSub
	)
	if pruned {
		seq, snap, subs = mgr.prepareBroadcastLocked()
	} else {
		snap = mgr.snapshotLocked()
	}
	mgr.mu.Unlock()

	if pruned {
		broadcastCloneSnapshot(subs, seq, snap)
	}
	return snap, nil
}

// CancelCloneJob cancels a running clone job (killing its git subprocess group and removing
// staging files) or dismisses a finished/failed job from the recent list.
func (i *Inspector) CancelCloneJob(ctx context.Context, jobID string) (domain.ProjectCloneJob, error) {
	if err := ctx.Err(); err != nil {
		return domain.ProjectCloneJob{}, err
	}
	trimmedID := strings.TrimSpace(jobID)
	if trimmedID == "" {
		return domain.ProjectCloneJob{}, fmt.Errorf("%w: job id is required", domain.ErrBadRequest)
	}

	mgr := i.getCloneJobs()
	now := i.nowUTC()

	mgr.mu.Lock()
	mgr.pruneExpiredLocked(now)
	entry, ok := mgr.jobs[trimmedID]
	if !ok {
		mgr.mu.Unlock()
		return domain.ProjectCloneJob{}, fmt.Errorf("%w: clone job %q not found", domain.ErrNotFound, trimmedID)
	}

	if entry.job.State != domain.ProjectCloneStateRunning {
		dismissed := cloneProjectCloneJob(entry.job)
		mgr.removeJobLocked(trimmedID)
		mgr.schedulePruneLocked(now)
		seq, snap, subs := mgr.prepareBroadcastLocked()
		mgr.mu.Unlock()
		broadcastCloneSnapshot(subs, seq, snap)
		return dismissed, nil
	}

	entry.cancelled = true
	cancelFn := entry.cancel
	doneCh := entry.done
	fallback := cloneProjectCloneJob(entry.job)
	fallback.State = domain.ProjectCloneStateCancelled
	fallback.Error = ""
	fallback.UpdatedAt = now
	finishedAt := now
	fallback.FinishedAt = &finishedAt
	mgr.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}

	waitTimer := time.NewTimer(cancelWaitTimeout)
	defer waitTimer.Stop()
	select {
	case <-doneCh:
		mgr.mu.Lock()
		res := cloneProjectCloneJob(entry.cancelResult)
		mgr.mu.Unlock()
		if res.ID != "" {
			return res, nil
		}
		return fallback, nil
	case <-ctx.Done():
		return domain.ProjectCloneJob{}, ctx.Err()
	case <-waitTimer.C:
		return fallback, nil
	}
}

// SubscribeCloneJobs registers a live subscriber for node clone job snapshots.
func (i *Inspector) SubscribeCloneJobs(ctx context.Context) (domain.ProjectCloneSubscription, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	mgr := i.getCloneJobs()
	now := i.nowUTC()

	mgr.mu.Lock()
	if mgr.closed {
		mgr.mu.Unlock()
		return nil, fmt.Errorf("%w: workspace inspector closed", domain.ErrConflict)
	}
	mgr.pruneExpiredLocked(now)
	initial := mgr.snapshotLocked()
	mgr.nextSubID++
	sub := &cloneJobSub{
		mgr:     mgr,
		id:      mgr.nextSubID,
		initial: initial,
		ch:      make(chan []domain.ProjectCloneJob, cloneSubBufSize),
		lastSeq: mgr.snapSeq,
	}
	mgr.subs[sub.id] = sub
	mgr.mu.Unlock()

	return sub, nil
}

func (m *cloneJobManager) runJob(
	jobCtx context.Context,
	entry *cloneJobEntry,
	plan clonePlan,
	stagingDir string,
	releaseOnce func(),
) {
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(stagingDir)
		}
		releaseOnce()
		close(entry.done)
	}()

	stallTimeout, hardTimeout := m.ins.effectiveCloneTimeouts()
	runErr := m.ins.runGitCloneWithProgress(jobCtx, plan.cloneURL, stagingDir, cloneRunOptions{
		stallTimeout:    stallTimeout,
		hardTimeout:     hardTimeout,
		displayDestPath: plan.destPath,
		onActivity: func() {
			m.recordActivity(entry)
		},
		onProgress: func(prog domain.ProjectCloneProgress) {
			m.recordProgress(entry, prog)
		},
	})

	if runErr == nil {
		m.mu.Lock()
		cancelledBeforePublish := entry.cancelled || m.closed
		m.mu.Unlock()
		if cancelledBeforePublish {
			_ = os.RemoveAll(stagingDir)
			published = true
			releaseOnce()
			m.finishCancelled(entry)
			return
		}
		m.recordProgress(entry, domain.ProjectCloneProgress{
			Phase:   domain.ProjectClonePhaseFinalizing,
			Percent: intPtr(100),
		})
		projectEntry, pubErr := publishClonedStagingDir(stagingDir, plan.destPath)
		if pubErr == nil {
			published = true
			releaseOnce()
			m.finishCompleted(entry, projectEntry)
			return
		}
		runErr = pubErr
	}

	m.mu.Lock()
	cancelled := entry.cancelled || m.closed
	m.mu.Unlock()
	if cancelled {
		_ = os.RemoveAll(stagingDir)
		published = true // already cleaned before releasing lock
		releaseOnce()
		m.finishCancelled(entry)
		return
	}

	_ = os.RemoveAll(stagingDir)
	published = true
	releaseOnce()
	m.finishFailed(entry, formatAsyncCloneError(runErr))
}

func (m *cloneJobManager) recordActivity(entry *cloneJobEntry) {
	now := m.ins.nowUTC()
	m.mu.Lock()
	if entry.job.State != domain.ProjectCloneStateRunning || entry.cancelled {
		m.mu.Unlock()
		return
	}
	entry.job.LastActivityAt = now
	if now.Sub(entry.lastBroadcastAt) < defaultCloneActivityThrottle {
		m.mu.Unlock()
		return
	}
	entry.job.UpdatedAt = now
	entry.lastBroadcastAt = now
	seq, snap, subs := m.prepareBroadcastLocked()
	m.mu.Unlock()

	broadcastCloneSnapshot(subs, seq, snap)
}

func (m *cloneJobManager) recordProgress(entry *cloneJobEntry, prog domain.ProjectCloneProgress) {
	now := m.ins.nowUTC()
	m.mu.Lock()
	if entry.job.State != domain.ProjectCloneStateRunning || entry.cancelled {
		m.mu.Unlock()
		return
	}
	prevPhase := domain.ProjectClonePhase("")
	if entry.job.Progress != nil {
		prevPhase = entry.job.Progress.Phase
	}
	pCopy := cloneProjectCloneProgress(&prog)
	entry.job.Progress = pCopy
	entry.job.UpdatedAt = now
	entry.job.LastActivityAt = now

	phaseChanged := prevPhase != prog.Phase
	reached100 := prog.Percent != nil && *prog.Percent == 100
	if !phaseChanged && !reached100 && now.Sub(entry.lastBroadcastAt) < defaultCloneProgressThrottle {
		m.mu.Unlock()
		return
	}
	entry.lastBroadcastAt = now
	seq, snap, subs := m.prepareBroadcastLocked()
	m.mu.Unlock()

	broadcastCloneSnapshot(subs, seq, snap)
}

func (m *cloneJobManager) finishCompleted(entry *cloneJobEntry, project domain.ProjectCatalogEntry) {
	now := m.ins.nowUTC()
	m.mu.Lock()
	finished := now
	projCopy := project
	entry.job.State = domain.ProjectCloneStateCompleted
	entry.job.Progress = &domain.ProjectCloneProgress{
		Phase:   domain.ProjectClonePhaseFinalizing,
		Percent: intPtr(100),
	}
	entry.job.Project = &projCopy
	entry.job.Error = ""
	entry.job.UpdatedAt = now
	entry.job.LastActivityAt = now
	entry.job.FinishedAt = &finished
	entry.cancelResult = cloneProjectCloneJob(entry.job)
	m.pruneExpiredLocked(now)
	m.schedulePruneLocked(now)
	seq, snap, subs := m.prepareBroadcastLocked()
	m.mu.Unlock()

	broadcastCloneSnapshot(subs, seq, snap)
}

func (m *cloneJobManager) finishFailed(entry *cloneJobEntry, errMsg string) {
	now := m.ins.nowUTC()
	m.mu.Lock()
	if entry.cancelled || m.closed {
		m.mu.Unlock()
		m.finishCancelled(entry)
		return
	}
	finished := now
	entry.job.State = domain.ProjectCloneStateFailed
	entry.job.Error = errMsg
	entry.job.UpdatedAt = now
	entry.job.FinishedAt = &finished
	m.pruneExpiredLocked(now)
	m.schedulePruneLocked(now)
	seq, snap, subs := m.prepareBroadcastLocked()
	m.mu.Unlock()

	broadcastCloneSnapshot(subs, seq, snap)
}

func (m *cloneJobManager) finishCancelled(entry *cloneJobEntry) {
	now := m.ins.nowUTC()
	m.mu.Lock()
	finished := now
	res := cloneProjectCloneJob(entry.job)
	res.State = domain.ProjectCloneStateCancelled
	res.Error = ""
	res.UpdatedAt = now
	res.FinishedAt = &finished
	entry.cancelResult = res
	m.removeJobLocked(entry.job.ID)
	m.pruneExpiredLocked(now)
	m.schedulePruneLocked(now)
	seq, snap, subs := m.prepareBroadcastLocked()
	m.mu.Unlock()

	broadcastCloneSnapshot(subs, seq, snap)
}

func (m *cloneJobManager) unsubscribe(sub *cloneJobSub) {
	if sub == nil {
		return
	}
	m.mu.Lock()
	delete(m.subs, sub.id)
	m.mu.Unlock()
	sub.closeChannel()
}

func (m *cloneJobManager) close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	if m.pruneTimer != nil {
		m.pruneTimer.Stop()
		m.pruneTimer = nil
	}
	var cancels []context.CancelFunc
	var dones []chan struct{}
	for _, entry := range m.jobs {
		if entry.job.State == domain.ProjectCloneStateRunning {
			entry.cancelled = true
			if entry.cancel != nil {
				cancels = append(cancels, entry.cancel)
			}
			dones = append(dones, entry.done)
		}
	}
	subs := m.subscribersLocked()
	m.subs = make(map[uint64]*cloneJobSub)
	m.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	for _, sub := range subs {
		sub.closeChannel()
	}
	deadline := time.NewTimer(cancelWaitTimeout)
	defer deadline.Stop()
	for _, ch := range dones {
		select {
		case <-ch:
		case <-deadline.C:
			return
		}
	}
}

func (m *cloneJobManager) removeJobLocked(id string) {
	delete(m.jobs, id)
	m.order = slices.DeleteFunc(m.order, func(cur string) bool { return cur == id })
}

func (m *cloneJobManager) removeTerminalByDestinationLocked(destPath string) {
	for id, entry := range m.jobs {
		if entry.job.Destination == destPath && entry.job.State != domain.ProjectCloneStateRunning {
			m.removeJobLocked(id)
		}
	}
}

func (m *cloneJobManager) pruneExpiredLocked(now time.Time) bool {
	ttl := m.ins.effectiveCloneRetentionTTL()
	changed := false
	var terminalIDs []string
	for _, id := range m.order {
		entry, ok := m.jobs[id]
		if !ok {
			changed = true
			continue
		}
		if entry.job.State == domain.ProjectCloneStateRunning {
			continue
		}
		if entry.job.FinishedAt != nil && now.Sub(*entry.job.FinishedAt) >= ttl {
			delete(m.jobs, id)
			changed = true
			continue
		}
		terminalIDs = append(terminalIDs, id)
	}
	if len(terminalIDs) > maxRetainedCloneJobs {
		for _, id := range terminalIDs[maxRetainedCloneJobs:] {
			delete(m.jobs, id)
			changed = true
		}
	}
	if changed {
		m.order = slices.DeleteFunc(m.order, func(id string) bool {
			_, ok := m.jobs[id]
			return !ok
		})
	}
	return changed
}

func (m *cloneJobManager) schedulePruneLocked(now time.Time) {
	if m.pruneTimer != nil {
		m.pruneTimer.Stop()
		m.pruneTimer = nil
	}
	if m.closed {
		return
	}
	ttl := m.ins.effectiveCloneRetentionTTL()
	var nextDelay time.Duration
	hasTerminal := false
	for _, entry := range m.jobs {
		if entry.job.State == domain.ProjectCloneStateRunning || entry.job.FinishedAt == nil {
			continue
		}
		rem := ttl - now.Sub(*entry.job.FinishedAt)
		if rem < 0 {
			rem = 0
		}
		if !hasTerminal || rem < nextDelay {
			nextDelay = rem
			hasTerminal = true
		}
	}
	if !hasTerminal {
		return
	}
	m.pruneTimer = time.AfterFunc(nextDelay+10*time.Millisecond, func() {
		curNow := m.ins.nowUTC()
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		pruned := m.pruneExpiredLocked(curNow)
		m.schedulePruneLocked(curNow)
		var (
			seq  uint64
			snap []domain.ProjectCloneJob
			subs []*cloneJobSub
		)
		if pruned {
			seq, snap, subs = m.prepareBroadcastLocked()
		}
		m.mu.Unlock()
		if pruned {
			broadcastCloneSnapshot(subs, seq, snap)
		}
	})
}

func (m *cloneJobManager) prepareBroadcastLocked() (uint64, []domain.ProjectCloneJob, []*cloneJobSub) {
	m.snapSeq++
	return m.snapSeq, m.snapshotLocked(), m.subscribersLocked()
}

func (m *cloneJobManager) snapshotLocked() []domain.ProjectCloneJob {
	out := make([]domain.ProjectCloneJob, 0, len(m.order))
	for _, id := range m.order {
		if entry, ok := m.jobs[id]; ok {
			out = append(out, cloneProjectCloneJob(entry.job))
		}
	}
	return out
}

func (m *cloneJobManager) subscribersLocked() []*cloneJobSub {
	subs := make([]*cloneJobSub, 0, len(m.subs))
	for _, sub := range m.subs {
		subs = append(subs, sub)
	}
	return subs
}

func broadcastCloneSnapshot(subs []*cloneJobSub, seq uint64, snap []domain.ProjectCloneJob) {
	for _, sub := range subs {
		sub.sendLatest(seq, snap)
	}
}

func formatAsyncCloneError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	for _, sentinel := range []error{
		domain.ErrBadRequest,
		domain.ErrConflict,
		domain.ErrForbidden,
		domain.ErrNotFound,
	} {
		if errors.Is(err, sentinel) {
			prefix := sentinel.Error() + ": "
			if strings.HasPrefix(msg, prefix) {
				return strings.TrimSpace(strings.TrimPrefix(msg, prefix))
			}
		}
	}
	return msg
}

func intPtr(v int) *int {
	return &v
}

func cloneProjectCloneProgress(p *domain.ProjectCloneProgress) *domain.ProjectCloneProgress {
	if p == nil {
		return nil
	}
	cp := *p
	if p.Percent != nil {
		v := *p.Percent
		cp.Percent = &v
	}
	if p.ObjectsDone != nil {
		v := *p.ObjectsDone
		cp.ObjectsDone = &v
	}
	if p.ObjectsTotal != nil {
		v := *p.ObjectsTotal
		cp.ObjectsTotal = &v
	}
	return &cp
}

func cloneProjectCloneJob(j domain.ProjectCloneJob) domain.ProjectCloneJob {
	cp := j
	cp.Progress = cloneProjectCloneProgress(j.Progress)
	if j.Project != nil {
		p := *j.Project
		if j.Project.LastUsedAt != nil {
			t := *j.Project.LastUsedAt
			p.LastUsedAt = &t
		}
		cp.Project = &p
	}
	if j.FinishedAt != nil {
		t := *j.FinishedAt
		cp.FinishedAt = &t
	}
	return cp
}

func cloneProjectCloneJobs(jobs []domain.ProjectCloneJob) []domain.ProjectCloneJob {
	if len(jobs) == 0 {
		return []domain.ProjectCloneJob{}
	}
	out := make([]domain.ProjectCloneJob, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, cloneProjectCloneJob(j))
	}
	return out
}

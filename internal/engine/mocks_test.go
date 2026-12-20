package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type mockStore struct {
	mu sync.Mutex

	meta                        domain.NodeMeta
	seq                         int64
	sessions                    map[string]domain.Session
	projects                    map[string][]domain.ProjectRef
	streams                     map[string]domain.Stream
	events                      map[string][]domain.StreamEvent
	queue                       map[string][]domain.QueuedMessage
	dialogs                     map[string]domain.Dialog
	receipts                    map[string]domain.CommandReceipt
	attempts                    map[string]domain.DeliveryAttempt
	leases                      map[string]domain.RuntimeLease
	launchSeq                   int64
	queuePosSeq                 int64
	onReadEvents                func(sessionID string) // optional hook to inject concurrent publish during subscribe
	readEventsAfterErr          error                  // optional: inject error from ReadEventsAfter
	emitQueueMsgEvent           bool                   // optional: emit TurnID + MessageEvent from ClaimNextQueuedForDispatch
	clearQueueTurnID            bool                   // optional: leave TurnID empty to test AttemptID fallback
	emitQueueFinishTurnAndQueue bool                   // optional: emit both turn and queue events on FinishDelivery for queued items
	onClearRuntimeLease         func(sessionID string, launchID int64)
	onClaimQueued               func(ctx context.Context, sessionID string)
	onSetQueuePaused            func(ctx context.Context, sessionID string, paused bool) error
	onCompleteRootTurn          func(ctx context.Context, sessionID string, event domain.NewStreamEvent, nextStatus domain.SessionStatus, pauseQueue bool) error
	onDeleteQueued              func(sessionID, msgID string)
	onGetShellSession           func(ctx context.Context, nodeID, sessionID string) error
	onListShellSnapshot         func(ctx context.Context)
	nodeMetaErr                 error
}

func newMockStore(nodeID, epoch string) *mockStore {
	return &mockStore{
		meta:     domain.NodeMeta{NodeID: nodeID, NodeEpoch: epoch, CreatedAt: time.Now().UTC()},
		sessions: make(map[string]domain.Session),
		projects: make(map[string][]domain.ProjectRef),
		streams:  make(map[string]domain.Stream),
		events:   make(map[string][]domain.StreamEvent),
		queue:    make(map[string][]domain.QueuedMessage),
		dialogs:  make(map[string]domain.Dialog),
		receipts: make(map[string]domain.CommandReceipt),
		attempts: make(map[string]domain.DeliveryAttempt),
		leases:   make(map[string]domain.RuntimeLease),
	}
}

func (s *mockStore) CountActiveSessions(context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var count int
	for _, session := range s.sessions {
		if session.DeletedAt == nil {
			switch session.Status {
			case domain.SessionStatusRunning, domain.SessionStatusStopping, domain.SessionStatusWaitingInput:
				count++
			}
		}
	}
	return count, nil
}

func (s *mockStore) CountUpdateActivity(context.Context) (domain.UpdateActivity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var act domain.UpdateActivity
	for _, session := range s.sessions {
		if session.DeletedAt != nil {
			continue
		}
		switch session.Status {
		case domain.SessionStatusRunning:
			act.RunningSessions++
		case domain.SessionStatusWaitingInput:
			act.WaitingInputSessions++
		case domain.SessionStatusStopping:
			act.OtherBlockingSessions++
		}
	}
	return act, nil
}

func (s *mockStore) SessionHasPendingOrUncertainDelivery(_ context.Context, sessionID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, att := range s.attempts {
		if att.SessionID == sessionID && (att.State == domain.DeliveryStateDispatching || att.State == domain.DeliveryStateUncertain) {
			return true, nil
		}
	}
	for _, m := range s.queue[sessionID] {
		if m.State == domain.QueuedMessageStateDispatching || m.State == domain.QueuedMessageStateUncertain {
			return true, nil
		}
	}
	for _, d := range s.dialogs {
		if d.SessionID == sessionID && (d.State == domain.DialogStateAnswering || d.State == domain.DialogStateUncertain) {
			return true, nil
		}
	}
	return false, nil
}

func (s *mockStore) nextSeqLocked() int64 {
	s.seq++
	return s.seq
}

func (s *mockStore) appendEventLocked(sessionID, streamID, turnID string, kind domain.StreamEventKind, payload any) domain.StreamEvent {
	if streamID == "" || streamID == "root" {
		streamID = sessionID + ":root"
	}
	raw, _ := json.Marshal(payload)
	ev := domain.StreamEvent{
		Seq:         s.nextSeqLocked(),
		SessionID:   sessionID,
		StreamID:    streamID,
		TurnID:      turnID,
		Kind:        kind,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	}
	s.events[sessionID] = append(s.events[sessionID], ev)
	return ev
}

func (s *mockStore) NodeMeta(context.Context) (domain.NodeMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nodeMetaErr != nil {
		return domain.NodeMeta{}, s.nodeMetaErr
	}
	return s.meta, nil
}

func (s *mockStore) CreateSession(_ context.Context, cmd domain.CreateSessionCmd) (domain.CreateSessionResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	replay, err := s.lookupCreateReplayLocked(cmd.CommandID, cmd.BodyHash)
	if err != nil {
		return domain.CreateSessionResult{}, err
	}
	if replay != nil {
		return *replay, nil
	}

	now := time.Now().UTC()
	kind := cmd.Kind
	if kind == "" {
		kind = domain.SessionKindUser
	}
	sess := domain.Session{
		ID:              cmd.SessionID,
		Title:           cmd.Title,
		TitleManual:     cmd.TitleManual,
		Kind:            kind,
		ParentNodeID:    cmd.ParentNodeID,
		ParentSessionID: cmd.ParentSessionID,
		SubagentDepth:   cmd.SubagentDepth,
		Harness:         cmd.Harness,
		WorkspaceDir:    cmd.WorkspaceDir,
		ModelID:         cmd.ModelID,
		ThinkingLevel:   cmd.ThinkingLevel,
		ServiceTier:     cmd.ServiceTier,
		PermissionMode:  cmd.PermissionMode,
		Status:          domain.SessionStatusIdle,
		Task:            cmd.Task,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	s.sessions[sess.ID] = sess
	s.projects[sess.ID] = append([]domain.ProjectRef(nil), cmd.Projects...)
	s.streams[sess.ID+":root"] = domain.Stream{
		ID:        sess.ID + ":root",
		SessionID: sess.ID,
		Role:      domain.StreamRoleRoot,
		Harness:   sess.Harness,
		Status:    domain.StreamStatusRunning,
		StartedAt: now,
	}
	ev := s.appendEventLocked(sess.ID, "", "", domain.StreamEventKindSession, domain.SessionEventPayload{
		Kind:    domain.StreamEventKindSession,
		Action:  domain.SessionMutationUpdated,
		Session: &sess,
	})
	raw, _ := json.Marshal(sess)
	s.receipts[cmd.CommandID] = domain.CommandReceipt{
		CommandID:  cmd.CommandID,
		SessionID:  sess.ID,
		Operation:  "create_session",
		TargetID:   sess.ID,
		BodyHash:   cmd.BodyHash,
		ResultJSON: raw,
		CreatedAt:  now,
	}
	return domain.CreateSessionResult{CommandID: cmd.CommandID, Created: true, Session: sess, Event: &ev}, nil
}

func (s *mockStore) LookupCreateReplay(_ context.Context, commandID, bodyHash string) (*domain.CreateSessionResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookupCreateReplayLocked(commandID, bodyHash)
}

func (*mockStore) LookupCreateReceipt(context.Context, string) (string, error) {
	panic("mockStore.LookupCreateReceipt: unexpected call; use real store.Store")
}

func (s *mockStore) lookupCreateReplayLocked(commandID, bodyHash string) (*domain.CreateSessionResult, error) {
	r, ok := s.receipts[commandID]
	if !ok || r.Operation != "create_session" {
		return nil, nil
	}
	if r.BodyHash != bodyHash {
		return nil, domain.ErrConflict
	}
	sess, ok := s.sessions[r.SessionID]
	if !ok || sess.DeletedAt != nil {
		return nil, domain.ErrNotFound
	}
	return &domain.CreateSessionResult{CommandID: commandID, Session: sess}, nil
}

func (s *mockStore) GetSession(_ context.Context, sessionID string) (domain.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return domain.Session{}, domain.ErrNotFound
	}
	sess.HasUncertain = s.hasUncertainLocked(sessionID)
	return sess, nil
}

func (s *mockStore) hasUncertainLocked(sessionID string) bool {
	for _, a := range s.attempts {
		if a.SessionID == sessionID && a.State == domain.DeliveryStateUncertain {
			return true
		}
	}
	return false
}

func (s *mockStore) ListShellSnapshot(ctx context.Context) (domain.ShellSnapshot, error) {
	s.mu.Lock()
	hook := s.onListShellSnapshot
	items := make([]domain.SessionSummary, 0, len(s.sessions))
	for _, sess := range s.sessions {
		if sess.DeletedAt == nil && sess.Kind != domain.SessionKindSubagent {
			items = append(items, s.shellSessionLocked(s.meta.NodeID, sess))
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	snap := domain.ShellSnapshot{NodeID: s.meta.NodeID, NodeEpoch: s.meta.NodeEpoch, Seq: s.seq, Items: items}
	s.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	return snap, nil
}

func (s *mockStore) ListShellUpserts(ctx context.Context, nodeID, sessionID string) ([]domain.SessionSummary, error) {
	row, err := s.GetShellSession(ctx, nodeID, sessionID)
	if err != nil {
		return nil, err
	}
	return []domain.SessionSummary{row}, nil
}

func (s *mockStore) GetShellSession(ctx context.Context, nodeID, sessionID string) (domain.SessionSummary, error) {
	s.mu.Lock()
	hook := s.onGetShellSession
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, nodeID, sessionID); err != nil {
			return domain.SessionSummary{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.DeletedAt != nil {
		return domain.SessionSummary{}, domain.ErrNotFound
	}
	return s.shellSessionLocked(nodeID, sess), nil
}

func (s *mockStore) archivePolicyLocked(sess domain.Session) domain.ArchivePolicy {
	var revision int64
	if evs := s.events[sess.ID]; len(evs) > 0 {
		revision = evs[len(evs)-1].Seq
	}
	var hasLiveDialog, hasDispatching, hasQueued, hasNonRunnable bool
	for _, d := range s.dialogs {
		if d.SessionID == sess.ID && (d.State == domain.DialogStatePending || d.State == domain.DialogStateAnswering) {
			hasLiveDialog = true
			break
		}
	}
	for _, a := range s.attempts {
		if a.SessionID == sess.ID && a.State == domain.DeliveryStateDispatching {
			hasDispatching = true
			break
		}
	}
	for _, m := range s.queue[sess.ID] {
		switch m.State {
		case domain.QueuedMessageStateQueued:
			hasQueued = true
		case domain.QueuedMessageStatePaused, domain.QueuedMessageStateBlocked,
			domain.QueuedMessageStateOversized, domain.QueuedMessageStateUncertain:
			hasNonRunnable = true
		}
	}
	hasRunningSubagent := false
	for _, st := range s.streams {
		if st.SessionID == sess.ID && st.Role == domain.StreamRoleSubagent && st.Status == domain.StreamStatusRunning {
			hasRunningSubagent = true
			break
		}
	}
	return domain.EvaluateArchivePolicy(domain.ArchivePolicyInput{
		Revision:            revision,
		Status:              sess.Status,
		QueuePaused:         sess.QueuePaused,
		HasUncertain:        s.hasUncertainLocked(sess.ID),
		HasLiveDialog:       hasLiveDialog,
		HasDispatching:      hasDispatching,
		HasQueuedMessage:    hasQueued,
		HasNonRunnableQueue: hasNonRunnable,
		HasRunningSubagent:  hasRunningSubagent,
	})
}

func (s *mockStore) shellSessionLocked(nodeID string, sess domain.Session) domain.SessionSummary {
	pendingDialogs := 0
	for _, d := range s.dialogs {
		if d.SessionID == sess.ID && d.State == domain.DialogStatePending {
			pendingDialogs++
		}
	}
	policy := s.archivePolicyLocked(sess)
	return domain.SessionSummary{
		ID:                  sess.ID,
		NodeID:              nodeID,
		Title:               sess.Title,
		Kind:                sess.Kind,
		ParentSessionID:     sess.ParentSessionID,
		Harness:             sess.Harness,
		Status:              sess.Status,
		QueuePaused:         sess.QueuePaused,
		HasUncertain:        s.hasUncertainLocked(sess.ID),
		PendingDialogsCount: pendingDialogs,
		QueuedCount:         len(s.queue[sess.ID]),
		ArchivedAt:          sess.ArchivedAt,
		Archive:             &policy,
		CreatedAt:           sess.CreatedAt,
		UpdatedAt:           sess.UpdatedAt,
	}
}

func (s *mockStore) PatchSession(_ context.Context, cmd domain.PatchSessionCmd) (domain.Session, domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[cmd.SessionID]
	if !ok {
		return domain.Session{}, domain.StreamEvent{}, domain.ErrNotFound
	}
	if cmd.Title != nil {
		sess.Title = *cmd.Title
		sess.TitleManual = true
	}
	if cmd.ModelID != nil {
		sess.ModelID = *cmd.ModelID
	}
	if cmd.ThinkingLevel != nil {
		sess.ThinkingLevel = *cmd.ThinkingLevel
	}
	if cmd.ServiceTier != nil {
		sess.ServiceTier = *cmd.ServiceTier
	}
	if cmd.PermissionMode != nil {
		sess.PermissionMode = *cmd.PermissionMode
	}
	if cmd.TaskPatch != nil {
		sess.Task = cmd.TaskPatch.Task
	}
	if cmd.GuardedArchive != nil {
		policy := s.archivePolicyLocked(sess)
		if policy.Revision != cmd.GuardedArchive.ExpectedRevision {
			return domain.Session{}, domain.StreamEvent{}, domain.ErrConflict
		}
		if cmd.GuardedArchive.Action == domain.GuardedArchiveActionHide {
			if policy.BlockedBy != "" || (policy.RequiresConfirmation && !cmd.GuardedArchive.Confirm) {
				return domain.Session{}, domain.StreamEvent{}, domain.ErrConflict
			}
			if sess.ArchivedAt == nil {
				now := time.Now().UTC()
				sess.ArchivedAt = &now
			}
		} else {
			sess.ArchivedAt = nil
		}
	} else if cmd.Archived != nil {
		if *cmd.Archived {
			now := time.Now().UTC()
			sess.ArchivedAt = &now
		} else {
			sess.ArchivedAt = nil
		}
	}
	sess.UpdatedAt = time.Now().UTC()
	s.sessions[sess.ID] = sess
	ev := s.appendEventLocked(sess.ID, "", "", domain.StreamEventKindSession, domain.SessionEventPayload{
		Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated, Session: &sess,
	})
	if cmd.MutatesArchive() {
		rev := ev.Seq
		sess.ArchiveRevision = &rev
	}
	return sess, ev, nil
}

func (s *mockStore) UpdateSessionRuntime(ctx context.Context, sessionID string, status domain.SessionStatus, nativeSessionID *string) (domain.Session, domain.StreamEvent, error) {
	if err := ctx.Err(); err != nil {
		return domain.Session{}, domain.StreamEvent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return domain.Session{}, domain.StreamEvent{}, domain.ErrNotFound
	}
	sess.Status = status
	if nativeSessionID != nil {
		sess.NativeSessionID = *nativeSessionID
	}
	sess.UpdatedAt = time.Now().UTC()
	s.sessions[sessionID] = sess
	ev := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindSession, domain.SessionEventPayload{
		Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated, Session: &sess,
	})
	return sess, ev, nil
}

func (s *mockStore) DeleteSession(_ context.Context, sessionID string) (domain.DeleteResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return domain.DeleteResult{}, domain.ErrNotFound
	}
	delete(s.sessions, sessionID)
	delete(s.projects, sessionID)
	delete(s.events, sessionID)
	delete(s.queue, sessionID)
	for id, d := range s.dialogs {
		if d.SessionID == sessionID {
			delete(s.dialogs, id)
		}
	}
	for id, a := range s.attempts {
		if a.SessionID == sessionID {
			delete(s.attempts, id)
		}
	}
	return domain.DeleteResult{SessionID: sessionID, Kind: sess.Kind, Deleted: true, Seq: s.nextSeqLocked()}, nil
}

func (s *mockStore) ReserveLaunch(_ context.Context, sessionID string) (domain.LaunchReservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return domain.LaunchReservation{}, domain.ErrNotFound
	}
	s.launchSeq++
	sess.ActiveLaunchID = s.launchSeq
	s.sessions[sessionID] = sess
	return domain.LaunchReservation{SessionID: sessionID, LaunchAttemptID: s.launchSeq}, nil
}

func (s *mockStore) RecordRuntimeLease(_ context.Context, res domain.LaunchReservation, lease domain.RuntimeLease) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[res.SessionID]
	if !ok || sess.DeletedAt != nil || sess.ActiveLaunchID != res.LaunchAttemptID {
		return false, nil
	}
	s.leases[res.SessionID] = lease
	return true, nil
}

func (s *mockStore) RevokeLaunch(_ context.Context, sessionID string, dialogIDs []string, pauseQueue bool) ([]domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	s.launchSeq++
	sess.ActiveLaunchID = -s.launchSeq // revoked
	sess.QueuePaused = sess.QueuePaused || pauseQueue
	sess.Status = domain.SessionStatusStopping
	sess.UpdatedAt = time.Now().UTC()
	s.sessions[sessionID] = sess
	var events []domain.StreamEvent
	for _, id := range dialogIDs {
		event, _ := s.cancelDialogLocked(id)
		if event.SessionID != "" {
			events = append(events, event)
		}
	}
	ev := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
		Kind: domain.StreamEventKindQueue, Action: domain.QueueActionPaused, QueuePaused: sess.QueuePaused,
	})
	return append(events, ev), nil
}

func (s *mockStore) FinalizeRuntime(ctx context.Context, req domain.RuntimeFinalization) ([]domain.StreamEvent, error) {
	if req.ConfirmedLaunch > 0 {
		if err := s.ClearRuntimeLease(ctx, req.SessionID, req.ConfirmedLaunch); err != nil {
			return nil, err
		}
	}
	var events []domain.StreamEvent
	for _, id := range req.DialogIDs {
		event, err := s.CancelDialog(ctx, id)
		if err != nil {
			return nil, err
		}
		if event.SessionID != "" {
			events = append(events, event)
		}
	}
	if req.Terminal != nil {
		terminal, err := s.AppendEvents(ctx, req.SessionID, []domain.NewStreamEvent{*req.Terminal})
		if err != nil {
			return nil, err
		}
		events = append(events, terminal...)
	}
	if req.Status != "" {
		_, event, err := s.UpdateSessionRuntime(ctx, req.SessionID, req.Status, nil)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, nil
}

func (s *mockStore) CompleteRootTurn(
	ctx context.Context,
	sessionID string,
	event domain.NewStreamEvent,
	nextStatus domain.SessionStatus,
	pauseQueue bool,
) (domain.Session, []domain.StreamEvent, error) {
	if err := ctx.Err(); err != nil {
		return domain.Session{}, nil, err
	}
	s.mu.Lock()
	completeHook := s.onCompleteRootTurn
	pauseHook := s.onSetQueuePaused
	s.mu.Unlock()
	if completeHook != nil {
		if err := completeHook(ctx, sessionID, event, nextStatus, pauseQueue); err != nil {
			return domain.Session{}, nil, err
		}
	}
	if pauseQueue && pauseHook != nil {
		if err := pauseHook(ctx, sessionID, true); err != nil {
			return domain.Session{}, nil, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return domain.Session{}, nil, domain.ErrNotFound
	}
	var events []domain.StreamEvent
	if pauseQueue {
		pauseEv, err := s.setQueuePausedLocked(sessionID, true)
		if err != nil {
			return domain.Session{}, nil, err
		}
		events = append(events, pauseEv)
		sess = s.sessions[sessionID]
	}
	streamID := event.StreamID
	if streamID == "" || streamID == "root" {
		streamID = sessionID + ":root"
	}
	turnEv := domain.StreamEvent{
		Seq:         s.nextSeqLocked(),
		SessionID:   sessionID,
		StreamID:    streamID,
		TurnID:      event.TurnID,
		Kind:        event.Kind,
		PayloadJSON: event.PayloadJSON,
		CreatedAt:   event.CreatedAt,
	}
	s.events[sessionID] = append(s.events[sessionID], turnEv)
	events = append(events, turnEv)

	sess.Status = nextStatus
	sess.UpdatedAt = time.Now().UTC()
	s.sessions[sessionID] = sess
	sessEv := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindSession, domain.SessionEventPayload{
		Kind: domain.StreamEventKindSession, Action: domain.SessionMutationUpdated, Session: &sess,
	})
	events = append(events, sessEv)
	return sess, events, nil
}

func (s *mockStore) ClearRuntimeLease(_ context.Context, sessionID string, launchID int64) error {
	s.mu.Lock()
	cb := s.onClearRuntimeLease
	if l, ok := s.leases[sessionID]; ok && (launchID == 0 || l.LaunchAttemptID == launchID) {
		delete(s.leases, sessionID)
	}
	s.mu.Unlock()
	if cb != nil {
		cb(sessionID, launchID)
	}
	return nil
}

func (s *mockStore) ListStaleLeases(context.Context) ([]domain.RuntimeLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.RuntimeLease, 0, len(s.leases))
	for _, l := range s.leases {
		out = append(out, l)
	}
	return out, nil
}

func (s *mockStore) LookupInputReplay(_ context.Context, cmd domain.SubmitInputCmd, bodyHash string) (*domain.SubmitInputResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	receipt, ok := s.receipts[cmd.CommandID]
	if !ok || receipt.TargetID != cmd.SessionID || (receipt.Operation != "submit_input" && receipt.Operation != "enqueue_message") {
		return nil, nil
	}
	if receipt.BodyHash != bodyHash || (receipt.Operation == "enqueue_message") != (cmd.Mode == domain.InputModeQueue) {
		return nil, &domain.ConflictError{
			Reason:  domain.ConflictReasonIdempotencyKeyConflict,
			Message: "body hash mismatch",
		}
	}
	result := &domain.SubmitInputResult{
		CommandID: cmd.CommandID, Mode: cmd.Mode, Accepted: true, Replayed: true,
	}
	if cmd.Mode == domain.InputModeQueue {
		var message domain.QueuedMessage
		if err := json.Unmarshal(receipt.ResultJSON, &message); err != nil {
			return nil, err
		}
		result.QueuedMessage = &message
	} else {
		var saved domain.DeliveryAttempt
		if err := json.Unmarshal(receipt.ResultJSON, &saved); err != nil {
			return nil, err
		}
		attempt := s.attempts[saved.AttemptID]
		result.DeliveryAttemptID = attempt.AttemptID
		result.DeliveryState = attempt.State
	}
	return result, nil
}

func (*mockStore) LookupInputReceipt(context.Context, string, string) (domain.InputReceipt, error) {
	panic("mockStore.LookupInputReceipt: unexpected call; use real store.Store")
}

func (s *mockStore) BeginDirectInput(_ context.Context, req domain.BeginDirectInputReq) (domain.DirectInputLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[req.SessionID]; !ok {
		return domain.DirectInputLease{}, domain.ErrNotFound
	}
	if req.WakeStreamID != "" && req.WakeToken != "" {
		if st, ok := s.streams[req.WakeStreamID]; ok && st.SessionID == req.SessionID && st.WakeDeliveredTurnID == req.WakeToken {
			return domain.DirectInputLease{WakeAlreadyDelivered: true}, nil
		}
	}
	if r, ok := s.receipts[req.CommandID]; ok {
		if r.BodyHash != req.BodyHash {
			return domain.DirectInputLease{}, &domain.ConflictError{
				Reason:  domain.ConflictReasonIdempotencyKeyConflict,
				Message: "body hash mismatch",
			}
		}
		var saved domain.DeliveryAttempt
		if err := json.Unmarshal(r.ResultJSON, &saved); err != nil {
			return domain.DirectInputLease{}, err
		}
		return domain.DirectInputLease{Replayed: true, Receipt: r, Attempt: s.attempts[saved.AttemptID]}, nil
	}
	text := req.Text
	effectiveOrigin := req.Origin
	attachments := req.Attachments
	var (
		queueMessageID string
		queueEv        *domain.StreamEvent
	)
	if req.QueuedMessage != nil {
		if req.Mode != domain.InputModeSteer {
			return domain.DirectInputLease{}, domain.ErrBadRequest
		}
		items := s.queue[req.SessionID]
		idx := -1
		for i := range items {
			if items[i].ID == req.QueuedMessage.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return domain.DirectInputLease{}, domain.ErrNotFound
		}
		msg := items[idx]
		if msg.State != domain.QueuedMessageStateQueued && msg.State != domain.QueuedMessageStatePaused {
			return domain.DirectInputLease{}, domain.ErrConflict
		}
		if msg.Version != req.QueuedMessage.Version {
			return domain.DirectInputLease{}, domain.ErrConflict
		}
		for _, att := range s.attempts {
			if att.SessionID == req.SessionID && att.SourceKind == domain.DeliverySourceQueue && att.SourceID == msg.ID &&
				(att.State == domain.DeliveryStateDispatching || att.State == domain.DeliveryStateUncertain) {
				return domain.DirectInputLease{}, domain.ErrConflict
			}
		}
		s.queue[req.SessionID] = append(items[:idx], items[idx+1:]...)
		text = msg.Text
		if effectiveOrigin == "" {
			effectiveOrigin = msg.Origin
		}
		attachments = msg.Attachments
		queueMessageID = msg.ID
		qEv := s.appendEventLocked(req.SessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind:        domain.StreamEventKindQueue,
			Action:      domain.QueueActionDeleted,
			QueuePaused: s.sessions[req.SessionID].QueuePaused,
			MessageID:   msg.ID,
		})
		queueEv = &qEv
	}
	if req.QueuedMessage == nil && req.Mode == domain.InputModeSend && effectiveOrigin == "" {
		sess := s.sessions[req.SessionID]
		if sess.QueuePaused && len(s.queue[req.SessionID]) == 0 {
			sess.QueuePaused = false
			s.sessions[req.SessionID] = sess
			qEv := s.appendEventLocked(req.SessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
				Kind:        domain.StreamEventKindQueue,
				Action:      domain.QueueActionResumed,
				QueuePaused: false,
			})
			queueEv = &qEv
		}
	}
	now := time.Now().UTC()
	att := domain.DeliveryAttempt{
		AttemptID:     req.AttemptID,
		SessionID:     req.SessionID,
		SourceKind:    domain.DeliverySourceInput,
		SourceID:      req.CommandID,
		SourceVersion: 1,
		State:         domain.DeliveryStateDispatching,
		CreatedAt:     now,
	}
	s.attempts[att.AttemptID] = att
	ev := s.appendEventLocked(req.SessionID, req.StreamID, req.TurnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: text, Origin: effectiveOrigin,
		Attachments: attachments, DeliveryAttemptID: att.AttemptID, DeliveryState: att.State,
		InputMode: req.Mode, CommandID: req.CommandID, QueueMessageID: queueMessageID,
	})
	raw, _ := json.Marshal(att)
	rec := domain.CommandReceipt{
		CommandID: req.CommandID, SessionID: req.SessionID, Operation: "submit_input",
		TargetID: req.SessionID, BodyHash: req.BodyHash, ResultJSON: raw, CreatedAt: now,
	}
	s.receipts[req.CommandID] = rec
	if req.WakeStreamID != "" && req.WakeToken != "" {
		if st, ok := s.streams[req.WakeStreamID]; ok && st.SessionID == req.SessionID {
			st.WakeDeliveredTurnID = req.WakeToken
			s.streams[req.WakeStreamID] = st
		}
	}
	return domain.DirectInputLease{Replayed: false, Receipt: rec, Attempt: att, Event: &ev, QueueEvent: queueEv}, nil
}

func (s *mockStore) FinishDelivery(ctx context.Context, attemptID string, state domain.DeliveryState, errCode string) ([]domain.StreamEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	att, ok := s.attempts[attemptID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	now := time.Now().UTC()
	att.State = state
	att.ErrorCode = errCode
	att.FinishedAt = &now
	s.attempts[attemptID] = att

	if att.SourceKind == domain.DeliverySourceQueue {
		items := s.queue[att.SessionID]
		sess := s.sessions[att.SessionID]
		var queueAction domain.QueueAction
		var updatedMsg *domain.QueuedMessage
		for i := range items {
			if items[i].ID != att.SourceID {
				continue
			}
			switch state {
			case domain.DeliveryStateDelivered:
				items = append(items[:i], items[i+1:]...)
				queueAction = domain.QueueActionDeleted
			case domain.DeliveryStateUncertain:
				items[i].State = domain.QueuedMessageStateUncertain
				m := items[i]
				updatedMsg = &m
				queueAction = domain.QueueActionUpdated
			case domain.DeliveryStateNotSent:
				switch {
				case errCode == domain.DeliveryErrorAttachmentVerificationFailed:
					items[i].State = domain.QueuedMessageStateBlocked
				case errCode == domain.DeliveryErrorPayloadTooLarge:
					items[i].State = domain.QueuedMessageStateOversized
				case sess.QueuePaused:
					items[i].State = domain.QueuedMessageStatePaused
				default:
					items[i].State = domain.QueuedMessageStateQueued
				}
				m := items[i]
				updatedMsg = &m
				queueAction = domain.QueueActionUpdated
			}
			s.queue[att.SessionID] = items
			break
		}
		if s.emitQueueFinishTurnAndQueue {
			turnStatus := domain.TurnStatusStarted
			switch state {
			case domain.DeliveryStateNotSent:
				turnStatus = domain.TurnStatusInterrupted
			case domain.DeliveryStateUncertain:
				turnStatus = domain.TurnStatusUncertain
			}
			turnEv := s.appendEventLocked(att.SessionID, "", "qturn-"+att.SourceID, domain.StreamEventKindTurn, domain.TurnEventPayload{
				Kind: domain.StreamEventKindTurn, Status: turnStatus, DeliveryAttemptID: attemptID, DeliveryState: state, ErrorCode: errCode,
			})
			queueEv := s.appendEventLocked(att.SessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
				Kind: domain.StreamEventKindQueue, Action: queueAction, QueuePaused: sess.QueuePaused, Message: updatedMsg, MessageID: att.SourceID,
			})
			return []domain.StreamEvent{turnEv, queueEv}, nil
		}
	}

	ev := s.appendEventLocked(att.SessionID, "", "", domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, DeliveryAttemptID: attemptID, DeliveryState: state, ErrorCode: errCode,
	})
	return []domain.StreamEvent{ev}, nil
}

func (s *mockStore) MarkInflightUncertain(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var count int64
	for id, att := range s.attempts {
		if att.State == domain.DeliveryStateDispatching {
			att.State = domain.DeliveryStateUncertain
			s.attempts[id] = att
			count++
		}
	}
	for sid, items := range s.queue {
		for i := range items {
			if items[i].State == domain.QueuedMessageStateDispatching {
				items[i].State = domain.QueuedMessageStateUncertain
				count++
			}
		}
		s.queue[sid] = items
	}
	for id, d := range s.dialogs {
		if d.State == domain.DialogStateAnswering {
			d.State = domain.DialogStateUncertain
			s.dialogs[id] = d
			count++
		}
	}
	for sid, sess := range s.sessions {
		if sess.Status == domain.SessionStatusRunning || sess.Status == domain.SessionStatusStopping {
			sess.Status = domain.SessionStatusInterrupted
			s.sessions[sid] = sess
		}
	}
	return count, nil
}

func (s *mockStore) EnqueueMessage(_ context.Context, cmd domain.EnqueueCmd) (domain.QueuedMessage, *domain.CommandReceipt, *domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[cmd.SessionID]; !ok {
		return domain.QueuedMessage{}, nil, nil, domain.ErrNotFound
	}
	if r, ok := s.receipts[cmd.CommandID]; ok {
		if r.BodyHash != cmd.BodyHash {
			return domain.QueuedMessage{}, nil, nil, domain.ErrConflict
		}
		var orig domain.QueuedMessage
		_ = json.Unmarshal(r.ResultJSON, &orig)
		cp := r
		return orig, &cp, nil, nil
	}
	now := time.Now().UTC()
	s.queuePosSeq++
	msg := domain.QueuedMessage{
		ID: cmd.MessageID, SessionID: cmd.SessionID, Position: s.queuePosSeq,
		IntakeCommandID: cmd.CommandID, Version: 1, Text: cmd.Text,
		Attachments: cmd.Attachments, State: domain.QueuedMessageStateQueued,
		CreatedAt: now, UpdatedAt: now,
	}
	s.queue[cmd.SessionID] = append(s.queue[cmd.SessionID], msg)
	raw, _ := json.Marshal(msg)
	rec := domain.CommandReceipt{
		CommandID: cmd.CommandID, SessionID: cmd.SessionID, Operation: "enqueue_message",
		TargetID: cmd.SessionID, BodyHash: cmd.BodyHash, ResultJSON: raw, CreatedAt: now,
	}
	s.receipts[cmd.CommandID] = rec
	ev := s.appendEventLocked(cmd.SessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
		Kind: domain.StreamEventKindQueue, Action: domain.QueueActionEnqueued,
		QueuePaused: s.sessions[cmd.SessionID].QueuePaused, Message: &msg, MessageID: msg.ID,
	})
	return msg, &rec, &ev, nil
}

func (s *mockStore) GetQueuedMessage(_ context.Context, sessionID, msgID string) (domain.QueuedMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, msg := range s.queue[sessionID] {
		if msg.ID == msgID {
			return msg, nil
		}
	}
	return domain.QueuedMessage{}, domain.ErrNotFound
}

func (s *mockStore) UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (domain.QueuedMessage, domain.StreamEvent, error) {
	return s.updateQueuedMessage(ctx, sessionID, msgID, nil, text)
}

func (s *mockStore) UpdateQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64, text string) (domain.QueuedMessage, domain.StreamEvent, error) {
	if expectedVersion < 1 {
		return domain.QueuedMessage{}, domain.StreamEvent{}, domain.ErrBadRequest
	}
	return s.updateQueuedMessage(ctx, sessionID, msgID, &expectedVersion, text)
}

func (s *mockStore) updateQueuedMessage(_ context.Context, sessionID, msgID string, expectedVersion *int64, text string) (domain.QueuedMessage, domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.queue[sessionID]
	for i := range items {
		if items[i].ID == msgID {
			state := items[i].State
			if state != domain.QueuedMessageStateQueued && state != domain.QueuedMessageStatePaused && state != domain.QueuedMessageStateOversized {
				return domain.QueuedMessage{}, domain.StreamEvent{}, domain.ErrConflict
			}
			if expectedVersion != nil && items[i].Version != *expectedVersion {
				return domain.QueuedMessage{}, domain.StreamEvent{}, domain.ErrConflict
			}
			if items[i].State == domain.QueuedMessageStateOversized {
				items[i].State = domain.QueuedMessageStateQueued
				if s.sessions[sessionID].QueuePaused {
					items[i].State = domain.QueuedMessageStatePaused
				}
			}
			items[i].Text = text
			items[i].Version++
			items[i].UpdatedAt = time.Now().UTC()
			s.queue[sessionID] = items
			msg := items[i]
			ev := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
				Kind: domain.StreamEventKindQueue, Action: domain.QueueActionUpdated,
				QueuePaused: s.sessions[sessionID].QueuePaused, Message: &msg, MessageID: msg.ID,
			})
			return msg, ev, nil
		}
	}
	return domain.QueuedMessage{}, domain.StreamEvent{}, domain.ErrNotFound
}

func (s *mockStore) DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) (domain.StreamEvent, error) {
	return s.deleteQueuedMessage(ctx, sessionID, msgID, nil)
}

func (s *mockStore) DeleteQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64) (domain.StreamEvent, error) {
	if expectedVersion < 1 {
		return domain.StreamEvent{}, domain.ErrBadRequest
	}
	return s.deleteQueuedMessage(ctx, sessionID, msgID, &expectedVersion)
}

func (s *mockStore) deleteQueuedMessage(_ context.Context, sessionID, msgID string, expectedVersion *int64) (domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.queue[sessionID]
	for i := range items {
		if items[i].ID == msgID {
			if items[i].State == domain.QueuedMessageStateDispatching {
				return domain.StreamEvent{}, domain.ErrConflict
			}
			if expectedVersion != nil && items[i].Version != *expectedVersion {
				return domain.StreamEvent{}, domain.ErrConflict
			}
			s.queue[sessionID] = append(items[:i], items[i+1:]...)
			ev := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
				Kind: domain.StreamEventKindQueue, Action: domain.QueueActionDeleted,
				QueuePaused: s.sessions[sessionID].QueuePaused, MessageID: msgID,
			})
			hook := s.onDeleteQueued
			if hook != nil {
				hook(sessionID, msgID)
			}
			return ev, nil
		}
	}
	return domain.StreamEvent{}, domain.ErrNotFound
}

func (s *mockStore) SetQueuePaused(ctx context.Context, sessionID string, paused bool) (domain.StreamEvent, error) {
	s.mu.Lock()
	hook := s.onSetQueuePaused
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, sessionID, paused); err != nil {
			return domain.StreamEvent{}, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setQueuePausedLocked(sessionID, paused)
}

func (s *mockStore) ResumeQueueGuarded(_ context.Context, cmd domain.ResumeQueueGuardedCmd) (domain.StreamEvent, error) {
	if err := cmd.Validate(); err != nil {
		return domain.StreamEvent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.meta.NodeEpoch == "" || cmd.NodeEpoch != s.meta.NodeEpoch {
		return domain.StreamEvent{}, domain.ErrConflict
	}
	sess, ok := s.sessions[cmd.SessionID]
	if !ok {
		return domain.StreamEvent{}, domain.ErrNotFound
	}
	if cmd.Seq > s.seq {
		return domain.StreamEvent{}, domain.ErrConflict
	}
	if !sess.QueuePaused {
		return domain.StreamEvent{}, domain.ErrConflict
	}
	for _, ev := range s.events[cmd.SessionID] {
		if ev.Seq > cmd.Seq && (ev.Kind == domain.StreamEventKindSession || ev.Kind == domain.StreamEventKindQueue) {
			return domain.StreamEvent{}, domain.ErrConflict
		}
	}
	return s.setQueuePausedLocked(cmd.SessionID, false)
}

func (s *mockStore) setQueuePausedLocked(sessionID string, paused bool) (domain.StreamEvent, error) {
	sess, ok := s.sessions[sessionID]
	if !ok {
		return domain.StreamEvent{}, domain.ErrNotFound
	}
	sess.QueuePaused = paused
	s.sessions[sessionID] = sess
	if !paused {
		items := s.queue[sessionID]
		for i := range items {
			if items[i].State == domain.QueuedMessageStatePaused {
				items[i].State = domain.QueuedMessageStateQueued
			}
		}
		s.queue[sessionID] = items
	}
	action := domain.QueueActionResumed
	if paused {
		action = domain.QueueActionPaused
	}
	ev := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
		Kind: domain.StreamEventKindQueue, Action: action, QueuePaused: paused,
	})
	return ev, nil
}

func (s *mockStore) ClaimNextQueuedForDispatch(ctx context.Context, sessionID string) (*domain.QueuedDispatchLease, error) {
	s.mu.Lock()
	hook := s.onClaimQueued
	s.mu.Unlock()
	if hook != nil {
		hook(ctx, sessionID)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	if sess.QueuePaused {
		return nil, nil
	}
	items := s.queue[sessionID]
	for i := range items {
		if items[i].State != domain.QueuedMessageStateQueued {
			continue
		}
		items[i].State = domain.QueuedMessageStateDispatching
		s.queue[sessionID] = items
		msg := items[i]
		attID := "qatt-" + msg.ID
		s.attempts[attID] = domain.DeliveryAttempt{
			AttemptID: attID, SessionID: sessionID, SourceKind: domain.DeliverySourceQueue,
			SourceID: msg.ID, SourceVersion: msg.Version, State: domain.DeliveryStateDispatching,
			CreatedAt: time.Now().UTC(),
		}
		ev := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
			Kind: domain.StreamEventKindQueue, Action: domain.QueueActionDispatched,
			Message: &msg, MessageID: msg.ID,
		})
		lease := &domain.QueuedDispatchLease{Message: msg, AttemptID: attID, Event: ev}
		if s.emitQueueMsgEvent {
			turnID := "qturn-" + msg.ID
			if s.clearQueueTurnID {
				turnID = ""
			}
			lease.TurnID = turnID
			msgEv := s.appendEventLocked(sessionID, "", turnID, domain.StreamEventKindMessage, domain.MessageEventPayload{
				Kind:              domain.StreamEventKindMessage,
				Role:              "user",
				Text:              msg.Text,
				Attachments:       msg.Attachments,
				DeliveryAttemptID: attID,
				DeliveryState:     domain.DeliveryStateDispatching,
			})
			lease.MessageEvent = &msgEv
		}
		return lease, nil
	}
	return nil, nil
}

func (s *mockStore) OpenDialog(_ context.Context, d domain.Dialog) (domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialogs[d.RequestID] = d
	ev := s.appendEventLocked(d.SessionID, d.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
		Kind: domain.StreamEventKindDialog, Dialog: d,
	})
	return ev, nil
}

func (s *mockStore) BeginDialogAnswer(_ context.Context, req domain.BeginDialogAnswerReq) (domain.DialogAnswerLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.receipts[req.CommandID]; ok {
		if r.BodyHash != req.BodyHash {
			return domain.DialogAnswerLease{}, domain.ErrConflict
		}
		d := s.dialogs[req.RequestID]
		return domain.DialogAnswerLease{Replayed: true, Receipt: r, Dialog: d}, nil
	}
	d, ok := s.dialogs[req.RequestID]
	if !ok || d.SessionID != req.SessionID {
		return domain.DialogAnswerLease{}, domain.ErrNotFound
	}
	if d.State != domain.DialogStatePending {
		return domain.DialogAnswerLease{}, domain.ErrConflict
	}
	now := time.Now().UTC()
	d.State = domain.DialogStateAnswering
	d.AnswerJSON = req.AnswerJSON
	s.dialogs[req.RequestID] = d
	att := domain.DeliveryAttempt{
		AttemptID: req.AttemptID, SessionID: req.SessionID, SourceKind: domain.DeliverySourceDialog,
		SourceID: req.RequestID, SourceVersion: 1, State: domain.DeliveryStateDispatching, CreatedAt: now,
	}
	s.attempts[att.AttemptID] = att
	raw, _ := json.Marshal(map[string]any{"state": d.State, "deliveryAttemptId": att.AttemptID, "deliveryState": att.State})
	rec := domain.CommandReceipt{
		CommandID: req.CommandID, SessionID: req.SessionID, Operation: "respond_dialog",
		TargetID: req.RequestID, BodyHash: req.BodyHash, ResultJSON: raw, CreatedAt: now,
	}
	s.receipts[req.CommandID] = rec
	ev := s.appendEventLocked(req.SessionID, d.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
		Kind:              domain.StreamEventKindDialog,
		Dialog:            d,
		CommandID:         req.CommandID,
		DeliveryAttemptID: att.AttemptID,
	})
	return domain.DialogAnswerLease{Replayed: false, Receipt: rec, Dialog: d, Attempt: att, Event: &ev}, nil
}

func (s *mockStore) FinishDialogAnswer(ctx context.Context, lease domain.DialogAnswerLease, state domain.DialogState, errCode string) (domain.StreamEvent, error) {
	if err := ctx.Err(); err != nil {
		return domain.StreamEvent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	requestID := lease.Dialog.RequestID
	attemptID := lease.Attempt.AttemptID
	commandID := lease.Receipt.CommandID
	d, ok := s.dialogs[requestID]
	if !ok {
		return domain.StreamEvent{}, domain.ErrNotFound
	}
	now := time.Now().UTC()
	if state == domain.DialogStatePending {
		if d.State == domain.DialogStateAnswering {
			d.State = domain.DialogStatePending
			d.AnswerJSON = nil
			d.ResolvedAt = nil
		}
	} else {
		d.State = state
		d.ResolvedAt = &now
	}
	s.dialogs[requestID] = d
	if att, ok := s.attempts[attemptID]; ok {
		att.ErrorCode = errCode
		switch state {
		case domain.DialogStateAnswered:
			att.State = domain.DeliveryStateDelivered
		case domain.DialogStateFailed, domain.DialogStatePending:
			att.State = domain.DeliveryStateNotSent
		default:
			att.State = domain.DeliveryStateUncertain
		}
		att.FinishedAt = &now
		s.attempts[attemptID] = att
	}
	ev := s.appendEventLocked(d.SessionID, d.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
		Kind:              domain.StreamEventKindDialog,
		Dialog:            d,
		CommandID:         commandID,
		DeliveryAttemptID: attemptID,
	})
	return ev, nil
}

func (s *mockStore) CancelDialog(_ context.Context, requestID string) (domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelDialogLocked(requestID)
}

func (s *mockStore) cancelDialogLocked(requestID string) (domain.StreamEvent, error) {
	d, ok := s.dialogs[requestID]
	if !ok {
		return domain.StreamEvent{}, domain.ErrNotFound
	}
	if d.State != domain.DialogStatePending {
		return domain.StreamEvent{}, nil
	}
	now := time.Now().UTC()
	d.State = domain.DialogStateCancelled
	d.ResolvedAt = &now
	s.dialogs[requestID] = d
	ev := s.appendEventLocked(d.SessionID, d.StreamID, "", domain.StreamEventKindDialog, domain.DialogEventPayload{
		Kind: domain.StreamEventKindDialog, Dialog: d,
	})
	return ev, nil
}

func (s *mockStore) UpsertStream(_ context.Context, st domain.Stream) (*domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.streams[st.ID] = st
	if st.Role == domain.StreamRoleSubagent {
		event := s.appendEventLocked(st.SessionID, st.ID, "", domain.StreamEventKindStream, domain.StreamLifecycleEventPayload{
			Kind: domain.StreamEventKindStream, Stream: st,
		})
		return &event, nil
	}
	return nil, nil
}

func (s *mockStore) GetSessionStream(_ context.Context, sessionID, streamID string) (domain.Stream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.streams[streamID]
	if !ok || st.SessionID != sessionID {
		return domain.Stream{}, domain.ErrNotFound
	}
	return st, nil
}

func (s *mockStore) ListRunningExternalSubagentStreams(_ context.Context) ([]domain.Stream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.Stream
	for _, st := range s.streams {
		if st.Role == domain.StreamRoleSubagent && st.Status == domain.StreamStatusRunning && st.TargetSessionID != "" {
			out = append(out, st)
		}
	}
	return out, nil
}

func (s *mockStore) ListExternalStreamsByParentTarget(_ context.Context, parentSessionID, targetNodeID, targetSessionID string) ([]domain.Stream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.Stream
	for _, st := range s.streams {
		if st.SessionID == parentSessionID && st.Role == domain.StreamRoleSubagent &&
			st.TargetNodeID == targetNodeID && st.TargetSessionID == targetSessionID {
			out = append(out, st)
		}
	}
	return out, nil
}

func (s *mockStore) CountQueuedMessages(_ context.Context, sessionID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queue[sessionID]), nil
}

func (s *mockStore) CoalesceSubagentWake(_ context.Context, cmd domain.CoalesceSubagentWakeCmd) (domain.CoalesceSubagentWakeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[cmd.ParentSessionID]
	if !ok {
		return domain.CoalesceSubagentWakeResult{}, domain.ErrNotFound
	}
	if cmd.StreamID != "" && cmd.WakeToken != "" {
		if st, ok := s.streams[cmd.StreamID]; ok && st.SessionID == cmd.ParentSessionID && st.WakeDeliveredTurnID == cmd.WakeToken {
			return domain.CoalesceSubagentWakeResult{AlreadyDelivered: true, QueuePaused: sess.QueuePaused}, nil
		}
	}
	now := time.Now().UTC()
	items := s.queue[cmd.ParentSessionID]
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Origin == domain.MessageOriginSubagentWake &&
			(items[i].State == domain.QueuedMessageStateQueued || items[i].State == domain.QueuedMessageStatePaused) {
			items[i].Text += "\n\n---\n\n" + cmd.Text
			items[i].Version++
			items[i].UpdatedAt = now
			s.queue[cmd.ParentSessionID] = items
			msg := items[i]
			ev := s.appendEventLocked(cmd.ParentSessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
				Kind: domain.StreamEventKindQueue, Action: domain.QueueActionUpdated,
				QueuePaused: sess.QueuePaused, Message: &msg, MessageID: msg.ID,
			})
			if cmd.StreamID != "" && cmd.WakeToken != "" {
				if st, ok := s.streams[cmd.StreamID]; ok && st.SessionID == cmd.ParentSessionID {
					st.WakeDeliveredTurnID = cmd.WakeToken
					s.streams[cmd.StreamID] = st
				}
			}
			return domain.CoalesceSubagentWakeResult{Coalesced: true, QueuePaused: sess.QueuePaused, Message: msg, Event: &ev}, nil
		}
	}
	state := domain.QueuedMessageStateQueued
	if sess.QueuePaused {
		state = domain.QueuedMessageStatePaused
	}
	msg := domain.QueuedMessage{
		ID:        cmd.MessageID,
		SessionID: cmd.ParentSessionID,
		Position:  int64(len(items) + 1),
		Version:   1,
		Text:      cmd.Text,
		Origin:    domain.MessageOriginSubagentWake,
		State:     state,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.queue[cmd.ParentSessionID] = append(items, msg)
	ev := s.appendEventLocked(cmd.ParentSessionID, "", "", domain.StreamEventKindQueue, domain.QueueEventPayload{
		Kind: domain.StreamEventKindQueue, Action: domain.QueueActionEnqueued,
		QueuePaused: sess.QueuePaused, Message: &msg, MessageID: msg.ID,
	})
	if cmd.StreamID != "" && cmd.WakeToken != "" {
		if st, ok := s.streams[cmd.StreamID]; ok && st.SessionID == cmd.ParentSessionID {
			st.WakeDeliveredTurnID = cmd.WakeToken
			s.streams[cmd.StreamID] = st
		}
	}
	return domain.CoalesceSubagentWakeResult{Coalesced: false, QueuePaused: sess.QueuePaused, Message: msg, Event: &ev}, nil
}

func (s *mockStore) InterruptSessionRunningSubagents(_ context.Context, sessionID string) ([]domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	var events []domain.StreamEvent
	for id, st := range s.streams {
		if st.SessionID != sessionID || st.Role != domain.StreamRoleSubagent || st.Status != domain.StreamStatusRunning || st.TargetSessionID != "" {
			continue
		}
		st.Status = domain.StreamStatusInterrupted
		st.FinishedAt = &now
		s.streams[id] = st
		events = append(events, s.appendEventLocked(st.SessionID, st.ID, "", domain.StreamEventKindStream, domain.StreamLifecycleEventPayload{
			Kind: domain.StreamEventKindStream, Stream: st,
		}))
	}
	return events, nil
}

func (s *mockStore) hasRegisteredEvidenceLocked(sessionID, streamID, turnID, attemptID string) bool {
	for _, ev := range s.events[sessionID] {
		if ev.StreamID != streamID || ev.TurnID != turnID || ev.Kind != domain.StreamEventKindTurn {
			continue
		}
		var p domain.TurnEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) == nil &&
			p.DeliveryAttemptID == attemptID &&
			p.DeliveryEvidence == domain.DeliveryEvidenceRegistered {
			return true
		}
	}
	return false
}

func (s *mockStore) AppendEvents(_ context.Context, sessionID string, events []domain.NewStreamEvent) ([]domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sessionID]; !ok {
		return nil, domain.ErrNotFound
	}
	out := make([]domain.StreamEvent, 0, len(events))
	for _, ne := range events {
		streamID := ne.StreamID
		if streamID == "" || streamID == "root" {
			streamID = sessionID + ":root"
		}
		if ne.Kind == domain.StreamEventKindTurn {
			var p domain.TurnEventPayload
			if json.Unmarshal(ne.PayloadJSON, &p) == nil &&
				p.DeliveryAttemptID != "" &&
				p.DeliveryEvidence == domain.DeliveryEvidenceRegistered &&
				s.hasRegisteredEvidenceLocked(sessionID, streamID, ne.TurnID, p.DeliveryAttemptID) {
				continue
			}
		}
		ev := domain.StreamEvent{
			Seq:         s.nextSeqLocked(),
			SessionID:   sessionID,
			StreamID:    streamID,
			TurnID:      ne.TurnID,
			Kind:        ne.Kind,
			PayloadJSON: ne.PayloadJSON,
			CreatedAt:   ne.CreatedAt,
		}
		s.events[sessionID] = append(s.events[sessionID], ev)
		out = append(out, ev)
	}
	return out, nil
}

func (s *mockStore) ReadSessionSnapshot(_ context.Context, sessionID string) (domain.SessionSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		return domain.SessionSnapshot{}, domain.ErrNotFound
	}
	var streams []domain.Stream
	for _, st := range s.streams {
		if st.SessionID == sessionID {
			streams = append(streams, st)
		}
	}
	var dialogs []domain.Dialog
	for _, d := range s.dialogs {
		if d.SessionID == sessionID {
			dialogs = append(dialogs, d)
		}
	}
	return domain.SessionSnapshot{
		NodeID:    s.meta.NodeID,
		NodeEpoch: s.meta.NodeEpoch,
		Seq:       s.seq,
		Session:   sess,
		Streams:   streams,
		Events:    append([]domain.StreamEvent(nil), s.events[sessionID]...),
		Queue:     append([]domain.QueuedMessage(nil), s.queue[sessionID]...),
		Dialogs:   dialogs,
		Projects:  append([]domain.ProjectRef(nil), s.projects[sessionID]...),
	}, nil
}

func (s *mockStore) ReadEventsAfter(_ context.Context, sessionID string, afterSeq int64, limit int) ([]domain.StreamEvent, bool, error) {
	s.mu.Lock()
	hook := s.onReadEvents
	s.mu.Unlock()
	if hook != nil {
		hook(sessionID)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readEventsAfterErr != nil {
		return nil, false, s.readEventsAfterErr
	}
	if _, ok := s.sessions[sessionID]; !ok {
		return nil, false, domain.ErrNotFound
	}
	var filtered []domain.StreamEvent
	for _, ev := range s.events[sessionID] {
		if ev.Seq > afterSeq {
			filtered = append(filtered, ev)
		}
	}
	if limit > 0 && len(filtered) > limit {
		return filtered[:limit], true, nil
	}
	return filtered, false, nil
}

func (s *mockStore) AttachProject(_ context.Context, sessionID string, p domain.ProjectRef, preparing bool) (domain.ProjectRef, domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sessionID]; !ok {
		return domain.ProjectRef{}, domain.StreamEvent{}, domain.ErrNotFound
	}
	s.projects[sessionID] = append(s.projects[sessionID], p)
	ev := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindSession, domain.SessionEventPayload{
		Kind: domain.StreamEventKindSession, Action: domain.SessionMutationProjectAttached, Project: &p, ProjectName: p.Name,
		SandboxRestartRequired: &preparing,
	})
	return p, ev, nil
}

func (s *mockStore) DetachProject(_ context.Context, sessionID, projectName string, preparing bool) (domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sessionID]; !ok {
		return domain.StreamEvent{}, domain.ErrNotFound
	}
	projs := s.projects[sessionID]
	for i := range projs {
		if projs[i].Name == projectName {
			s.projects[sessionID] = append(projs[:i], projs[i+1:]...)
			ev := s.appendEventLocked(sessionID, "", "", domain.StreamEventKindSession, domain.SessionEventPayload{
				Kind: domain.StreamEventKindSession, Action: domain.SessionMutationProjectDetached, ProjectName: projectName,
				SandboxRestartRequired: &preparing,
			})
			return ev, nil
		}
	}
	return domain.StreamEvent{}, domain.ErrNotFound
}

func (s *mockStore) ListProjects(_ context.Context, sessionID string) ([]domain.ProjectRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.ProjectRef(nil), s.projects[sessionID]...), nil
}

func (*mockStore) ListProjectPaths(context.Context) ([]string, error) {
	panic("mockStore.ListProjectPaths: unexpected call; use real store.Store")
}

// --- Mock Driver & Session ---

type mockDriver struct {
	name    string
	caps    domain.Capabilities
	onStart func(ctx context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error)
}

func (d *mockDriver) Name() string { return d.name }
func (d *mockDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return d.caps, nil
}
func (d *mockDriver) Start(ctx context.Context, spec domain.LaunchSpec, onSpawned func(domain.RuntimeLease) error, sink domain.DriverEventSink) (domain.DriverSession, error) {
	return d.onStart(ctx, spec, onSpawned, sink)
}

type mockDriverSession struct {
	pid          int
	pgid         int
	nativeID     string
	sink         domain.DriverEventSink
	stdinWrite   atomic.Int32
	closeCalls   atomic.Int32
	stopCalls    atomic.Int32
	needsRestart atomic.Bool

	mu            sync.Mutex
	sentInputs    []string
	steeredInputs []string
	dialogAnswers map[string][]byte

	sendHook   func(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome
	steerHook  func(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome
	dialogHook func(ctx context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome
	stopHook   func(ctx context.Context) error
	closeHook  func(ctx context.Context) error
}

func newMockDriverSession(pid int, nativeID string, sink domain.DriverEventSink) *mockDriverSession {
	return &mockDriverSession{
		pid:           pid,
		pgid:          pid,
		nativeID:      nativeID,
		sink:          sink,
		dialogAnswers: make(map[string][]byte),
	}
}

func (m *mockDriverSession) PID() int                { return m.pid }
func (m *mockDriverSession) PGID() int               { return m.pgid }
func (m *mockDriverSession) NativeSessionID() string { return m.nativeID }
func (m *mockDriverSession) NeedsRestart() bool      { return m.needsRestart.Load() }

func (m *mockDriverSession) SendInput(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if m.sendHook != nil {
		return m.sendHook(ctx, input, guard)
	}
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, ErrorCode: "before_write_rejected", Err: err}
		}
	}
	m.stdinWrite.Add(1)
	m.mu.Lock()
	m.sentInputs = append(m.sentInputs, input.Text)
	m.mu.Unlock()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (m *mockDriverSession) Steer(ctx context.Context, input domain.TurnInput, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if m.steerHook != nil {
		return m.steerHook(ctx, input, guard)
	}
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	m.stdinWrite.Add(1)
	m.mu.Lock()
	m.steeredInputs = append(m.steeredInputs, input.Text)
	m.mu.Unlock()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (m *mockDriverSession) RespondDialog(ctx context.Context, requestID string, answer []byte, guard domain.DeliveryGuard) domain.DeliveryOutcome {
	if m.dialogHook != nil {
		return m.dialogHook(ctx, requestID, answer, guard)
	}
	if guard.BeforeWrite != nil {
		if err := guard.BeforeWrite(); err != nil {
			return domain.DeliveryOutcome{State: domain.DeliveryStateNotSent, Err: err}
		}
	}
	m.stdinWrite.Add(1)
	m.mu.Lock()
	m.dialogAnswers[requestID] = append([]byte(nil), answer...)
	m.mu.Unlock()
	return domain.DeliveryOutcome{State: domain.DeliveryStateDelivered}
}

func (m *mockDriverSession) StopTurn(ctx context.Context) error {
	m.stopCalls.Add(1)
	if m.stopHook != nil {
		return m.stopHook(ctx)
	}
	return nil
}

func (m *mockDriverSession) Close(ctx context.Context) error {
	m.closeCalls.Add(1)
	if m.closeHook != nil {
		return m.closeHook(ctx)
	}
	return nil
}

// --- Mock Workspace & ProcessKiller ---

type mockUploadRecord struct {
	ref  domain.AttachmentRef
	data []byte
}

type mockWorkspace struct {
	mu           sync.Mutex
	manifestSync int
	lastSynced   []domain.ProjectRef
	files        map[string]domain.FileContent
	strictFiles  bool
	uploads      map[string]mockUploadRecord
	resolveCalls atomic.Int32
	resolveHook  func(ctx context.Context, sessionDir, attachmentID string) (domain.AttachmentRef, []byte, error)
}

func (w *mockWorkspace) EnsureSessionDir(sessionID string) (string, error) {
	return "/tmp/zavod-test/" + sessionID, nil
}
func (w *mockWorkspace) SyncAgentManifest(_ string, projects []domain.ProjectRef, _ *domain.SessionTask) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.manifestSync++
	w.lastSynced = append([]domain.ProjectRef(nil), projects...)
	return nil
}
func (w *mockWorkspace) CanonicalizeProject(rawPath string) (domain.ProjectRef, error) {
	if rawPath == "" {
		return domain.ProjectRef{}, domain.ErrBadRequest
	}
	name := rawPath
	for i := len(rawPath) - 1; i >= 0; i-- {
		if rawPath[i] == '/' {
			name = rawPath[i+1:]
			break
		}
	}
	return domain.ProjectRef{Name: name, CanonicalPath: rawPath, Kind: domain.ProjectKindRepo, AddedAt: time.Now().UTC()}, nil
}
func (w *mockWorkspace) InspectWorkspace(_ context.Context, projects []domain.ProjectRef) (domain.WorkspaceView, error) {
	statuses := make([]domain.WorkspaceProjectStatus, 0, len(projects))
	for _, p := range projects {
		statuses = append(statuses, domain.WorkspaceProjectStatus{Project: p, Branch: "main"})
	}
	return domain.WorkspaceView{Projects: statuses}, nil
}
func (w *mockWorkspace) LocalDiff(context.Context, []domain.ProjectRef, domain.DiffOpts) (domain.WorkspaceDiff, error) {
	return domain.WorkspaceDiff{}, nil
}
func (w *mockWorkspace) ReadAuthorizedFile(_ context.Context, _ string, projects []domain.ProjectRef, reqPath string) (domain.FileContent, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.strictFiles {
		if len(projects) > 0 {
			return domain.FileContent{}, domain.ErrForbidden
		}
		if fc, ok := w.files[reqPath]; ok {
			return fc, nil
		}
		return domain.FileContent{}, domain.ErrNotFound
	}
	return domain.FileContent{Path: reqPath, Content: "hello"}, nil
}
func (w *mockWorkspace) SaveUpload(_ context.Context, _, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error) {
	data, err := io.ReadAll(content)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	ref := domain.AttachmentRef{
		ID:           "att-1",
		Name:         filename,
		RelativePath: "uploads/" + filename,
		MimeType:     mimeType,
		SizeBytes:    int64(len(data)),
	}
	w.mu.Lock()
	if w.uploads == nil {
		w.uploads = make(map[string]mockUploadRecord)
	}
	w.uploads[ref.ID] = mockUploadRecord{ref: ref, data: append([]byte(nil), data...)}
	w.mu.Unlock()
	return ref, nil
}

func (*mockWorkspace) PutUpload(context.Context, string, string, string, string, io.Reader) (domain.AttachmentRef, error) {
	panic("mockWorkspace.PutUpload: unexpected call; use real workspace.Inspector")
}

func (*mockWorkspace) GetUpload(context.Context, string, string) (domain.AttachmentRef, error) {
	panic("mockWorkspace.GetUpload: unexpected call; use real workspace.Inspector")
}

func (w *mockWorkspace) ResolveUpload(ctx context.Context, sessionDir, attachmentID string, prepare func(domain.AttachmentRef) (bool, error)) (domain.AttachmentRef, []byte, error) {
	w.resolveCalls.Add(1)
	var rec mockUploadRecord
	if w.resolveHook != nil {
		ref, data, err := w.resolveHook(ctx, sessionDir, attachmentID)
		if err != nil {
			return domain.AttachmentRef{}, nil, err
		}
		rec = mockUploadRecord{ref: ref, data: data}
	} else {
		w.mu.Lock()
		upload, ok := w.uploads[attachmentID]
		w.mu.Unlock()
		if !ok {
			return domain.AttachmentRef{}, nil, domain.ErrForbidden
		}
		rec = upload
	}
	if prepare != nil {
		read, err := prepare(rec.ref)
		if err != nil || !read {
			return rec.ref, nil, err
		}
	}
	return rec.ref, append([]byte(nil), rec.data...), nil
}

type mockKiller struct {
	mu     sync.Mutex
	killed []domain.RuntimeLease
	err    error
}

var _ engine.ProcessKiller = (*mockKiller)(nil)

func (k *mockKiller) KillProcessGroup(_ context.Context, lease domain.RuntimeLease) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.killed = append(k.killed, lease)
	return k.err
}

var errInjectedCrash = errors.New("injected failpoint crash")

func (*mockStore) CanReplaceMissingNativeSession(context.Context, string, string) (bool, error) {
	return false, nil
}

func (s *mockStore) RecordOpenedNativeSession(ctx context.Context, sessionID string, status domain.SessionStatus, nativeID string) (domain.Session, domain.StreamEvent, error) {
	return s.UpdateSessionRuntime(ctx, sessionID, status, &nativeID)
}

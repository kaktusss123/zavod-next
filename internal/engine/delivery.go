package engine

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) SubmitInput(ctx context.Context, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	if cmd.SessionID == "" {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if cmd.CommandID == "" {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: commandId is required", domain.ErrBadRequest)
	}

	switch cmd.Mode {
	case domain.InputModeQueue, domain.InputModeSend, domain.InputModeSteer:
	default:
		return domain.SubmitInputResult{}, fmt.Errorf("%w: unsupported input mode %q", domain.ErrBadRequest, cmd.Mode)
	}

	// Bind fresh direct input to the runtime observed at intake. Receipt replay
	// below remains valid even when Stop has since superseded that runtime.
	var rt *sessionRuntime
	var target directInputTarget
	if cmd.Mode != domain.InputModeQueue {
		e.sessionsMu.Lock()
		rt = e.sessions[cmd.SessionID]
		e.sessionsMu.Unlock()
		if rt != nil {
			rt.mu.Lock()
			target = directInputTarget{
				stopGen:  rt.stopGen,
				launchID: rt.activeLaunchID,
				turnID:   rt.turnID,
				driver:   rt.driverSession,
			}
			rt.mu.Unlock()
		}
	}

	bodyHash, err := cmd.RequestBodyHash()
	if err != nil {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: invalid input request: %w", domain.ErrBadRequest, err)
	}

	finishIntake, err := e.claimInputIntake(ctx, inputIntakeKey{sessionID: cmd.SessionID, commandID: cmd.CommandID})
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	defer finishIntake()

	replay, err := e.store.LookupInputReplay(ctx, cmd, bodyHash)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if replay != nil {
		return *replay, nil
	}

	sess, err := e.store.GetSession(ctx, cmd.SessionID)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	verified, err := e.prepareInput(ctx, sess, cmd.Mode, cmd.Text, cmd.Attachments)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	cmd.Attachments = verified

	switch cmd.Mode {
	case domain.InputModeQueue:
		return e.submitQueuedInput(ctx, cmd, bodyHash, finishIntake)
	case domain.InputModeSend:
		return e.submitDirectSend(ctx, cmd, bodyHash, rt, target.stopGen, finishIntake)
	default:
		return e.submitSteerInput(ctx, cmd, bodyHash, sess, rt, target, finishIntake)
	}
}

func (e *Engine) LookupInputReceipt(ctx context.Context, sessionID, commandID string) (domain.InputReceipt, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(commandID) == "" {
		return domain.InputReceipt{}, fmt.Errorf("%w: sessionId and commandId are required", domain.ErrBadRequest)
	}
	return e.store.LookupInputReceipt(ctx, sessionID, commandID)
}

type directInputTarget struct {
	stopGen  uint64
	launchID int64
	turnID   string
	driver   domain.DriverSession
}

type inputIntakeKey struct {
	sessionID string
	commandID string
}

// A concurrent retry waits only until the original request records its receipt
// or leaves intake. The driver acknowledgement is outside this reservation.
func (e *Engine) claimInputIntake(ctx context.Context, key inputIntakeKey) (func(), error) {
	for {
		e.inputIntakeMu.Lock()
		inProgress := e.inputIntakes[key]
		if inProgress == nil {
			done := make(chan struct{})
			e.inputIntakes[key] = done
			e.inputIntakeMu.Unlock()
			return func() {
				if done == nil {
					return
				}
				e.inputIntakeMu.Lock()
				delete(e.inputIntakes, key)
				close(done)
				done = nil
				e.inputIntakeMu.Unlock()
			}, nil
		}
		e.inputIntakeMu.Unlock()

		select {
		case <-inProgress:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

type inputSizer interface {
	CheckInputSize(string, bool, domain.LaunchSpec, domain.InputMode) (func(domain.AttachmentRef) error, error)
}

func (e *Engine) prepareInput(ctx context.Context, sess domain.Session, mode domain.InputMode, text string, attachments []domain.AttachmentRef) ([]domain.AttachmentRef, error) {
	var checkAttachmentSize func(domain.AttachmentRef) error
	if sizer, ok := e.drivers[sess.Harness].(inputSizer); ok {
		projects, err := e.store.ListProjects(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		spec := domain.LaunchSpec{
			WorkspaceDir:   sess.WorkspaceDir,
			ModelID:        sess.ModelID,
			ThinkingLevel:  sess.ThinkingLevel,
			PermissionMode: sess.PermissionMode,
			Projects:       projects,
		}
		checkAttachmentSize, err = sizer.CheckInputSize(text, len(attachments) > 0, spec, mode)
		if err != nil {
			return nil, err
		}
	}

	if len(attachments) == 0 {
		return nil, nil
	}
	if e.workspace == nil || strings.TrimSpace(sess.WorkspaceDir) == "" {
		return nil, fmt.Errorf("%w: workspace inspector is required to verify attachments", domain.ErrForbidden)
	}

	var verified []domain.AttachmentRef
	for _, att := range attachments {
		if !isSafeAttachmentID(att.ID) {
			return nil, fmt.Errorf("%w: invalid attachment id", domain.ErrForbidden)
		}
		ref, data, err := e.workspace.ResolveUpload(ctx, sess.WorkspaceDir, att.ID, func(ref domain.AttachmentRef) (bool, error) {
			if ref.ID != att.ID || !isSafeUploadRelativePath(ref.RelativePath) {
				return false, fmt.Errorf("%w: attachment metadata mismatch", domain.ErrForbidden)
			}
			if checkAttachmentSize != nil {
				if err := checkAttachmentSize(ref); err != nil {
					return false, err
				}
			}
			return ref.IsImage(), nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("verify attachment %q: %w", att.ID, err)
		}
		if !ref.IsImage() {
			if err := e.workspace.VerifyPublicUpload(ctx, sess.WorkspaceDir, ref.ID); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, fmt.Errorf("verify attachment %q: %w", att.ID, err)
			}
		}
		ref.Data = data
		verified = append(verified, ref)
	}
	return verified, nil
}

func stripAttachmentData(attachments []domain.AttachmentRef) []domain.AttachmentRef {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]domain.AttachmentRef, len(attachments))
	for i, att := range attachments {
		att.Data = nil
		out[i] = att
	}
	return out
}

func isSafeAttachmentID(id string) bool {
	if id == "" || id == "." || id == ".." || strings.TrimSpace(id) != id {
		return false
	}
	if strings.Contains(id, "..") || strings.ContainsAny(id, `/\`) {
		return false
	}
	for _, r := range id {
		if r == 0 || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func isSafeUploadRelativePath(rel string) bool {
	if !strings.HasPrefix(rel, "uploads/") || len(rel) <= len("uploads/") {
		return false
	}
	if strings.Contains(rel, "..") || strings.ContainsAny(rel, "\\\x00") {
		return false
	}
	if strings.HasSuffix(rel, "/") || strings.HasSuffix(rel, ".meta.json") {
		return false
	}
	return path.Clean(rel) == rel
}

func (e *Engine) submitQueuedInput(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string, finishIntake func()) (domain.SubmitInputResult, error) {
	e.commitPublishMu.Lock()
	msg, receipt, ev, err := e.store.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		MessageID:   newID(),
		Text:        cmd.Text,
		Attachments: stripAttachmentData(cmd.Attachments),
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}

	replayed := ev == nil && receipt != nil
	res := domain.SubmitInputResult{
		CommandID: cmd.CommandID,
		Mode:      domain.InputModeQueue,
		Accepted:  true,
		Replayed:  replayed,
	}
	if msg.ID != "" {
		m := msg
		res.QueuedMessage = &m
	}
	if ev != nil {
		res.Seq = ev.Seq
		finCtx, cancelFin := newFinalizationContext()
		e.publishSessionAndShell(finCtx, *ev, nil)
		cancelFin()
	}
	e.commitPublishMu.Unlock()
	finishIntake()

	if !replayed {
		e.triggerQueueDispatch(cmd.SessionID)
	}
	return res, nil
}

func (e *Engine) submitDirectSend(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string, rt *sessionRuntime, stopGen uint64, finishIntake func()) (domain.SubmitInputResult, error) {
	var (
		sess             domain.Session
		wasPausedAtStart bool
		turnID           = newID()
		err              error
	)
	for {
		sess, err = e.store.GetSession(ctx, cmd.SessionID)
		if err != nil {
			return domain.SubmitInputResult{}, err
		}

		waitCh, reserved, err := e.tryReserveDirectSendTurn(sess, &rt, stopGen, turnID, &wasPausedAtStart)
		if err != nil {
			return domain.SubmitInputResult{}, err
		}
		if reserved {
			break
		}
		select {
		case <-waitCh:
		case <-ctx.Done():
			return domain.SubmitInputResult{}, ctx.Err()
		}
	}

	releaseTurn := true
	defer func() {
		if releaseTurn {
			rt.releaseTurn(turnID)
		}
	}()

	ds, launchID, err := e.ensureDriverSession(ctx, rt, sess, stopGen, "")
	if err != nil {
		return domain.SubmitInputResult{}, err
	}

	attemptID := newID()
	e.commitPublishMu.Lock()
	if !e.isCurrentTurn(rt, launchID, stopGen, turnID) {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, domain.ErrLaunchSuperseded
	}
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		StreamID:    rootStreamID(cmd.SessionID),
		TurnID:      turnID,
		AttemptID:   attemptID,
		Mode:        domain.InputModeSend,
		Text:        cmd.Text,
		Attachments: stripAttachmentData(cmd.Attachments),
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	if lease.Replayed {
		e.commitPublishMu.Unlock()
		return decodeDirectInputReplay(cmd.CommandID, domain.InputModeSend, lease), nil
	}
	rt.mu.Lock()
	rt.recordedTurnID = turnID
	rt.mu.Unlock()
	if lease.Event != nil {
		pubCtx, cancelPub := newFinalizationContext()
		e.publishSessionAndShell(pubCtx, *lease.Event, nil)
		cancelPub()
	}
	e.commitPublishMu.Unlock()
	finishIntake()

	runCtx, cancelRun := newFinalizationContext()
	e.markSessionRunningIfCurrent(runCtx, rt, launchID, stopGen, turnID)
	cancelRun()

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	guard := e.deliveryGuard(rt, launchID, lease.Attempt.AttemptID, func() error {
		if !rt.isCurrentTurnLocked(launchID, stopGen, turnID) {
			return domain.ErrLaunchSuperseded
		}
		if driverNeedsRestart(rt.driverSession) {
			return errProcessRestartRequired()
		}
		if !wasPausedAtStart && rt.queuePaused {
			return domain.ErrQueuePaused
		}
		return nil
	})

	// A possibly delivered start continues to own the turn until a terminal event or process exit.
	releaseTurn = false
	outcome := ds.SendInput(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        cmd.Text,
		Attachments: cmd.Attachments,
	}, guard)

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	if state == domain.DeliveryStateNotSent {
		defer e.handleUnsentTurn(finCtx, rt, launchID, stopGen, turnID)
	}

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	e.commitPublishMu.Lock()
	finEv, err := e.store.FinishDelivery(finCtx, lease.Attempt.AttemptID, state, outcome.ErrorCode)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	e.publishSessionAndShell(finCtx, finEv, nil)
	e.commitPublishMu.Unlock()

	return domain.SubmitInputResult{
		CommandID:         cmd.CommandID,
		Mode:              domain.InputModeSend,
		Accepted:          true,
		Replayed:          false,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		DeliveryState:     state,
		Seq:               finEv.Seq,
	}, nil
}

// tryReserveDirectSendTurn serializes turn reservation (including runtime creation
// on an empty entry) with PatchSession archive checks under commitPublishMu -> rt.mu.
// Channel waits always happen in the caller after all locks are released.
func (e *Engine) tryReserveDirectSendTurn(
	sess domain.Session,
	rt **sessionRuntime,
	stopGen uint64,
	turnID string,
	wasPausedAtStart *bool,
) (<-chan struct{}, bool, error) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	if *rt == nil {
		*rt = e.getOrCreateRuntime(sess.ID)
	}
	cur := *rt
	cur.mu.Lock()
	defer cur.mu.Unlock()

	cur.syncFromStoreLocked(sess)
	if cur.deleted {
		return nil, false, domain.ErrNotFound
	}
	if cur.stopGen != stopGen {
		return nil, false, domain.ErrLaunchSuperseded
	}
	if cur.stopDone != nil {
		return cur.stopDone, false, nil
	}
	if cur.unconfirmedExit {
		return nil, false, fmt.Errorf("%w: previous process exit unconfirmed (launch=%d)", domain.ErrConflict, cur.unconfirmedLaunchID)
	}
	if driverNeedsRestart(cur.driverSession) {
		return nil, false, errProcessRestartRequired()
	}
	busy := cur.stopping || cur.restarting || cur.turnActive ||
		cur.status == domain.SessionStatusRunning ||
		cur.status == domain.SessionStatusStopping ||
		cur.status == domain.SessionStatusWaitingInput
	if busy {
		return nil, false, &domain.ConflictError{
			Reason:  domain.ConflictReasonSessionBusy,
			Message: "session is busy",
		}
	}
	cur.turnActive = true
	cur.turnID = turnID
	*wasPausedAtStart = cur.queuePaused
	return nil, true, nil
}

func (e *Engine) submitSteerInput(ctx context.Context, cmd domain.SubmitInputCmd, bodyHash string, sess domain.Session, rt *sessionRuntime, target directInputTarget, finishIntake func()) (domain.SubmitInputResult, error) {
	drv, ok := e.drivers[sess.Harness]
	if !ok {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: unknown harness %q", domain.ErrUnsupportedCapability, sess.Harness)
	}
	caps, err := drv.Capabilities(ctx)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	if !caps.SupportsSteer {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: harness %q does not support steer", domain.ErrUnsupportedCapability, sess.Harness)
	}

	ds, launchID, stopGen, turnID := target.driver, target.launchID, target.stopGen, target.turnID
	if ds == nil || launchID == 0 || turnID == "" {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: no active session process to steer", domain.ErrConflict)
	}
	if driverNeedsRestart(ds) {
		return domain.SubmitInputResult{}, errProcessRestartRequired()
	}

	e.commitPublishMu.Lock()
	if !e.isCurrentTurn(rt, launchID, stopGen, turnID) {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, domain.ErrLaunchSuperseded
	}
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		StreamID:    rootStreamID(cmd.SessionID),
		TurnID:      turnID,
		AttemptID:   newID(),
		Mode:        domain.InputModeSteer,
		Text:        cmd.Text,
		Attachments: stripAttachmentData(cmd.Attachments),
	})
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	if lease.Replayed {
		e.commitPublishMu.Unlock()
		return decodeDirectInputReplay(cmd.CommandID, domain.InputModeSteer, lease), nil
	}
	if lease.Event != nil {
		pubCtx, cancelPub := newFinalizationContext()
		e.publishSessionAndShell(pubCtx, *lease.Event, nil)
		cancelPub()
	}
	e.commitPublishMu.Unlock()
	finishIntake()

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	guard := e.deliveryGuard(rt, launchID, lease.Attempt.AttemptID, func() error {
		if !rt.isCurrentTurnLocked(launchID, stopGen, turnID) {
			return domain.ErrLaunchSuperseded
		}
		if driverNeedsRestart(rt.driverSession) {
			return errProcessRestartRequired()
		}
		return nil
	})

	outcome := ds.Steer(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        cmd.Text,
		Attachments: cmd.Attachments,
	}, guard)

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()

	e.commitPublishMu.Lock()
	finEv, err := e.store.FinishDelivery(finCtx, lease.Attempt.AttemptID, state, outcome.ErrorCode)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	e.publishSessionAndShell(finCtx, finEv, nil)
	e.commitPublishMu.Unlock()

	return domain.SubmitInputResult{
		CommandID:         cmd.CommandID,
		Mode:              domain.InputModeSteer,
		Accepted:          true,
		Replayed:          false,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		DeliveryState:     state,
		Seq:               finEv.Seq,
	}, nil
}

func (e *Engine) deliveryGuard(rt *sessionRuntime, launchID int64, attemptID string, validateLocked func() error) domain.DeliveryGuard {
	validate := func() error {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if e.isShuttingDown() {
			return domain.ErrLaunchSuperseded
		}
		return validateLocked()
	}
	withWriteAttempt := func(write func()) error {
		rt.writeMu.Lock()
		defer rt.writeMu.Unlock()
		if err := validate(); err != nil {
			return err
		}
		write()
		return nil
	}
	return domain.DeliveryGuard{
		LaunchAttemptID:   launchID,
		DeliveryAttemptID: attemptID,
		BeforeWrite:       validate,
		WithWriteAttempt:  withWriteAttempt,
	}
}

func (rt *sessionRuntime) isCurrentTurnLocked(launchID int64, stopGen uint64, turnID string) bool {
	return !rt.deleted && !rt.stopping && rt.activeLaunchID == launchID &&
		rt.stopGen == stopGen && rt.turnActive && rt.turnID == turnID
}

func (rt *sessionRuntime) releaseTurn(turnID string) {
	rt.lockWriteState()
	defer rt.unlockWriteState()
	if rt.turnID == turnID {
		rt.turnActive = false
		rt.turnID = ""
	}
}

func (e *Engine) isCurrentTurn(rt *sessionRuntime, launchID int64, stopGen uint64, turnID string) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.isCurrentTurnLocked(launchID, stopGen, turnID) && !e.isShuttingDown()
}

func (e *Engine) markSessionRunningIfCurrent(ctx context.Context, rt *sessionRuntime, launchID int64, stopGen uint64, turnID string) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.mu.Lock()
	canRun := rt.isCurrentTurnLocked(launchID, stopGen, turnID) && !e.isShuttingDown()
	if canRun {
		rt.status = domain.SessionStatusRunning
	}
	rt.mu.Unlock()

	if canRun {
		_, _, _ = e.updateSessionRuntimeLocked(ctx, rt.sessionID, domain.SessionStatusRunning)
	}
}

func (e *Engine) handleUnsentTurn(ctx context.Context, rt *sessionRuntime, launchID int64, stopGen uint64, turnID string) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.lockWriteState()
	shouldUpdate := rt.isCurrentTurnLocked(launchID, stopGen, turnID) && !e.isShuttingDown()
	var nextStatus domain.SessionStatus
	if shouldUpdate {
		rt.turnActive = false
		rt.turnID = ""
		nextStatus = domain.SessionStatusIdle
		if rt.queuePaused {
			nextStatus = domain.SessionStatusInterrupted
		}
		rt.status = nextStatus
	}
	rt.unlockWriteState()

	if shouldUpdate {
		_, _, _ = e.updateSessionRuntimeLocked(ctx, rt.sessionID, nextStatus)
	}
}

func decodeDirectInputReplay(commandID string, mode domain.InputMode, lease domain.DirectInputLease) domain.SubmitInputResult {
	return domain.SubmitInputResult{
		CommandID:         commandID,
		Mode:              mode,
		Accepted:          true,
		Replayed:          true,
		DeliveryAttemptID: lease.Attempt.AttemptID,
		DeliveryState:     lease.Attempt.State,
	}
}

func normalizeDeliveryState(state domain.DeliveryState) domain.DeliveryState {
	switch state {
	case domain.DeliveryStateDelivered, domain.DeliveryStateNotSent, domain.DeliveryStateUncertain:
		return state
	default:
		return domain.DeliveryStateUncertain
	}
}

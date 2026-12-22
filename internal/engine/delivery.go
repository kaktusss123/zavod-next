package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
		rt, target = e.snapshotDirectInputTarget(cmd.SessionID)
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
	secretRefs, resolvedSecrets, err := e.resolveSecretFilesForUse(ctx, sess.ID, cmd.SecretFileIDs)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	baseDriverText := formatDriverInputText(cmd.Text, resolvedSecrets)
	var handoffPath, handoffBrief string
	if cmd.Mode == domain.InputModeSend && sess.PendingHandoffPath != "" {
		handoffPath = sess.PendingHandoffPath
		handoffBrief, err = e.readPendingHandoffBrief(sess.WorkspaceDir, handoffPath)
		if err != nil {
			return domain.SubmitInputResult{}, err
		}
	}
	driverText := combineHandoffBrief(handoffBrief, baseDriverText)
	verified, err := e.prepareInput(ctx, sess, cmd.Mode, driverText, cmd.Attachments)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	cmd.Attachments = verified

	switch cmd.Mode {
	case domain.InputModeQueue:
		return e.submitQueuedInput(ctx, cmd, secretRefs, bodyHash, finishIntake)
	case domain.InputModeSend:
		return e.submitDirectSend(ctx, cmd, secretRefs, baseDriverText, handoffPath, handoffBrief, bodyHash, rt, target.stopGen, finishIntake)
	default:
		return e.submitSteerInput(ctx, cmd, secretRefs, bodyHash, sess, rt, target, finishIntake)
	}
}

func (e *Engine) LookupInputReceipt(ctx context.Context, sessionID, commandID string) (domain.InputReceipt, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(commandID) == "" {
		return domain.InputReceipt{}, fmt.Errorf("%w: sessionId and commandId are required", domain.ErrBadRequest)
	}
	return e.store.LookupInputReceipt(ctx, sessionID, commandID)
}

type directInputTarget struct {
	stopGen    uint64
	launchID   int64
	turnActive bool
	turnID     string
	driver     domain.DriverSession
}

func (e *Engine) snapshotDirectInputTarget(sessionID string) (*sessionRuntime, directInputTarget) {
	e.sessionsMu.Lock()
	rt := e.sessions[sessionID]
	e.sessionsMu.Unlock()
	if rt == nil {
		return nil, directInputTarget{}
	}
	rt.mu.Lock()
	target := directInputTarget{
		stopGen:    rt.stopGen,
		launchID:   rt.activeLaunchID,
		turnActive: rt.turnActive,
		turnID:     rt.turnID,
		driver:     rt.driverSession,
	}
	rt.mu.Unlock()
	return rt, target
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
			ServiceTier:    sess.ServiceTier,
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
			if ref.ID != att.ID || !domain.IsSafeUploadRelativePath(ref.RelativePath) {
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

func (e *Engine) submitQueuedInput(ctx context.Context, cmd domain.SubmitInputCmd, secretRefs []domain.SecretFileRef, bodyHash string, finishIntake func()) (domain.SubmitInputResult, error) {
	e.commitPublishMu.Lock()
	msg, receipt, ev, err := e.store.EnqueueMessage(ctx, domain.EnqueueCmd{
		Intake:      cmd.Intake,
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		MessageID:   newID(),
		Text:        cmd.Text,
		Attachments: stripAttachmentData(cmd.Attachments),
		SecretFiles: secretRefs,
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
		e.publishSessionAndShell(*ev)
	}
	e.commitPublishMu.Unlock()
	finishIntake()

	if !replayed {
		e.triggerQueueDispatch(cmd.SessionID)
	}
	return res, nil
}

func (e *Engine) submitDirectSend(ctx context.Context, cmd domain.SubmitInputCmd, secretRefs []domain.SecretFileRef, baseDriverText, handoffPath, handoffBrief, bodyHash string, rt *sessionRuntime, stopGen uint64, finishIntake func()) (domain.SubmitInputResult, error) {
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

	if sess.PendingHandoffPath != handoffPath {
		handoffPath = sess.PendingHandoffPath
		handoffBrief, err = e.readPendingHandoffBrief(sess.WorkspaceDir, handoffPath)
		if err != nil {
			return domain.SubmitInputResult{}, err
		}
		if handoffBrief != "" {
			if _, err := e.prepareInput(ctx, sess, domain.InputModeSend, combineHandoffBrief(handoffBrief, baseDriverText), cmd.Attachments); err != nil {
				return domain.SubmitInputResult{}, err
			}
		}
	}

	var ds domain.DriverSession
	var launchID int64
	if cmd.Intake == nil {
		ds, launchID, err = e.ensureDriverSessionWithHandoffFallback(
			ctx, rt, &sess, stopGen, "", "",
			&handoffPath, &handoffBrief, baseDriverText, cmd.Attachments,
		)
		if err != nil {
			return domain.SubmitInputResult{}, err
		}
	}

	attemptID := newID()
	e.commitPublishMu.Lock()
	rt.mu.Lock()
	current := !e.isAdmissionClosed() && !rt.deleted && !rt.stopping && rt.stopGen == stopGen &&
		rt.turnActive && rt.turnID == turnID && (cmd.Intake != nil || rt.activeLaunchID == launchID)
	rt.mu.Unlock()
	if !current {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, domain.ErrLaunchSuperseded
	}
	lease, err := e.store.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		Intake:      cmd.Intake,
		CommandID:   cmd.CommandID,
		BodyHash:    bodyHash,
		SessionID:   cmd.SessionID,
		StreamID:    rootStreamID(cmd.SessionID),
		TurnID:      turnID,
		AttemptID:   attemptID,
		Mode:        domain.InputModeSend,
		Text:        cmd.Text,
		Origin:      cmd.Origin,
		Attachments: stripAttachmentData(cmd.Attachments),
		SecretFiles: secretRefs,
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
	if lease.QueueEvent != nil {
		rt.queuePaused = false
		wasPausedAtStart = false
	}
	rt.mu.Unlock()
	e.publishDirectInputLeaseEvents(lease)
	work := directSendWork{
		cmd: cmd, session: sess, rt: rt, stopGen: stopGen, turnID: turnID,
		paused: wasPausedAtStart, attemptID: lease.Attempt.AttemptID,
		driver: ds, launchID: launchID,
		handoffPath: handoffPath, handoffBrief: handoffBrief,
	}
	releaseTurn = false
	if cmd.Intake != nil {
		e.startIntakeWorkLocked(func(workCtx context.Context) {
			_, _ = e.runDirectSend(workCtx, work)
		})
	}
	e.commitPublishMu.Unlock()
	finishIntake()
	if cmd.Origin != domain.MessageOriginUpdateResume &&
		cmd.Origin != domain.MessageOriginSubagentWake &&
		sess.Kind != domain.SessionKindSubagent &&
		!sess.TitleManual {
		e.maybeScheduleInitialAutoRename(cmd.SessionID, sess.Title)
	}
	if cmd.Intake != nil {
		return domain.SubmitInputResult{
			CommandID: cmd.CommandID, Mode: domain.InputModeSend, Accepted: true,
			DeliveryAttemptID: work.attemptID, DeliveryState: domain.DeliveryStateDispatching,
		}, nil
	}
	return e.runDirectSend(ctx, work)
}

func launchFailureCode(err error, fallback string) string {
	switch {
	case errors.Is(err, domain.ErrNativeSessionNotFound):
		return "history_missing"
	case errors.Is(err, domain.ErrPayloadTooLarge):
		return domain.DeliveryErrorPayloadTooLarge
	default:
		return fallback
	}
}

type directSendWork struct {
	scheduleRule *domain.Schedule
	cmd          domain.SubmitInputCmd
	session      domain.Session
	rt           *sessionRuntime
	stopGen      uint64
	turnID       string
	paused       bool
	attemptID    string
	driver       domain.DriverSession
	launchID     int64
	handoffPath  string
	handoffBrief string
}

func (e *Engine) runDirectSend(ctx context.Context, work directSendWork) (domain.SubmitInputResult, error) {
	cmd, rt, stopGen, turnID := work.cmd, work.rt, work.stopGen, work.turnID
	ds, launchID := work.driver, work.launchID
	releaseTurn := true
	defer func() {
		if releaseTurn {
			rt.releaseTurn(turnID)
		}
	}()

	if ds == nil {
		preWriteAttemptID := ""
		if cmd.Intake != nil {
			preWriteAttemptID = work.attemptID
		}
		_, initialSecrets, err := e.resolveSecretFilesForUse(ctx, cmd.SessionID, cmd.SecretFileIDs)
		if err != nil {
			finCtx, cancelFin := newFinalizationContext()
			defer cancelFin()
			e.markUnsentTurnErrorIfCurrent(finCtx, rt, stopGen, turnID)
			state := e.finishUnsentIntake(work.attemptID, domain.DeliveryErrorSecretFileUnavailable)
			return domain.SubmitInputResult{DeliveryState: state}, err
		}
		baseDriverText := formatDriverInputText(cmd.Text, initialSecrets)
		ds, launchID, err = e.ensureDriverSessionWithHandoffFallback(
			ctx, rt, &work.session, stopGen, preWriteAttemptID, turnID,
			&work.handoffPath, &work.handoffBrief, baseDriverText, cmd.Attachments,
		)
		if err != nil {
			code := launchFailureCode(err, "launch_unavailable")
			finCtx, cancelFin := newFinalizationContext()
			defer cancelFin()
			if !errors.Is(err, domain.ErrLaunchSuperseded) && !errors.Is(err, domain.ErrNotFound) {
				e.markUnsentTurnErrorIfCurrent(finCtx, rt, stopGen, turnID)
			}
			state := e.finishUnsentIntake(work.attemptID, code)
			return domain.SubmitInputResult{DeliveryState: state}, err
		}
	}

	runCtx, cancelRun := newFinalizationContext()
	e.markSessionRunningIfCurrent(runCtx, rt, launchID, stopGen, turnID)
	cancelRun()

	if err := e.hitFailpoint(ctx, FailpointBeforeDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	_, resolvedSecrets, err := e.resolveSecretFilesForUse(ctx, cmd.SessionID, cmd.SecretFileIDs)
	if err != nil {
		finCtx, cancelFin := newFinalizationContext()
		defer cancelFin()
		e.handleUnsentTurn(finCtx, rt, launchID, stopGen, turnID, true)
		state := e.finishUnsentIntake(work.attemptID, domain.DeliveryErrorSecretFileUnavailable)
		return domain.SubmitInputResult{DeliveryState: state}, err
	}

	if work.scheduleRule == nil {
		if err := e.markIntakeWritePossible(ctx, cmd.Intake); err != nil {
			finCtx, cancelFin := newFinalizationContext()
			defer cancelFin()
			state := e.finishUnsentIntake(work.attemptID, "write_not_authorized")
			e.handleUnsentTurn(finCtx, rt, launchID, stopGen, turnID, !errors.Is(err, domain.ErrLaunchSuperseded))
			return domain.SubmitInputResult{DeliveryState: state}, err
		}
	}
	guard := e.deliveryGuard(rt, launchID, work.attemptID, func() error {
		if !rt.isCurrentTurnLocked(launchID, stopGen, turnID) {
			return domain.ErrLaunchSuperseded
		}
		if driverNeedsRestart(rt.driverSession) {
			return errProcessRestartRequired()
		}
		if !work.paused && rt.queuePaused {
			return domain.ErrQueuePaused
		}
		return nil
	})

	if work.scheduleRule != nil {
		marked := false
		attempt := guard.WithWriteAttempt
		guard.WithWriteAttempt = func(write func()) error {
			e.commitPublishMu.Lock()
			defer e.commitPublishMu.Unlock()
			if err := e.checkScheduleWrite(ctx, work); err != nil {
				return err
			}
			if !marked {
				if err := e.markIntakeWritePossible(ctx, cmd.Intake); err != nil {
					return err
				}
				marked = true
			}
			return attempt(write)
		}
	}
	turnSess := work.session
	if freshSess, gErr := e.store.GetSession(ctx, cmd.SessionID); gErr == nil {
		turnSess = freshSess
	}

	// A possibly delivered start continues to own the turn until a terminal event or process exit.
	releaseTurn = false
	outcome := ds.SendInput(ctx, domain.TurnInput{
		TurnID:      turnID,
		Text:        combineHandoffBrief(work.handoffBrief, formatDriverInputText(cmd.Text, resolvedSecrets)),
		Attachments: cmd.Attachments,
		Settings: &domain.TurnSettings{
			ModelID:       turnSess.ModelID,
			ThinkingLevel: turnSess.ThinkingLevel,
			ServiceTier:   turnSess.ServiceTier,
		},
	}, guard)

	if errors.Is(outcome.Err, errScheduleRevoked) {
		outcome.ErrorCode = "revoked"
	}
	state := normalizeDeliveryState(outcome.State)
	finCtx, cancelFin := newFinalizationContext()
	defer cancelFin()
	if state == domain.DeliveryStateNotSent {
		defer e.handleUnsentTurn(finCtx, rt, launchID, stopGen, turnID, isUnsentDeliveryError(outcome))
	}

	if err := e.hitFailpoint(ctx, FailpointAfterDriverSend, cmd.SessionID); err != nil {
		return domain.SubmitInputResult{}, err
	}

	e.commitPublishMu.Lock()
	if work.handoffPath != "" && (state == domain.DeliveryStateDelivered || state == domain.DeliveryStateUncertain) {
		e.clearPendingHandoff(finCtx, cmd.SessionID, work.handoffPath)
	}
	finEvents, err := e.store.FinishDelivery(finCtx, work.attemptID, state, outcome.ErrorCode)
	if err != nil {
		e.commitPublishMu.Unlock()
		return domain.SubmitInputResult{}, err
	}
	e.publishSessionAndShell(finEvents...)
	var seq int64
	for _, ev := range finEvents {
		if ev.SessionID == cmd.SessionID {
			seq = ev.Seq
		}
	}
	e.commitPublishMu.Unlock()

	return domain.SubmitInputResult{
		CommandID:         cmd.CommandID,
		Mode:              domain.InputModeSend,
		Accepted:          true,
		Replayed:          false,
		DeliveryAttemptID: work.attemptID,
		DeliveryState:     state,
		Seq:               seq,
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

func (e *Engine) submitSteerInput(ctx context.Context, cmd domain.SubmitInputCmd, secretRefs []domain.SecretFileRef, bodyHash string, sess domain.Session, rt *sessionRuntime, target directInputTarget, finishIntake func()) (domain.SubmitInputResult, error) {
	if err := e.checkDriverSupportsSteer(ctx, sess.Harness); err != nil {
		return domain.SubmitInputResult{}, err
	}
	if err := validateSteerTarget(target, ""); err != nil {
		return domain.SubmitInputResult{}, err
	}
	return e.executeSteerDelivery(ctx, steerDeliveryParams{
		commandID:     cmd.CommandID,
		bodyHash:      bodyHash,
		sessionID:     cmd.SessionID,
		text:          cmd.Text,
		attachments:   cmd.Attachments,
		secretRefs:    secretRefs,
		secretFileIDs: cmd.SecretFileIDs,
		rt:            rt,
		target:        target,
		finishIntake:  finishIntake,
	})
}

func (e *Engine) deliveryGuard(rt *sessionRuntime, launchID int64, attemptID string, validateLocked func() error) domain.DeliveryGuard {
	validate := func() error {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if e.isAdmissionClosed() {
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
		rt.idleSince = time.Now()
		rt.turnID = ""
	}
}

func (e *Engine) markSessionRunningIfCurrent(ctx context.Context, rt *sessionRuntime, launchID int64, stopGen uint64, turnID string) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.mu.Lock()
	canRun := rt.isCurrentTurnLocked(launchID, stopGen, turnID) && !e.isAdmissionClosed()
	if canRun {
		rt.status = domain.SessionStatusRunning
	}
	rt.mu.Unlock()

	if canRun {
		_, _, _ = e.updateSessionRuntimeLocked(ctx, rt.sessionID, domain.SessionStatusRunning)
	}
}

func isUnsentDeliveryError(outcome domain.DeliveryOutcome) bool {
	if errors.Is(outcome.Err, domain.ErrLaunchSuperseded) || errors.Is(outcome.Err, domain.ErrQueuePaused) {
		return false
	}
	switch outcome.ErrorCode {
	case "superseded", "launch_superseded", "stopped", "queue_paused", "aborted":
		return false
	default:
		return true
	}
}

func (e *Engine) markUnsentTurnErrorIfCurrent(ctx context.Context, rt *sessionRuntime, stopGen uint64, turnID string) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.lockWriteState()
	shouldUpdate := !rt.deleted && !rt.stopping && rt.stopGen == stopGen &&
		rt.turnActive && rt.turnID == turnID && !rt.queuePaused && !e.isShuttingDown()
	if shouldUpdate {
		rt.turnActive = false
		rt.idleSince = time.Now()
		rt.turnID = ""
		rt.status = domain.SessionStatusError
	}
	rt.unlockWriteState()

	if shouldUpdate {
		_, _, _ = e.updateSessionRuntimeLocked(ctx, rt.sessionID, domain.SessionStatusError)
	}
}

func (e *Engine) handleUnsentTurn(ctx context.Context, rt *sessionRuntime, launchID int64, stopGen uint64, turnID string, markError bool) {
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	rt.lockWriteState()
	shouldUpdate := rt.isCurrentTurnLocked(launchID, stopGen, turnID) && !e.isShuttingDown()
	var nextStatus domain.SessionStatus
	if shouldUpdate {
		rt.turnActive = false
		rt.idleSince = time.Now()
		rt.turnID = ""
		nextStatus = domain.SessionStatusIdle
		if rt.queuePaused {
			nextStatus = domain.SessionStatusInterrupted
		} else if markError {
			nextStatus = domain.SessionStatusError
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

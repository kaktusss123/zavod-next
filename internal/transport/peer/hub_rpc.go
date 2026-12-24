package peer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// FetchShellSnapshot requests a fresh stateless shell snapshot from an online peer.
func (h *Hub) FetchShellSnapshot(ctx context.Context, nodeID string) (domain.ShellSnapshot, error) {
	var snap domain.ShellSnapshot
	if err := h.callRPC(ctx, nodeID, MethodShellSnapshot, nil, &snap); err != nil {
		return domain.ShellSnapshot{}, err
	}
	return normalizeShellSnapshot(nodeID, snap), nil
}

// SubscribeSession opens a remote SessionSubscription over the peer tunnel.
func (h *Hub) SubscribeSession(ctx context.Context, nodeID, sessionID, afterEpoch string, afterSeq int64) (domain.SessionSubscription, error) {
	return h.subscribeSession(ctx, nodeID, sessionID, afterEpoch, afterSeq, domain.SessionHistoryOpts{}, nil)
}

// SupportsSessionHistory reports whether the current tunnel negotiated pages.
func (h *Hub) SupportsSessionHistory(nodeID string) bool {
	pc, ok := h.getPeer(nodeID)
	return ok && pc.historyPages
}

// StreamSessionHistory uses pages on capable tunnels and falls back to the
// existing subscription contract when the other side lacks this capability.
func (h *Hub) StreamSessionHistory(ctx context.Context, nodeID, sessionID, afterEpoch string, afterSeq int64, opts domain.SessionHistoryOpts, send func(context.Context, domain.SessionHistoryPage) error) (domain.SessionSubscription, error) {
	return h.subscribeSession(ctx, nodeID, sessionID, afterEpoch, afterSeq, opts, send)
}

func (h *Hub) subscribeSession(ctx context.Context, nodeID, sessionID, afterEpoch string, afterSeq int64, opts domain.SessionHistoryOpts, send func(context.Context, domain.SessionHistoryPage) error) (domain.SessionSubscription, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return nil, domain.ErrNodeOffline
	}

	subID := uuid.NewString()
	sub := newRemoteSessionSub(subID, nodeID, pc, defaultRemoteSubBufSize)
	paged := send != nil && pc.historyPages
	historyCtx := ctx
	if paged {
		var cancel context.CancelCauseFunc
		historyCtx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		sub.cancelHistory = cancel
		sub.historyCh = make(chan json.RawMessage, 1)
	}

	if !pc.registerSessionSub(sub) {
		return nil, domain.ErrNodeOffline
	}

	payload, err := marshalPayload(subSessionStartReq{
		SessionID:       sessionID,
		AfterEpoch:      afterEpoch,
		AfterSeq:        afterSeq,
		HistoryPages:    paged,
		DeferToolBodies: paged && opts.DeferToolBodies,
	})
	if err != nil {
		pc.removeSessionSub(subID, false)
		return nil, err
	}

	sent, err := pc.writeChecked(ctx, Envelope{
		Type:    FrameSubSessionStart,
		ID:      subID,
		Payload: payload,
	})
	if err != nil {
		pc.removeSessionSub(subID, false)
		sub.closeLocal(err)
		if !sent {
			return nil, domain.ErrNodeOffline
		}
		return nil, domain.ErrPeerUncertain
	}

	if paged {
		err := h.receiveSessionHistory(historyCtx, sub, send)
		if cause := context.Cause(historyCtx); cause != nil {
			err = cause
		}
		if errors.Is(err, errHistoryResync) {
			return sub, nil
		}
		if err != nil {
			sub.Close()
			return nil, err
		}
		return sub, nil
	}

	waitCtx, cancel := context.WithTimeout(ctx, h.rpcTimeout)
	defer cancel()

	select {
	case res := <-sub.initCh:
		if res.err != nil {
			pc.removeSessionSub(subID, false)
			sub.closeLocal(res.err)
			return nil, res.err
		}
		return sub, nil
	case <-waitCtx.Done():
		pc.removeSessionSub(subID, true)
		sub.closeLocal(domain.ErrPeerUncertain)
		return nil, domain.ErrPeerUncertain
	}
}

func (h *Hub) CreateSession(ctx context.Context, nodeID string, cmd domain.CreateSessionCmd) (domain.CreateSessionResult, error) {
	var wantTask *domain.SessionTask
	if cmd.Task != nil {
		normalized, err := domain.NormalizeSessionTask(cmd.Task)
		if err != nil {
			return domain.CreateSessionResult{}, err
		}
		cmd.Task = normalized
		wantTask = normalized
		pc, ok := h.getPeer(nodeID)
		if !ok {
			return domain.CreateSessionResult{}, domain.ErrNodeOffline
		}
		if !pc.nodeInfoSnapshot().SupportsSessionTask {
			return domain.CreateSessionResult{}, fmt.Errorf("%w: peer does not support session task", domain.ErrUnsupportedCapability)
		}
	}
	if cmd.Kind == domain.SessionKindSubagent {
		pc, ok := h.getPeer(nodeID)
		if !ok {
			return domain.CreateSessionResult{}, domain.ErrNodeOffline
		}
		if !pc.nodeInfoSnapshot().SupportsSubagentSessions {
			return domain.CreateSessionResult{}, fmt.Errorf("%w: peer %q does not support subagent sessions", domain.ErrUnsupportedCapability, nodeID)
		}
	}
	var res domain.CreateSessionResult
	method := MethodCreateSession
	if cmd.RequiresGitPreparation() {
		// Legacy create handlers ignore unknown fields. They must reject this
		// request instead of creating a branch from a different commit.
		method = MethodCreatePreparedSession
	}
	err := h.callRPC(ctx, nodeID, method, cmd, &res)
	if err != nil {
		return res, err
	}
	if cmd.Kind == domain.SessionKindSubagent && res.Session.Kind != domain.SessionKindSubagent {
		return domain.CreateSessionResult{}, fmt.Errorf("%w: peer did not confirm subagent session kind", domain.ErrUnsupportedCapability)
	}
	if wantTask != nil && !res.Session.Task.Equal(wantTask) {
		return domain.CreateSessionResult{}, fmt.Errorf("%w: peer did not confirm session task", domain.ErrUnsupportedCapability)
	}
	return res, nil
}

func (h *Hub) PatchSession(ctx context.Context, nodeID string, cmd domain.PatchSessionCmd) (domain.Session, error) {
	if err := cmd.Validate(); err != nil {
		return domain.Session{}, err
	}
	var res domain.Session
	if cmd.GuardedArchive != nil {
		err := h.callRPC(ctx, nodeID, MethodGuardedArchive, guardedArchiveReq{
			SessionID:      cmd.SessionID,
			GuardedArchive: *cmd.GuardedArchive,
		}, &res)
		if err != nil {
			return domain.Session{}, err
		}
		wantArchived := cmd.GuardedArchive.Action == domain.GuardedArchiveActionHide
		if res.ArchiveRevision == nil || *res.ArchiveRevision < 1 || (res.ArchivedAt != nil) != wantArchived {
			return domain.Session{}, fmt.Errorf("%w: peer did not confirm guarded archive transition", domain.ErrConflict)
		}
		return res, nil
	}
	if cmd.Snooze != nil || cmd.TaskPatch != nil {
		pc, ok := h.getPeer(nodeID)
		if !ok {
			return domain.Session{}, domain.ErrNodeOffline
		}
		info := pc.nodeInfoSnapshot()
		if cmd.Snooze != nil && !info.SupportsServerSnooze {
			return domain.Session{}, fmt.Errorf("%w: peer does not support server snooze", domain.ErrUnsupportedCapability)
		}
		if cmd.TaskPatch != nil && !info.SupportsSessionTask {
			return domain.Session{}, fmt.Errorf("%w: peer does not support session task", domain.ErrUnsupportedCapability)
		}
	}
	err := h.callRPC(ctx, nodeID, MethodPatchSession, cmd, &res)
	if err != nil {
		return domain.Session{}, err
	}
	if cmd.Snooze != nil {
		switch cmd.Snooze.Mode {
		case domain.SessionSnoozeModeForever:
			if !res.SnoozeIndefinite {
				return domain.Session{}, fmt.Errorf("%w: peer did not confirm indefinite snooze", domain.ErrUnsupportedCapability)
			}
		case domain.SessionSnoozeModeTimed:
			if res.SnoozedUntil == nil {
				return domain.Session{}, fmt.Errorf("%w: peer did not confirm timed snooze", domain.ErrUnsupportedCapability)
			}
		}
	}
	if cmd.TaskPatch != nil {
		want, err := domain.NormalizeSessionTask(cmd.TaskPatch.Task)
		if err != nil {
			return domain.Session{}, err
		}
		if !res.Task.Equal(want) {
			return domain.Session{}, fmt.Errorf("%w: peer did not confirm session task update", domain.ErrUnsupportedCapability)
		}
	}
	return res, nil
}

func (h *Hub) DeleteSession(ctx context.Context, nodeID, sessionID string) error {
	return h.callRPC(ctx, nodeID, MethodDeleteSession, sessionIDReq{SessionID: sessionID}, nil)
}

func (h *Hub) ListSecretFiles(ctx context.Context, nodeID, sessionID string) ([]domain.SecretFile, error) {
	var res []domain.SecretFile
	if err := h.callRPC(ctx, nodeID, MethodListSecretFiles, sessionIDReq{SessionID: sessionID}, &res); err != nil {
		return nil, err
	}
	if res == nil {
		res = []domain.SecretFile{}
	}
	return res, nil
}

func (h *Hub) SubmitInput(ctx context.Context, nodeID string, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	var res domain.SubmitInputResult
	err := h.callRPC(ctx, nodeID, MethodSubmitInput, cmd, &res)
	return res, err
}

func (h *Hub) SteerSession(ctx context.Context, nodeID string, cmd domain.SteerSessionCmd) (domain.SubmitInputResult, error) {
	if err := cmd.Validate(); err != nil {
		return domain.SubmitInputResult{}, err
	}
	pc, err := h.getGuardedDeliveryPeer(nodeID)
	if err != nil {
		return domain.SubmitInputResult{}, err
	}
	var res domain.SubmitInputResult
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodSteerSession, cmd, nil, &res); err != nil {
		return domain.SubmitInputResult{}, err
	}
	if !res.Accepted || res.CommandID != cmd.CommandID || res.Mode != domain.InputModeSteer ||
		res.DeliveryAttemptID == "" || !res.DeliveryState.Valid() {
		return domain.SubmitInputResult{}, fmt.Errorf("%w: peer returned invalid steer response", domain.ErrPeerUncertain)
	}
	return res, nil
}

func (h *Hub) UpdateQueuedMessage(ctx context.Context, nodeID, sessionID, msgID, text string) (domain.QueuedMessage, error) {
	var res domain.QueuedMessage
	err := h.callRPC(ctx, nodeID, MethodUpdateQueuedMessage, updateQueuedReq{
		SessionID: sessionID,
		MsgID:     msgID,
		Text:      text,
	}, &res)
	return res, err
}

func (h *Hub) UpdateQueuedMessageVersion(ctx context.Context, nodeID, sessionID, msgID string, expectedVersion int64, text string) (domain.QueuedMessage, error) {
	if sessionID == "" || msgID == "" {
		return domain.QueuedMessage{}, fmt.Errorf("%w: sessionId and msgId are required", domain.ErrBadRequest)
	}
	if expectedVersion < 1 {
		return domain.QueuedMessage{}, fmt.Errorf("%w: expected version must be >= 1", domain.ErrBadRequest)
	}
	pc, err := h.getGuardedDeliveryPeer(nodeID)
	if err != nil {
		return domain.QueuedMessage{}, err
	}
	var res domain.QueuedMessage
	err = h.callRPCOnPeer(ctx, pc, MethodUpdateQueuedMessageVersion, updateQueuedVersionReq{
		SessionID:       sessionID,
		MsgID:           msgID,
		ExpectedVersion: expectedVersion,
		Text:            text,
	}, nil, &res)
	if err != nil {
		return domain.QueuedMessage{}, err
	}
	if res.ID != msgID || res.SessionID != sessionID || res.Version <= expectedVersion {
		return domain.QueuedMessage{}, fmt.Errorf("%w: peer did not confirm versioned queue update", domain.ErrConflict)
	}
	return res, nil
}

func (h *Hub) DeleteQueuedMessage(ctx context.Context, nodeID, sessionID, msgID string) error {
	return h.callRPC(ctx, nodeID, MethodDeleteQueuedMessage, deleteQueuedReq{
		SessionID: sessionID,
		MsgID:     msgID,
	}, nil)
}

func (h *Hub) DeleteQueuedMessageVersion(ctx context.Context, nodeID, sessionID, msgID string, expectedVersion int64) error {
	if sessionID == "" || msgID == "" {
		return fmt.Errorf("%w: sessionId and msgId are required", domain.ErrBadRequest)
	}
	if expectedVersion < 1 {
		return fmt.Errorf("%w: expected version must be >= 1", domain.ErrBadRequest)
	}
	pc, err := h.getGuardedDeliveryPeer(nodeID)
	if err != nil {
		return err
	}
	return h.callRPCOnPeer(ctx, pc, MethodDeleteQueuedMessageVersion, deleteQueuedVersionReq{
		SessionID:       sessionID,
		MsgID:           msgID,
		ExpectedVersion: expectedVersion,
	}, nil, nil)
}

func (h *Hub) ResumeQueue(ctx context.Context, nodeID, sessionID string) error {
	return h.callRPC(ctx, nodeID, MethodResumeQueue, sessionIDReq{SessionID: sessionID}, nil)
}

func (h *Hub) ResumeQueueGuarded(ctx context.Context, nodeID string, cmd domain.ResumeQueueGuardedCmd) error {
	if err := cmd.Validate(); err != nil {
		return err
	}
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.ErrNodeOffline
	}
	if !pc.supportsGuardedResume() {
		return fmt.Errorf("%w: peer %q does not support guarded queue resume", domain.ErrUnsupportedCapability, nodeID)
	}
	return h.callRPCOnPeer(ctx, pc, MethodResumeQueueGuarded, cmd, nil, nil)
}

func (h *Hub) StopSession(ctx context.Context, nodeID, sessionID string) error {
	return h.callRPC(ctx, nodeID, MethodStopSession, sessionIDReq{SessionID: sessionID}, nil)
}

func (h *Hub) RestartSession(ctx context.Context, nodeID, sessionID string) error {
	return h.callRPC(ctx, nodeID, MethodRestartSession, sessionIDReq{SessionID: sessionID}, nil)
}

func (h *Hub) RespondDialog(ctx context.Context, nodeID string, cmd domain.RespondDialogCmd) (domain.RespondDialogResult, error) {
	var res domain.RespondDialogResult
	err := h.callRPC(ctx, nodeID, MethodRespondDialog, cmd, &res)
	return res, err
}

func (h *Hub) AttachProject(ctx context.Context, nodeID, sessionID, rawPath string) (domain.ProjectRef, error) {
	var res domain.ProjectRef
	err := h.callRPC(ctx, nodeID, MethodAttachProject, attachProjectReq{
		SessionID: sessionID,
		RawPath:   rawPath,
	}, &res)
	return res, err
}

func (h *Hub) DetachProject(ctx context.Context, nodeID, sessionID, projectName string) error {
	return h.callRPC(ctx, nodeID, MethodDetachProject, detachProjectReq{
		SessionID:   sessionID,
		ProjectName: projectName,
	}, nil)
}

func (h *Hub) InspectWorkspace(ctx context.Context, nodeID, sessionID string) (domain.WorkspaceView, error) {
	var res domain.WorkspaceView
	err := h.callRPC(ctx, nodeID, MethodInspectWorkspace, sessionIDReq{SessionID: sessionID}, &res)
	return res, err
}

func (h *Hub) LocalDiff(ctx context.Context, nodeID, sessionID string, opts domain.DiffOpts) (domain.WorkspaceDiff, error) {
	var res domain.WorkspaceDiff
	err := h.callRPC(ctx, nodeID, MethodLocalDiff, localDiffReq{
		SessionID: sessionID,
		Opts:      opts,
	}, &res)
	if err != nil {
		return domain.WorkspaceDiff{}, err
	}
	if opts.Mode != "" && opts.Mode != domain.DiffModeWorking && res.Mode == "" {
		return domain.WorkspaceDiff{}, domain.ErrUnsupportedCapability
	}
	return res, nil
}

func (h *Hub) ReadFile(ctx context.Context, nodeID, sessionID, reqPath string) (domain.FileContent, error) {
	var res domain.FileContent
	err := h.callRPC(ctx, nodeID, MethodReadFile, readFileReq{
		SessionID: sessionID,
		ReqPath:   reqPath,
	}, &res)
	return res, err
}

func (h *Hub) ReadFileAtRef(ctx context.Context, nodeID, sessionID, reqPath, ref string) (domain.FileContent, error) {
	var res domain.FileContent
	err := h.callRPC(ctx, nodeID, MethodReadFileAtRef, readFileReq{
		SessionID: sessionID,
		ReqPath:   reqPath,
		Ref:       ref,
	}, &res)
	if err != nil {
		return domain.FileContent{}, err
	}
	if strings.TrimSpace(ref) != "" && strings.TrimSpace(res.Ref) == "" {
		return domain.FileContent{}, domain.ErrUnsupportedCapability
	}
	return res, nil
}

func (h *Hub) ResolveSessionFile(ctx context.Context, nodeID, sessionID, reqPath string) (domain.ResolveSessionFileResult, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.ResolveSessionFileResult{}, domain.ErrNodeOffline
	}
	var res domain.ResolveSessionFileResult
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodResolveSessionFile, resolveSessionFileReq{
		SessionID: sessionID,
		ReqPath:   reqPath,
	}, nil, &res); err != nil {
		if errors.Is(err, domain.ErrBadRequest) && strings.Contains(err.Error(), "unknown peer method") {
			return domain.ResolveSessionFileResult{}, fmt.Errorf("%w: peer %q does not support relative file resolution", domain.ErrUnsupportedCapability, nodeID)
		}
		return domain.ResolveSessionFileResult{}, err
	}
	if res.Candidates == nil {
		res.Candidates = []domain.ResolvedFileCandidate{}
	}
	return res, nil
}

func (h *Hub) SearchSessionFiles(ctx context.Context, nodeID, sessionID, query string, limit int) (domain.ProjectFileSearchResult, error) {
	var res domain.ProjectFileSearchResult
	err := h.callRPC(ctx, nodeID, MethodSearchSessionFiles, searchSessionFilesReq{
		SessionID: sessionID,
		Query:     query,
		Limit:     limit,
	}, &res)
	return res, err
}

func (h *Hub) SearchProjectFiles(ctx context.Context, nodeID string, projectPaths []string, query string, limit int) (domain.ProjectFileSearchResult, error) {
	var res domain.ProjectFileSearchResult
	err := h.callRPC(ctx, nodeID, MethodSearchProjectFiles, searchProjectFilesReq{
		ProjectPaths: projectPaths,
		Query:        query,
		Limit:        limit,
	}, &res)
	return res, err
}

func (h *Hub) ListHarnessCommands(ctx context.Context, nodeID, harness, sessionID string, projectPaths []string) (domain.HarnessCommandCatalog, error) {
	var res domain.HarnessCommandCatalog
	err := h.callRPC(ctx, nodeID, MethodListHarnessCommands, listHarnessCommandsReq{
		Harness:      harness,
		SessionID:    sessionID,
		ProjectPaths: projectPaths,
	}, &res)
	return res, err
}

func (h *Hub) SaveUpload(ctx context.Context, nodeID, sessionID, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.AttachmentRef{}, domain.ErrNodeOffline
	}
	req := saveUploadReq{SessionID: sessionID, Filename: filename, MimeType: mimeType}
	if pc.fileStreams {
		var res domain.AttachmentRef
		if _, err := h.streamUploadToPeer(ctx, pc, MethodSaveUpload, req, content, &res); err != nil {
			return domain.AttachmentRef{}, err
		}
		return res, nil
	}
	data, err := h.readBoundedUpload(content)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	pc, ok = h.getPeer(nodeID)
	if !ok {
		return domain.AttachmentRef{}, domain.ErrNodeOffline
	}
	return h.sendUploadRPC(ctx, pc, MethodSaveUpload, req, data, false)
}

func (h *Hub) readBoundedUpload(content io.Reader) ([]byte, error) {
	if content == nil {
		return nil, fmt.Errorf("%w: upload content is required", domain.ErrBadRequest)
	}
	limit := h.maxUploadBytes
	if limit <= 0 {
		limit = domain.DefaultMaxUploadBytes
	}
	limited := io.LimitReader(content, limit+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		if errors.Is(err, domain.ErrPayloadTooLarge) {
			return nil, domain.ErrPayloadTooLarge
		}
		return nil, fmt.Errorf("%w: read upload: %w", domain.ErrBadRequest, err)
	}
	if int64(len(data)) > limit {
		return nil, domain.ErrPayloadTooLarge
	}
	return data, nil
}

func (h *Hub) sendUploadRPC(
	ctx context.Context,
	pc *peerConn,
	method string,
	req saveUploadReq,
	data []byte,
	strict bool,
) (domain.AttachmentRef, error) {
	var uploadData []byte
	if pc.binaryFrames {
		uploadData = data
		if uploadData == nil {
			uploadData = []byte{}
		}
	} else {
		req.Data = data
	}
	var res domain.AttachmentRef
	var err error
	if strict {
		err = h.callStrictRPCOnPeer(ctx, pc, method, req, uploadData, &res)
	} else {
		err = h.callRPCOnPeer(ctx, pc, method, req, uploadData, &res)
	}
	return res, err
}

func (h *Hub) getPeer(nodeID string) (*peerConn, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	pc := h.peers[nodeID]
	if confirmed := confirmedPeerLocked(pc); confirmed != nil {
		return confirmed, true
	}
	// With no live confirmed tunnel, writes can wait behind hello.ack.
	if pc != nil && pc.handshaking && !pc.isClosed() {
		return pc, true
	}
	return nil, false
}

func (h *Hub) getGuardedDeliveryPeer(nodeID string) (*peerConn, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return nil, domain.ErrNodeOffline
	}
	if !pc.supportsGuardedDelivery() {
		return nil, fmt.Errorf("%w: peer %q does not support guarded delivery", domain.ErrBadRequest, nodeID)
	}
	return pc, nil
}

func (h *Hub) callRPC(ctx context.Context, nodeID, method string, reqPayload any, respOut any) error {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.ErrNodeOffline
	}

	return h.callRPCOnPeer(ctx, pc, method, reqPayload, nil, respOut)
}

func (h *Hub) callRPCOnPeer(ctx context.Context, pc *peerConn, method string, reqPayload any, uploadData []byte, respOut any) error {
	payload, err := h.callRPCRaw(ctx, pc, method, reqPayload, uploadData)
	if err != nil {
		return err
	}
	if respOut != nil && len(payload) > 0 {
		if err := json.Unmarshal(payload, respOut); err != nil {
			return fmt.Errorf("decode rpc response %s: %w", method, err)
		}
	}
	return nil
}

func (h *Hub) callRPCRaw(ctx context.Context, pc *peerConn, method string, reqPayload any, uploadData []byte) (json.RawMessage, error) {
	timeout := h.rpcTimeout
	submission, isSubmission := reqPayload.(domain.IntakeSubmission)
	if method == MethodCreatePreparedSession || (isSubmission && intakePreparesProjects(submission.Request)) {
		timeout = max(timeout, 130*time.Second)
	}
	return h.callRPCRawWithTimeout(ctx, pc, timeout, method, reqPayload, uploadData)
}

func (h *Hub) callRPCRawWithTimeout(ctx context.Context, pc *peerConn, timeout time.Duration, method string, reqPayload any, uploadData []byte) (json.RawMessage, error) {
	rawReq, err := marshalPayload(reqPayload)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal rpc request: %w", domain.ErrBadRequest, err)
	}

	reqID := uuid.NewString()
	respCh := make(chan rpcResult, 1)
	if !pc.registerPendingRPC(reqID, respCh) {
		return nil, domain.ErrNodeOffline
	}

	env := Envelope{Type: FrameRPCRequest, ID: reqID, Method: method, Payload: rawReq}
	sent, writeErr := pc.writeRPCRequest(ctx, env, uploadData)
	if writeErr != nil {
		pc.removePendingRPC(reqID)
		if !sent {
			if errors.Is(writeErr, domain.ErrPayloadTooLarge) {
				return nil, writeErr
			}
			return nil, domain.ErrNodeOffline
		}
		return nil, domain.ErrPeerUncertain
	}

	if timeout <= 0 {
		timeout = h.rpcTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case res := <-respCh:
		if res.disconnected {
			return nil, domain.ErrPeerUncertain
		}
		if res.err != nil {
			return nil, res.err
		}
		return res.payload, nil
	case <-waitCtx.Done():
		pc.removePendingRPC(reqID)
		return nil, domain.ErrPeerUncertain
	}
}

func (pc *peerConn) writeRPCRequest(ctx context.Context, env Envelope, uploadData []byte) (bool, error) {
	if uploadData == nil {
		return pc.writeChecked(ctx, env)
	}
	raw, err := encodeBinaryFrame(binaryHeader{Envelope: env}, uploadData)
	if err != nil {
		return false, err
	}
	return pc.writeFrame(ctx, websocket.MessageBinary, raw)
}

package peer

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/history"
)

var errDeliveryInvalidated = errors.New("session delivery invalidated")

type clientSubEntry struct {
	cancel     context.CancelFunc
	historyAck history.Ack
}

// localResponder serves incoming caller frames (RPCs and shell/session subscriptions)
// against the local EngineService, serializing all outgoing frames through writeFrameFn.
type localResponder struct {
	devices         func(context.Context, DeviceRequest) (DeviceResponse, error)
	ctx             context.Context
	engine          domain.EngineService
	writeFrameFn    func(ctx context.Context, gate <-chan struct{}, messageType websocket.MessageType, raw []byte) error
	closeNowFn      func()
	writeTimeout    time.Duration
	binaryFrames    bool
	historyPages    bool
	scheduleVersion int

	subMu       sync.Mutex
	stopped     bool
	shellSub    *clientSubEntry
	sessionSubs map[string]*clientSubEntry
	streams     map[string]*responderStream
}

func newLocalResponder(
	ctx context.Context,
	engine domain.EngineService,
	writeFrameFn func(ctx context.Context, gate <-chan struct{}, messageType websocket.MessageType, raw []byte) error,
	closeNowFn func(),
	writeTimeout time.Duration,
	binaryFrames bool,
	historyPages bool,
) *localResponder {
	if writeTimeout <= 0 {
		writeTimeout = defaultPeerWriteTimeout
	}
	return &localResponder{
		ctx:          ctx,
		engine:       engine,
		writeFrameFn: writeFrameFn,
		closeNowFn:   closeNowFn,
		writeTimeout: writeTimeout,
		binaryFrames: binaryFrames,
		historyPages: historyPages,
		sessionSubs:  make(map[string]*clientSubEntry),
		streams:      make(map[string]*responderStream),
	}
}

func (s *localResponder) isStopped() bool {
	s.subMu.Lock()
	stopped := s.stopped
	s.subMu.Unlock()
	return stopped
}

func (s *localResponder) handleFrame(ctx context.Context, env Envelope, wg *sync.WaitGroup) bool {
	if s.isStopped() {
		return false
	}
	switch env.Type {
	case FrameRPCRequest:
		wg.Add(1)
		go func(req Envelope) {
			defer wg.Done()
			s.handleRPC(ctx, req, nil)
		}(env)
		return true

	case FrameSubShellStart:
		s.startShellSub(ctx, wg)
		return true

	case FrameSubShellStop:
		s.stopShellSub()
		return true

	case FrameSubSessionStart:
		s.startSessionSub(ctx, env, wg)
		return true

	case FrameSessionHistoryAck:
		s.ackSessionHistory(env)
		return true

	case FrameSubSessionStop:
		s.stopSessionSub(env.ID)
		return true

	case FrameStreamOpen:
		s.handleStreamOpen(ctx, env, wg)
		return true

	case FrameStreamCredit:
		return s.handleStreamCredit(env)

	case FrameStreamClose:
		return s.handleStreamClose(env)

	default:
		return false
	}
}

func (s *localResponder) handleBinaryRPC(ctx context.Context, env Envelope, uploadData []byte, wg *sync.WaitGroup) {
	if s.isStopped() {
		return
	}
	wg.Add(1)
	go func(req Envelope, data []byte) {
		defer wg.Done()
		s.handleRPC(ctx, req, data)
	}(env, uploadData)
}

func (s *localResponder) writeEnvelope(ctx context.Context, env Envelope) error {
	return s.writeEnvelopeGated(ctx, nil, env)
}

func (s *localResponder) writeEnvelopeGated(ctx context.Context, gate <-chan struct{}, env Envelope) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if history.IsInvalidated(gate) {
		return errDeliveryInvalidated
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return s.writeFrame(ctx, gate, websocket.MessageText, raw)
}

func (s *localResponder) writeFrame(ctx context.Context, gate <-chan struct{}, messageType websocket.MessageType, raw []byte) error {
	if len(raw) > defaultTunnelReadLimit {
		return domain.ErrPayloadTooLarge
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if history.IsInvalidated(gate) {
		return errDeliveryInvalidated
	}
	return s.writeFrameFn(ctx, gate, messageType, raw)
}

func (s *localResponder) handleRPC(ctx context.Context, req Envelope, uploadData []byte) {
	if s.isStopped() {
		return
	}
	result, err := s.dispatchRPC(ctx, req.Method, req.Payload, uploadData)
	resp := Envelope{
		Type: FrameRPCResponse,
		ID:   req.ID,
	}
	if err != nil {
		resp.Error = encodeRPCError(err)
	} else if result != nil {
		raw, mErr := marshalPayload(result)
		if mErr != nil {
			resp.Error = encodeRPCError(mErr)
		} else {
			resp.Payload = raw
		}
	}
	if err := s.writeEnvelope(ctx, resp); errors.Is(err, domain.ErrPayloadTooLarge) {
		resp.Payload = nil
		resp.Error = encodeRPCError(err)
		_ = s.writeEnvelope(ctx, resp)
	}
}

func (s *localResponder) dispatchRPC(ctx context.Context, method string, raw json.RawMessage, uploadData []byte) (any, error) {
	eng := s.engine
	switch method {
	case methodDevices:
		var request DeviceRequest
		if s.devices == nil || json.Unmarshal(raw, &request) != nil {
			return nil, domain.ErrBadRequest
		}
		return s.devices(ctx, request)
	case MethodNodeInfo:
		var req nodeInfoReq
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &req)
		}
		if req.Refresh {
			if svc, ok := eng.(domain.NodeCapabilitiesService); ok {
				return svc.RefreshNodeInfo(ctx)
			}
		}
		return eng.NodeInfo(ctx)
	case methodAcceptCommand, methodGetCommandReceipt, methodAcceptCommandUpload:
		return s.dispatchCommandRPC(ctx, method, raw, uploadData)

	case MethodListProjectPaths:
		paths, err := eng.ListProjectPaths(ctx)
		if err != nil {
			return nil, err
		}
		if paths == nil {
			paths = []string{}
		}
		return knownProjectsResp{Paths: paths}, nil

	case MethodGetProjectCatalog:
		svc, ok := eng.(domain.ProjectDiscoveryService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		return svc.GetProjectCatalog(ctx)

	case MethodGetProjectBranches:
		svc, ok := eng.(domain.ProjectBranchReader)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var path string
		if err := json.Unmarshal(raw, &path); err != nil {
			return nil, domain.ErrBadRequest
		}
		return svc.ProjectBranches(ctx, path)

	case MethodListDirectories:
		svc, ok := eng.(domain.ProjectDiscoveryService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req listDirectoriesReq
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		return svc.ListDirectories(ctx, req.Path, req.IncludeHidden)

	case MethodCloneProject:
		svc, ok := eng.(domain.ProjectCloneService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req domain.CloneProjectRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		return svc.CloneProject(ctx, req)

	case MethodStartProjectClone:
		svc, ok := eng.(domain.ProjectCloneJobService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req domain.CloneProjectRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		return svc.StartProjectClone(ctx, req)

	case MethodListProjectClones:
		svc, ok := eng.(domain.ProjectCloneJobService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		jobs, err := svc.ListProjectClones(ctx)
		if err != nil {
			return nil, err
		}
		if jobs == nil {
			jobs = []domain.ProjectCloneJob{}
		}
		return jobs, nil

	case MethodCancelProjectClone:
		svc, ok := eng.(domain.ProjectCloneJobService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req cancelProjectCloneReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.CancelProjectClone(ctx, req.JobID)

	case MethodSearchSessions:
		svc, ok := eng.(domain.SessionSearchService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req searchSessionsReq
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		return svc.SearchSessions(ctx, req.Query, req.Limit, req.IncludeArchived)

	case MethodListSessions:
		svc, ok := eng.(domain.SessionReadService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var filter domain.SessionListFilter
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &filter); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		rows, err := svc.ListSessions(ctx, filter)
		return s.scheduleSummaries(rows), err

	case MethodGetSessionDetail:
		svc, ok := eng.(domain.SessionReadService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.GetSessionDetail(ctx, req.SessionID)

	case MethodReadSessionMessages:
		svc, ok := eng.(domain.SessionReadService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req readSessionMessagesReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.ReadSessionMessages(ctx, req.SessionID, req.Opts)

	case MethodGetToolCallDetails:
		svc, ok := eng.(domain.SessionReadService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req getToolCallDetailsReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.GetToolCallDetails(ctx, req.SessionID, req.StreamID, req.TurnID, req.ToolCallID)

	case MethodGetNodeSettings:
		svc, ok := eng.(domain.NodeSettingsService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		return svc.GetNodeSettings(ctx)

	case MethodUpdateNodeSettings:
		svc, ok := eng.(domain.NodeSettingsService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req domain.UpdateNodeSettingsRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		return svc.UpdateNodeSettings(ctx, req)

	case MethodRegenerateSessionTitle:
		svc, ok := eng.(domain.SessionTitleService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.RegenerateSessionTitle(ctx, req.SessionID)

	case MethodGetAgySharedPermissions, MethodUpdateAgySharedPermissions:
		svc, ok := eng.(domain.AgySharedPermissionsService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		if method == MethodGetAgySharedPermissions {
			return svc.GetAgySharedPermissions(ctx)
		}
		var req domain.UpdateAgySharedPermissionsRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, domain.ErrBadRequest
		}
		return svc.UpdateAgySharedPermissions(ctx, req)

	case MethodGetUpdateStatus:
		svc, ok := eng.(domain.NodeUpdateService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		return svc.GetUpdateStatus(ctx)

	case MethodCheckUpdates:
		svc, ok := eng.(domain.NodeUpdateService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		return svc.CheckForUpdates(ctx)

	case MethodSetUpdateChannel:
		svc, ok := eng.(domain.NodeUpdateService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req setUpdateChannelReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.SetUpdateChannel(ctx, req.Channel)

	case MethodApplyUpdate:
		svc, ok := eng.(domain.NodeUpdateService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var opts domain.ApplyUpdateOptions
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
			if err := json.Unmarshal(raw, &opts); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		return svc.ApplyUpdate(ctx, opts)

	case MethodShellSnapshot:
		sub, err := eng.SubscribeShell(ctx)
		if err != nil {
			return nil, err
		}
		snap := sub.Snapshot()
		sub.Close()
		snap.Items = s.scheduleSummaries(snap.Items)
		return snap, nil

	case MethodCreateSession, MethodCreatePreparedSession:
		var cmd domain.CreateSessionCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.CreateSession(ctx, cmd)

	case MethodLookupCreateReceipt:
		var req createReceiptReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		sessionID, err := eng.LookupCreateReceipt(ctx, req.CommandID)
		if err != nil {
			return nil, err
		}
		return createReceiptResp{SessionID: sessionID}, nil

	case MethodPatchSession:
		var cmd domain.PatchSessionCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.PatchSession(ctx, cmd)

	case MethodGuardedArchive:
		var req guardedArchiveReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		guarded := req.GuardedArchive
		return eng.PatchSession(ctx, domain.PatchSessionCmd{
			SessionID:      req.SessionID,
			GuardedArchive: &guarded,
		})

	case MethodDeleteSession:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.DeleteSession(ctx, req.SessionID)

	case MethodSubmitInput:
		var req struct {
			domain.SubmitInputCmd
			ExpectedTurnID json.RawMessage `json:"expectedTurnId"`
			QueuedMessage  json.RawMessage `json:"queuedMessage"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		if len(req.ExpectedTurnID) > 0 {
			return nil, fmt.Errorf("%w: expectedTurnId is not supported on %s; use %s", domain.ErrBadRequest, MethodSubmitInput, MethodSteerSession)
		}
		if len(req.QueuedMessage) > 0 {
			return nil, fmt.Errorf("%w: queuedMessage is not supported on %s; use %s", domain.ErrBadRequest, MethodSubmitInput, MethodSteerSession)
		}
		cmd := req.SubmitInputCmd
		cmd.BodyHash = ""
		return eng.SubmitInput(ctx, cmd)

	case MethodSteerSession:
		var req struct {
			domain.SteerSessionCmd
			Mode json.RawMessage `json:"mode"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		if len(req.Mode) > 0 {
			var mode domain.InputMode
			if err := json.Unmarshal(req.Mode, &mode); err != nil || mode != domain.InputModeSteer {
				return nil, fmt.Errorf("%w: mode on %s must be omitted or %q", domain.ErrBadRequest, MethodSteerSession, domain.InputModeSteer)
			}
		}
		cmd := req.SteerSessionCmd
		if err := cmd.Validate(); err != nil {
			return nil, err
		}
		return eng.SteerSession(ctx, cmd)

	case MethodLookupInputReceipt:
		var req inputReceiptReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.LookupInputReceipt(ctx, req.SessionID, req.CommandID)

	case MethodUpdateQueuedMessage:
		var req updateQueuedReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.UpdateQueuedMessage(ctx, req.SessionID, req.MsgID, req.Text)

	case MethodUpdateQueuedMessageVersion:
		var req updateQueuedVersionReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.UpdateQueuedMessageVersion(ctx, req.SessionID, req.MsgID, req.ExpectedVersion, req.Text)

	case MethodDeleteQueuedMessage:
		var req deleteQueuedReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.DeleteQueuedMessage(ctx, req.SessionID, req.MsgID)

	case MethodDeleteQueuedMessageVersion:
		var req deleteQueuedVersionReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.DeleteQueuedMessageVersion(ctx, req.SessionID, req.MsgID, req.ExpectedVersion)

	case MethodResumeQueue:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.ResumeQueue(ctx, req.SessionID)

	case MethodResumeQueueGuarded:
		var cmd domain.ResumeQueueGuardedCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		if err := cmd.Validate(); err != nil {
			return nil, err
		}
		return nil, eng.ResumeQueueGuarded(ctx, cmd)

	case MethodStopSession:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.StopSession(ctx, req.SessionID)

	case MethodRestartSession:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.RestartSession(ctx, req.SessionID)

	case MethodHandoffSession:
		svc, ok := eng.(domain.SessionHandoffService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var cmd domain.HandoffSessionCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.HandoffSession(ctx, cmd)

	case MethodForkSession:
		svc, ok := eng.(domain.SessionForkService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var cmd domain.ForkSessionCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.ForkSession(ctx, cmd)

	case MethodRespondDialog:
		var cmd domain.RespondDialogCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.RespondDialog(ctx, cmd)

	case MethodAttachProject:
		var req attachProjectReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.AttachProject(ctx, req.SessionID, req.RawPath)

	case MethodDetachProject:
		var req detachProjectReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return nil, eng.DetachProject(ctx, req.SessionID, req.ProjectName)

	case MethodInspectWorkspace:
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.InspectWorkspace(ctx, req.SessionID)

	case MethodLocalDiff:
		var req localDiffReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.LocalDiff(ctx, req.SessionID, req.Opts)

	case MethodReadFile, MethodReadFileAtRef:
		var req readFileReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		if method == MethodReadFileAtRef || strings.TrimSpace(req.Ref) != "" {
			if strings.TrimSpace(req.Ref) == "" {
				return nil, fmt.Errorf("%w: ref is required", domain.ErrBadRequest)
			}
			svc, ok := eng.(domain.GitRefFileService)
			if !ok {
				return nil, domain.ErrUnsupportedCapability
			}
			return svc.ReadFileAtRef(ctx, req.SessionID, req.ReqPath, req.Ref)
		}
		return eng.ReadFile(ctx, req.SessionID, req.ReqPath)

	case MethodResolveSessionFile:
		var req resolveSessionFileReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		svc, ok := eng.(domain.RelativeFileResolverService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		return svc.ResolveSessionFile(ctx, req.SessionID, req.ReqPath)

	case MethodSaveUpload, MethodPutUpload:
		var req saveUploadReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		if uploadData != nil {
			req.Data = uploadData
		}
		if method == MethodPutUpload {
			if strings.TrimSpace(req.AttachmentID) == "" {
				return nil, fmt.Errorf("%w: attachmentId is required", domain.ErrBadRequest)
			}
			return eng.PutUpload(ctx, req.SessionID, req.AttachmentID, req.Filename, req.MimeType, bytes.NewReader(req.Data))
		}
		if strings.TrimSpace(req.AttachmentID) != "" {
			return nil, fmt.Errorf("%w: attachmentId is not allowed for %s", domain.ErrBadRequest, MethodSaveUpload)
		}
		return eng.SaveUpload(ctx, req.SessionID, req.Filename, req.MimeType, bytes.NewReader(req.Data))

	case MethodGetUpload:
		var req getUploadReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return eng.GetUpload(ctx, req.SessionID, req.AttachmentID)

	case MethodReadUploadContent:
		svc, ok := eng.(domain.UploadContentService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req getUploadReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		att, data, err := svc.ReadUploadContent(ctx, req.SessionID, req.AttachmentID)
		if err != nil {
			return nil, err
		}
		return uploadContentResp{Attachment: att, Data: data}, nil

	case MethodListSecretFiles:
		svc, ok := eng.(domain.SecretFileService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.ListSecretFiles(ctx, req.SessionID)

	case MethodGetHarnessLaunchConfig:
		svc, ok := eng.(domain.HarnessLaunchConfigService)
		if !ok {
			return nil, fmt.Errorf("%w: harness launch config is not supported", domain.ErrBadRequest)
		}
		return svc.GetHarnessLaunchConfig(ctx)

	case MethodSetHarnessLaunchConfig:
		svc, ok := eng.(domain.HarnessLaunchConfigService)
		if !ok {
			return nil, fmt.Errorf("%w: harness launch config is not supported", domain.ErrBadRequest)
		}
		var cfg domain.NodeHarnessLaunchConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.SetHarnessLaunchConfig(ctx, cfg)

	case methodLookupJiraIssues:
		provider, ok := eng.(domain.AtlassianProvider)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req domain.JiraLookup
		if jsonv2.Unmarshal(raw, &req, jsonv2.RejectUnknownMembers(true)) != nil {
			return nil, domain.ErrBadRequest
		}
		return provider.LookupJiraIssues(ctx, req)

	case methodAtlassian:
		provider, ok := eng.(domain.AtlassianProvider)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var cmd domain.AtlassianCommand
		if jsonv2.Unmarshal(raw, &cmd, jsonv2.RejectUnknownMembers(true)) != nil {
			return nil, domain.ErrBadRequest
		}
		return provider.ManageAtlassian(ctx, cmd)

	case MethodGetForgeStatus:
		svc, ok := eng.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		var req forgeStatusReq
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		return svc.GetForgeStatus(ctx, req.Force)

	case MethodGetNodeQuotas:
		svc, ok := eng.(domain.NodeQuotasService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req nodeQuotasReq
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
			}
		}
		return svc.GetNodeQuotas(ctx, req.Force)

	case MethodUpdateForgeConfig:
		svc, ok := eng.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		var cfg domain.NodeForgeConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.UpdateForgeConfig(ctx, cfg)

	case MethodLoginForgeHost:
		svc, ok := eng.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		var cmd domain.ForgeAuthLoginCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.LoginForgeHost(ctx, cmd)

	case MethodLogoutForgeHost:
		svc, ok := eng.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		var cmd domain.ForgeAuthLogoutCmd
		if err := json.Unmarshal(raw, &cmd); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.LogoutForgeHost(ctx, cmd)

	case MethodSessionSchedules:
		svc, ok := eng.(domain.ScheduleReader)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req scheduleRequest
		if err := jsonv2.Unmarshal(raw, &req, jsonv2.RejectUnknownMembers(true)); err != nil || req.SessionID == "" {
			return nil, domain.ErrBadRequest
		}
		if s.scheduleVersion != scheduleVersion {
			return nil, domain.ErrUnsupportedCapability
		}
		if req.Before != 0 {
			return svc.SchedulePage(ctx, req.SessionID, req.Before)
		}
		return svc.SessionSchedules(ctx, req.SessionID)

	case MethodRefreshSessionCRQs:
		svc, ok := eng.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		var req sessionIDReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.RefreshSessionChangeRequests(ctx, req.SessionID)

	case MethodSetSessionCRQLink:
		svc, ok := eng.(domain.ChangeRequestLinkService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req setSessionCRQLinkReq
		if err := jsonv2.Unmarshal(raw, &req, jsonv2.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		if req.Linked == nil || strings.TrimSpace(req.URL) == "" || strings.TrimSpace(req.SessionID) == "" {
			return nil, fmt.Errorf("%w: sessionId, url and linked are required", domain.ErrBadRequest)
		}
		return svc.SetSessionChangeRequestLink(ctx, req.SessionID, req.URL, *req.Linked)

	case MethodSearchSessionFiles:
		svc, ok := eng.(domain.ComposerCatalogService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req searchSessionFilesReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.SearchSessionFiles(ctx, req.SessionID, req.Query, req.Limit)

	case MethodSearchProjectFiles:
		svc, ok := eng.(domain.ComposerCatalogService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req searchProjectFilesReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.SearchProjectFiles(ctx, req.ProjectPaths, req.Query, req.Limit)

	case MethodListHarnessCommands:
		svc, ok := eng.(domain.ComposerCatalogService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		var req listHarnessCommandsReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
		}
		return svc.ListHarnessCommands(ctx, req.Harness, req.SessionID, req.ProjectPaths)

	default:
		return nil, fmt.Errorf("%w: unknown peer method %q", domain.ErrBadRequest, method)
	}
}

func (s *localResponder) startShellSub(parentCtx context.Context, wg *sync.WaitGroup) {
	subCtx, cancel := context.WithCancel(parentCtx)
	entry := &clientSubEntry{cancel: cancel}
	s.subMu.Lock()
	if s.stopped || parentCtx.Err() != nil {
		s.subMu.Unlock()
		cancel()
		return
	}
	if s.shellSub != nil {
		s.shellSub.cancel()
	}
	s.shellSub = entry
	s.subMu.Unlock()
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.runShellSub(subCtx, entry)
	}()
	if updSvc, ok := s.engine.(domain.NodeUpdateService); ok {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.runUpdateSub(subCtx, updSvc)
		}()
	}
	if cloneSvc, ok := s.engine.(domain.ProjectCloneJobService); ok {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.runProjectCloneSub(subCtx, cloneSvc)
		}()
	}
	if capSvc, ok := s.engine.(domain.NodeCapabilitiesService); ok {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.runCapabilitiesSub(subCtx, capSvc)
		}()
	}
}

func (s *localResponder) runCapabilitiesSub(subCtx context.Context, svc domain.NodeCapabilitiesService) {
	sub, err := svc.SubscribeCapabilities(subCtx)
	if err != nil {
		return
	}
	defer sub.Close()

	for {
		select {
		case <-subCtx.Done():
			return
		case caps, ok := <-sub.Events():
			if !ok {
				return
			}
			raw, mErr := marshalPayload(caps)
			if mErr != nil {
				continue
			}
			if s.writeEnvelope(subCtx, Envelope{
				Type:    FrameNodeCapabilities,
				Payload: raw,
			}) != nil {
				return
			}
		}
	}
}

func (s *localResponder) runUpdateSub(subCtx context.Context, svc domain.NodeUpdateService) {
	sub, err := svc.SubscribeUpdates(subCtx)
	if err != nil {
		return
	}
	defer sub.Close()

	send := func(status domain.NodeUpdateStatus) bool {
		raw, mErr := marshalPayload(status)
		if mErr != nil {
			return false
		}
		return s.writeEnvelope(subCtx, Envelope{
			Type:    FrameNodeUpdate,
			Payload: raw,
		}) == nil
	}

	if !send(sub.Initial()) {
		return
	}
	for {
		select {
		case <-subCtx.Done():
			return
		case status, ok := <-sub.Events():
			if !ok {
				return
			}
			if !send(status) {
				return
			}
		}
	}
}

func (s *localResponder) runProjectCloneSub(subCtx context.Context, svc domain.ProjectCloneJobService) {
	sub, err := svc.SubscribeProjectClones(subCtx)
	if err != nil {
		return
	}
	defer sub.Close()

	send := func(jobs []domain.ProjectCloneJob) bool {
		if jobs == nil {
			jobs = []domain.ProjectCloneJob{}
		}
		raw, mErr := marshalPayload(jobs)
		if mErr != nil {
			return false
		}
		return s.writeEnvelope(subCtx, Envelope{
			Type:    FrameNodeProjectClones,
			Payload: raw,
		}) == nil
	}

	if !send(sub.Initial()) {
		return
	}
	for {
		select {
		case <-subCtx.Done():
			return
		case jobs, ok := <-sub.Events():
			if !ok {
				return
			}
			if !send(jobs) {
				return
			}
		}
	}
}

const peerShellResyncDelay = 100 * time.Millisecond

func (s *localResponder) runShellSub(subCtx context.Context, entry *clientSubEntry) {
	defer func() {
		s.subMu.Lock()
		lostLive := !s.stopped && s.shellSub == entry && subCtx.Err() == nil
		if s.shellSub == entry {
			s.shellSub = nil
		}
		s.subMu.Unlock()
		entry.cancel()
		if lostLive && s.closeNowFn != nil {
			s.closeNowFn()
		}
	}()

	for subCtx.Err() == nil && s.forwardShellSub(subCtx) {
		if subCtx.Err() != nil {
			return
		}
		// Limit the retry rate if the broker overflows again while rebuilding the feed.
		timer := time.NewTimer(peerShellResyncDelay)
		select {
		case <-subCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *localResponder) forwardShellSub(subCtx context.Context) (needsResync bool) {
	// Subscribe to ephemeral title-generation notifications BEFORE opening the
	// shell snapshot so transitions during snapshot assembly are written strictly
	// after FrameShellSnapshot.
	var (
		titleSub    domain.TitleStateSubscription
		titleEvents <-chan domain.SessionTitleState
	)
	if titleSvc, ok := s.engine.(domain.SessionTitleStateService); ok {
		ts, err := titleSvc.SubscribeTitleState(subCtx)
		if err == nil {
			titleSub = ts
			titleEvents = ts.Events()
			defer titleSub.Close()
		}
	}

	sub, err := s.engine.SubscribeShell(subCtx)
	if err != nil {
		return false
	}
	defer sub.Close()

	snapshot := sub.Snapshot()
	snapshot.Items = s.scheduleSummaries(snapshot.Items)
	snapPayload, err := marshalPayload(snapshot)
	if err != nil {
		return false
	}
	if err := s.writeEnvelope(subCtx, Envelope{
		Type:    FrameShellSnapshot,
		Payload: snapPayload,
	}); err != nil {
		return false
	}

	for {
		select {
		case <-subCtx.Done():
			return false
		case delta, ok := <-sub.Events():
			if !ok {
				return sub.NeedsResync()
			}
			delta.Upserts = s.scheduleSummaries(delta.Upserts)
			raw, err := marshalPayload(delta)
			if err != nil {
				return false
			}
			if err := s.writeEnvelope(subCtx, Envelope{
				Type:    FrameShellDelta,
				Payload: raw,
			}); err != nil {
				return false
			}
		case state, ok := <-titleEvents:
			if !ok {
				titleEvents = nil
				continue
			}
			raw, mErr := marshalPayload(state)
			if mErr != nil {
				continue
			}
			if err := s.writeEnvelope(subCtx, Envelope{
				Type:    FrameSessionTitleState,
				Payload: raw,
			}); err != nil {
				return false
			}
		}
	}
}

func (s *localResponder) stopShellSub() {
	s.subMu.Lock()
	if s.shellSub != nil {
		s.shellSub.cancel()
		s.shellSub = nil
	}
	s.subMu.Unlock()
}

func (s *localResponder) startSessionSub(parentCtx context.Context, env Envelope, wg *sync.WaitGroup) {
	subCtx, cancel := context.WithCancel(parentCtx)
	entry := &clientSubEntry{cancel: cancel}
	s.subMu.Lock()
	if s.stopped || parentCtx.Err() != nil {
		s.subMu.Unlock()
		cancel()
		return
	}
	if prev, ok := s.sessionSubs[env.ID]; ok {
		prev.cancel()
	}
	s.sessionSubs[env.ID] = entry
	s.subMu.Unlock()
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.runSessionSub(subCtx, entry, env)
	}()
}

func (s *localResponder) runSessionSub(subCtx context.Context, entry *clientSubEntry, env Envelope) {
	defer func() {
		entry.cancel()
		s.subMu.Lock()
		if s.sessionSubs[env.ID] == entry {
			delete(s.sessionSubs, env.ID)
		}
		s.subMu.Unlock()
	}()

	var req subSessionStartReq
	if err := json.Unmarshal(env.Payload, &req); err != nil {
		_ = s.writeEnvelope(subCtx, Envelope{
			Type:  FrameSessionError,
			ID:    env.ID,
			Error: encodeRPCError(fmt.Errorf("%w: %w", domain.ErrBadRequest, err)),
		})
		return
	}

	var sub domain.SessionSubscription
	var err error
	if req.HistoryPages && s.historyPages {
		source := s.engine.(domain.SessionHistorySource)
		histOpts := domain.SessionHistoryOpts{DeferToolBodies: req.DeferToolBodies}
		sub, err = source.StreamSessionHistory(subCtx, req.SessionID, req.AfterEpoch, req.AfterSeq, histOpts, func(pageCtx context.Context, page domain.SessionHistoryPage) error {
			return entry.historyAck.Wait(pageCtx, page.Index, max(30*time.Second, 3*s.writeTimeout), func() error {
				return s.writeHistoryPage(pageCtx, env.ID, page)
			})
		})
	} else {
		sub, err = s.engine.SubscribeSession(subCtx, req.SessionID, req.AfterEpoch, req.AfterSeq)
	}
	sendError := func(err error) {
		_ = s.writeEnvelope(subCtx, Envelope{
			Type:  FrameSessionError,
			ID:    env.ID,
			Error: encodeRPCError(err),
		})
	}
	if err != nil {
		sendError(err)
		return
	}
	defer sub.Close()
	defer func() {
		if terminalErr := sub.Err(); terminalErr != nil {
			sendError(terminalErr)
		} else if err != nil {
			sendError(err)
		}
	}()
	if sub.Err() != nil {
		return
	}

	invalidated := history.Invalidated(sub)
	init := sub.Initial()
	nodeID, nodeEpoch := init.NodeID, init.NodeEpoch
	if init.Snapshot != nil {
		if nodeID == "" {
			nodeID = init.Snapshot.NodeID
		}
		if nodeEpoch == "" {
			nodeEpoch = init.Snapshot.NodeEpoch
		}
	}
	if init.ResyncReason != "" {
		s.sendSessionResync(subCtx, env.ID, nodeID, nodeEpoch, init.ResyncReason)
		return
	}
	if !req.HistoryPages || !s.historyPages {
		if writeErr := s.writeSessionInitial(subCtx, invalidated, env.ID, init); writeErr != nil {
			if errors.Is(writeErr, errDeliveryInvalidated) {
				s.sendPendingSessionResync(subCtx, sub, env.ID, nodeID, nodeEpoch)
				return
			}
			err = writeErr
			return
		}
	}

	for {
		select {
		case <-subCtx.Done():
			return
		case reason, ok := <-sub.Resync():
			if ok && reason != "" {
				s.sendSessionResync(subCtx, env.ID, nodeID, nodeEpoch, reason)
			}
			return
		case ev, ok := <-sub.Events():
			if !ok {
				if subCtx.Err() != nil || sub.Err() != nil {
					return
				}
				select {
				case reason, rok := <-sub.Resync():
					if rok && reason != "" {
						s.sendSessionResync(subCtx, env.ID, nodeID, nodeEpoch, reason)
						return
					}
				default:
				}
				_ = s.writeEnvelope(subCtx, Envelope{Type: FrameSessionClosed, ID: env.ID})
				return
			}
			raw, err := marshalPayload(sessionEventsPayload{
				NodeID:    nodeID,
				NodeEpoch: nodeEpoch,
				Events:    []domain.StreamEvent{ev},
			})
			if err != nil {
				continue
			}
			if writeErr := s.writeEnvelopeGated(subCtx, invalidated, Envelope{
				Type:    FrameSessionEvents,
				ID:      env.ID,
				Payload: raw,
			}); writeErr != nil {
				if errors.Is(writeErr, errDeliveryInvalidated) {
					s.sendPendingSessionResync(subCtx, sub, env.ID, nodeID, nodeEpoch)
					return
				}
				if errors.Is(writeErr, domain.ErrPayloadTooLarge) {
					s.sendSessionResync(subCtx, env.ID, nodeID, nodeEpoch, domain.ResyncReasonBackpressure)
				}
				return
			}
		}
	}
}

func (s *localResponder) sendPendingSessionResync(ctx context.Context, sub domain.SessionSubscription, subID, nodeID, nodeEpoch string) {
	if reason := sub.Initial().ResyncReason; reason != "" {
		s.sendSessionResync(ctx, subID, nodeID, nodeEpoch, reason)
		return
	}
	select {
	case reason, ok := <-sub.Resync():
		if ok && reason != "" {
			s.sendSessionResync(ctx, subID, nodeID, nodeEpoch, reason)
		}
	case <-ctx.Done():
	}
}

func (s *localResponder) writeSessionInitial(ctx context.Context, gate <-chan struct{}, id string, init domain.SessionSyncInit) error {
	kind := FrameSessionSnapshot
	var payload any = init.Snapshot
	if init.Snapshot == nil {
		kind = FrameSessionEvents
		events := init.Events
		if events == nil {
			events = []domain.StreamEvent{}
		}
		payload = sessionEventsPayload{NodeID: init.NodeID, NodeEpoch: init.NodeEpoch, Events: events}
	}
	raw, err := marshalPayload(payload)
	if err != nil {
		return err
	}
	if len(raw) > maxSessionInitBytes {
		return sessionInitTooLarge()
	}
	if !s.binaryFrames || len(raw) <= sessionChunkBytes {
		return s.writeEnvelopeGated(ctx, gate, Envelope{Type: kind, ID: id, Payload: raw})
	}

	// Each part takes the socket lock independently, so other subscriptions
	// and RPC responses can proceed before a large history finishes.
	return s.writeSessionParts(ctx, gate, id, kind, raw)
}

func (s *localResponder) writeSessionParts(ctx context.Context, gate <-chan struct{}, id string, kind FrameType, raw []byte) error {
	header := binaryHeader{Envelope: Envelope{Type: kind, ID: id}, Total: len(raw)}
	for header.Offset = 0; header.Offset < len(raw); header.Offset += sessionChunkBytes {
		end := min(header.Offset+sessionChunkBytes, len(raw))
		frame, err := encodeBinaryFrame(header, raw[header.Offset:end])
		if err != nil {
			return err
		}
		if err := s.writeFrame(ctx, gate, websocket.MessageBinary, frame); err != nil {
			return err
		}
	}
	return nil
}

func (s *localResponder) writeHistoryPage(ctx context.Context, id string, page domain.SessionHistoryPage) error {
	raw, err := marshalPayload(page)
	if err != nil {
		return err
	}
	if len(raw) > maxSessionInitBytes {
		return fmt.Errorf("%w: a session history page exceeds %d bytes", domain.ErrPayloadTooLarge, maxSessionInitBytes)
	}
	if len(raw) > sessionChunkBytes {
		return s.writeSessionParts(ctx, nil, id, FrameSessionHistory, raw)
	}
	return s.writeEnvelope(ctx, Envelope{Type: FrameSessionHistory, ID: id, Payload: raw})
}

func (s *localResponder) ackSessionHistory(env Envelope) {
	var index int64
	if json.Unmarshal(env.Payload, &index) != nil {
		return
	}
	s.subMu.Lock()
	entry := s.sessionSubs[env.ID]
	s.subMu.Unlock()
	if entry != nil {
		entry.historyAck.Receive(index)
	}
}

func (s *localResponder) sendSessionResync(ctx context.Context, subID, nodeID, nodeEpoch string, reason domain.ResyncReason) {
	raw, err := marshalPayload(sessionResyncPayload{
		NodeID:    nodeID,
		NodeEpoch: nodeEpoch,
		Reason:    reason,
	})
	if err == nil {
		_ = s.writeEnvelope(ctx, Envelope{
			Type:    FrameSessionResync,
			ID:      subID,
			Payload: raw,
		})
	}
}

func (s *localResponder) stopSessionSub(subID string) {
	s.subMu.Lock()
	if entry, ok := s.sessionSubs[subID]; ok {
		entry.cancel()
		delete(s.sessionSubs, subID)
	}
	s.subMu.Unlock()
}

func (s *localResponder) stopAllSubs() {
	s.subMu.Lock()
	s.stopped = true
	if s.shellSub != nil {
		s.shellSub.cancel()
		s.shellSub = nil
	}
	for id, entry := range s.sessionSubs {
		entry.cancel()
		delete(s.sessionSubs, id)
	}
	streams := s.takeAllStreamsLocked()
	s.subMu.Unlock()

	for _, rs := range streams {
		rs.abortAll(domain.ErrNodeOffline)
	}
}

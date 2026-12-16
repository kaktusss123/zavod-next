package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

// PeerRouter is the narrow peer RPC router consumed by the HTTP REST adapter.
type PeerRouter interface {
	ListPeerCatalogs(ctx context.Context) ([]domain.NodeInfo, error)
	ListProjectPaths(ctx context.Context, nodeID string) ([]string, error)
	CreateSession(ctx context.Context, nodeID string, cmd domain.CreateSessionCmd) (domain.CreateSessionResult, error)
	LookupCreateReceipt(ctx context.Context, nodeID, commandID string) (string, error)
	PatchSession(ctx context.Context, nodeID string, cmd domain.PatchSessionCmd) (domain.Session, error)
	DeleteSession(ctx context.Context, nodeID, sessionID string) error
	SubmitInput(ctx context.Context, nodeID string, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error)
	SteerSession(ctx context.Context, nodeID string, cmd domain.SteerSessionCmd) (domain.SubmitInputResult, error)
	LookupInputReceipt(ctx context.Context, nodeID, sessionID, commandID string) (domain.InputReceipt, error)
	UpdateQueuedMessage(ctx context.Context, nodeID, sessionID, msgID, text string) (domain.QueuedMessage, error)
	UpdateQueuedMessageVersion(ctx context.Context, nodeID, sessionID, msgID string, expectedVersion int64, text string) (domain.QueuedMessage, error)
	DeleteQueuedMessage(ctx context.Context, nodeID, sessionID, msgID string) error
	DeleteQueuedMessageVersion(ctx context.Context, nodeID, sessionID, msgID string, expectedVersion int64) error
	ResumeQueue(ctx context.Context, nodeID, sessionID string) error
	ResumeQueueGuarded(ctx context.Context, nodeID string, cmd domain.ResumeQueueGuardedCmd) error
	StopSession(ctx context.Context, nodeID, sessionID string) error
	RestartSession(ctx context.Context, nodeID, sessionID string) error
	RespondDialog(ctx context.Context, nodeID string, cmd domain.RespondDialogCmd) (domain.RespondDialogResult, error)
	AttachProject(ctx context.Context, nodeID, sessionID, rawPath string) (domain.ProjectRef, error)
	DetachProject(ctx context.Context, nodeID, sessionID, projectName string) error
	InspectWorkspace(ctx context.Context, nodeID, sessionID string) (domain.WorkspaceView, error)
	LocalDiff(ctx context.Context, nodeID, sessionID string, opts domain.DiffOpts) (domain.WorkspaceDiff, error)
	ReadFile(ctx context.Context, nodeID, sessionID, reqPath string) (domain.FileContent, error)
	SaveUpload(ctx context.Context, nodeID, sessionID, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error)
	PutUpload(ctx context.Context, nodeID, sessionID, attachmentID, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error)
	GetUpload(ctx context.Context, nodeID, sessionID, attachmentID string) (domain.AttachmentRef, error)
}

// ServerConfig configures the OpenAPI StrictServerInterface implementation.
type ServerConfig struct {
	Engine         domain.EngineService
	Peers          PeerRouter
	MaxUploadBytes int64
	PeerCommands   domain.PeerCommandService
}

// Server implements api.StrictServerInterface over local EngineService and remote PeerRouter.
type Server struct {
	engine         domain.EngineService
	peers          PeerRouter
	maxUploadBytes int64
	peerCommands   domain.PeerCommandService
}

var _ api.StrictServerInterface = (*Server)(nil)

// NewServer constructs an OpenAPI StrictServerInterface handler.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Engine == nil {
		return nil, fmt.Errorf("%w: engine is required", domain.ErrBadRequest)
	}
	maxUpload := cfg.MaxUploadBytes
	if maxUpload < 0 {
		maxUpload = 0
	}
	return &Server{
		engine:         cfg.Engine,
		peers:          cfg.Peers,
		maxUploadBytes: maxUpload,
		peerCommands:   cfg.PeerCommands,
	}, nil
}

type nodeMetaProvider interface {
	NodeMeta(ctx context.Context) (domain.NodeMeta, error)
}

type peerCatalogRefresher interface {
	RefreshPeerCatalogs(ctx context.Context) ([]domain.NodeInfo, error)
}

func (s *Server) isLocalNode(ctx context.Context, nodeID string) (bool, error) {
	if nodeID == "local" {
		return true, nil
	}
	if metaProvider, ok := s.engine.(nodeMetaProvider); ok {
		meta, err := metaProvider.NodeMeta(ctx)
		if err != nil {
			return false, err
		}
		return nodeID == meta.NodeID, nil
	}
	info, err := s.engine.NodeInfo(ctx)
	if err != nil {
		return false, err
	}
	return nodeID == info.NodeID, nil
}

func (s *Server) requirePeers() (PeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	return s.peers, nil
}

func (s *Server) ListNodes(ctx context.Context, req api.ListNodesRequestObject) (api.ListNodesResponseObject, error) {
	refresh := req.Params.Refresh != nil && *req.Params.Refresh

	fetchLocal := func() (domain.NodeInfo, error) {
		if refresh {
			if svc, ok := s.engine.(domain.NodeCapabilitiesService); ok {
				return svc.RefreshNodeInfo(ctx)
			}
		}
		return s.engine.NodeInfo(ctx)
	}
	fetchPeers := func() ([]domain.NodeInfo, error) {
		if s.peers == nil {
			return nil, nil
		}
		if refresh {
			if refresher, ok := s.peers.(peerCatalogRefresher); ok {
				return refresher.RefreshPeerCatalogs(ctx)
			}
		}
		return s.peers.ListPeerCatalogs(ctx)
	}

	var (
		local     domain.NodeInfo
		localErr  error
		peerNodes []domain.NodeInfo
		peerErr   error
	)
	if s.peers != nil {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			local, localErr = fetchLocal()
		}()
		go func() {
			defer wg.Done()
			peerNodes, peerErr = fetchPeers()
		}()
		wg.Wait()
	} else {
		local, localErr = fetchLocal()
	}
	if localErr != nil {
		return nil, localErr
	}
	if peerErr != nil {
		return nil, peerErr
	}

	nodes := []api.NodeInfo{convert.NodeInfoToAPI(local)}
	for _, pn := range peerNodes {
		if pn.NodeID == local.NodeID {
			continue
		}
		nodes = append(nodes, convert.NodeInfoToAPI(pn))
	}

	return api.ListNodes200JSONResponse{
		LocalNodeId: local.NodeID,
		Nodes:       nodes,
	}, nil
}

func (s *Server) CreateSession(ctx context.Context, req api.CreateSessionRequestObject) (api.CreateSessionResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	cmd := domain.CreateSessionCmd{
		CommandID:      req.Params.IdempotencyKey,
		Title:          derefStr(req.Body.Title),
		TitleManual:    req.Body.TitleManual != nil && *req.Body.TitleManual,
		Harness:        req.Body.Harness,
		ModelID:        derefStr(req.Body.ModelId),
		ThinkingLevel:  derefStr(req.Body.ThinkingLevel),
		ServiceTier:    derefStr(req.Body.ServiceTier),
		PermissionMode: derefStr(req.Body.PermissionMode),
		ProjectPaths:   req.Body.ProjectPaths,
		WorktreeBranch: derefStr(req.Body.WorktreeBranch),
		SessionGitOptions: domain.SessionGitOptions{
			SyncRepos:     req.Body.SyncRepos != nil && *req.Body.SyncRepos,
			BaseByProject: req.Body.BaseByProject,
		},
		Task: convert.SessionTaskFromAPI(req.Body.Task),
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var res domain.CreateSessionResult
	if isLocal {
		res, err = s.engine.CreateSession(ctx, cmd)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		res, err = peers.CreateSession(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}

	body := api.CreateSessionResponse{
		CommandId: res.CommandID,
		Created:   res.Created,
		Session:   convert.SessionToAPI(res.Session),
	}
	if res.Created {
		return api.CreateSession201JSONResponse(body), nil
	}
	return api.CreateSession200JSONResponse(body), nil
}

func (s *Server) PatchSession(ctx context.Context, req api.PatchSessionRequestObject) (api.PatchSessionResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	var guarded *domain.GuardedArchiveCmd
	if req.Body.GuardedArchive != nil {
		confirm := false
		if req.Body.GuardedArchive.Confirm != nil {
			confirm = *req.Body.GuardedArchive.Confirm
		}
		guarded = &domain.GuardedArchiveCmd{
			Action:           domain.GuardedArchiveAction(req.Body.GuardedArchive.Action),
			ExpectedRevision: req.Body.GuardedArchive.ExpectedRevision,
			Confirm:          confirm,
		}
	}
	var snooze *domain.SessionSnoozePatch
	if req.Body.Snooze != nil {
		snooze = &domain.SessionSnoozePatch{
			Mode:  domain.SessionSnoozeMode(req.Body.Snooze.Mode),
			Until: req.Body.Snooze.Until,
		}
	}
	var taskPatch *domain.SessionTaskPatch
	if req.Body.TaskPatch != nil {
		taskPatch = &domain.SessionTaskPatch{
			Task: convert.SessionTaskFromAPI(req.Body.TaskPatch.Task),
		}
	}
	cmd := domain.PatchSessionCmd{
		SessionID:      req.Id,
		Title:          req.Body.Title,
		ModelID:        req.Body.ModelId,
		ThinkingLevel:  req.Body.ThinkingLevel,
		ServiceTier:    req.Body.ServiceTier,
		PermissionMode: req.Body.PermissionMode,
		Snooze:         snooze,
		TaskPatch:      taskPatch,
		Archived:       req.Body.Archived,
		GuardedArchive: guarded,
	}
	if err := cmd.Validate(); err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var sess domain.Session
	if isLocal {
		sess, err = s.engine.PatchSession(ctx, cmd)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		sess, err = peers.PatchSession(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}
	return api.PatchSession200JSONResponse(convert.SessionToAPI(sess)), nil
}

func (s *Server) DeleteSession(ctx context.Context, req api.DeleteSessionRequestObject) (api.DeleteSessionResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	if isLocal {
		err = s.engine.DeleteSession(ctx, req.Id)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		err = peers.DeleteSession(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	return api.DeleteSession200JSONResponse{
		SessionId: req.Id,
		Deleted:   true,
	}, nil
}

func (s *Server) SubmitInput(ctx context.Context, req api.SubmitInputRequestObject) (api.SubmitInputResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	cmd := domain.SubmitInputCmd{
		CommandID:     req.Params.IdempotencyKey,
		SessionID:     req.Id,
		Mode:          domain.InputMode(req.Body.Mode),
		Text:          req.Body.Text,
		Attachments:   convert.AttachmentRefsFromAPI(req.Body.Attachments),
		SecretFileIDs: req.Body.SecretFileIds,
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var res domain.SubmitInputResult
	if isLocal {
		res, err = s.engine.SubmitInput(ctx, cmd)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		res, err = peers.SubmitInput(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}

	return api.SubmitInput200JSONResponse(submitInputResultToAPI(res)), nil
}

func (s *Server) SteerSession(ctx context.Context, req api.SteerSessionRequestObject) (api.SteerSessionResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	var queuedRef *domain.SteerQueuedMessageRef
	if req.Body.QueuedMessage != nil {
		queuedRef = &domain.SteerQueuedMessageRef{
			ID:      req.Body.QueuedMessage.Id,
			Version: req.Body.QueuedMessage.Version,
		}
	}
	attachments := convert.AttachmentRefsFromAPI(req.Body.Attachments)
	if req.Body.Attachments != nil && attachments == nil {
		attachments = []domain.AttachmentRef{}
	}
	cmd := domain.SteerSessionCmd{
		CommandID:      req.Params.IdempotencyKey,
		SessionID:      req.Id,
		ExpectedTurnID: req.Body.ExpectedTurnId,
		Text:           req.Body.Text,
		Attachments:    attachments,
		SecretFileIDs:  req.Body.SecretFileIds,
		QueuedMessage:  queuedRef,
	}
	if err := cmd.Validate(); err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var res domain.SubmitInputResult
	if isLocal {
		res, err = s.engine.SteerSession(ctx, cmd)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		res, err = peers.SteerSession(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}
	return api.SteerSession200JSONResponse(submitInputResultToAPI(res)), nil
}

func submitInputResultToAPI(res domain.SubmitInputResult) api.SubmitInputResponse {
	resp := api.SubmitInputResponse{
		CommandId: res.CommandID,
		Mode:      api.InputMode(res.Mode),
		Accepted:  res.Accepted,
		Replayed:  res.Replayed,
	}
	if res.DeliveryAttemptID != "" {
		id := res.DeliveryAttemptID
		resp.DeliveryAttemptId = &id
	}
	if res.DeliveryState != "" {
		st := api.DeliveryState(res.DeliveryState)
		resp.DeliveryState = &st
	}
	if res.QueuedMessage != nil {
		qm := convert.QueuedMessageToAPI(*res.QueuedMessage)
		resp.QueuedMessage = &qm
	}
	if res.Seq > 0 {
		seq := res.Seq
		resp.Seq = &seq
	}
	return resp
}

func (s *Server) StopSession(ctx context.Context, req api.StopSessionRequestObject) (api.StopSessionResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	if isLocal {
		err = s.engine.StopSession(ctx, req.Id)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		err = peers.StopSession(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	return api.StopSession200JSONResponse{Ok: true}, nil
}

func (s *Server) RestartSession(ctx context.Context, req api.RestartSessionRequestObject) (api.RestartSessionResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	if isLocal {
		err = s.engine.RestartSession(ctx, req.Id)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		err = peers.RestartSession(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	return api.RestartSession200JSONResponse{Ok: true}, nil
}

func (s *Server) RespondDialog(ctx context.Context, req api.RespondDialogRequestObject) (api.RespondDialogResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: answer or answerJson is required", domain.ErrBadRequest)
	}
	hasAnswer := req.Body.Answer != nil
	hasAnswerJSON := req.Body.AnswerJson != nil
	if hasAnswer == hasAnswerJSON {
		if !hasAnswer {
			return nil, fmt.Errorf("%w: answer or answerJson is required", domain.ErrBadRequest)
		}
		return nil, fmt.Errorf("%w: answer and answerJson are mutually exclusive", domain.ErrBadRequest)
	}
	var answer json.RawMessage
	if hasAnswerJSON {
		answer = json.RawMessage(*req.Body.AnswerJson)
	} else {
		answer = *req.Body.Answer
	}
	obj, present, err := domain.DecodeJSONObjectWithNumbers(answer)
	if err != nil || !present {
		return nil, fmt.Errorf("%w: dialog answer must be a single JSON object", domain.ErrBadRequest)
	}
	rawAnswer, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal dialog answer: %w", domain.ErrBadRequest, err)
	}
	cmd := domain.RespondDialogCmd{
		CommandID:    req.Params.IdempotencyKey,
		SessionID:    req.Id,
		RequestID:    req.RequestId,
		AnswerJSON:   rawAnswer,
		ExactNumbers: hasAnswerJSON,
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var res domain.RespondDialogResult
	if isLocal {
		res, err = s.engine.RespondDialog(ctx, cmd)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		res, err = peers.RespondDialog(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}

	resp := api.RespondDialog200JSONResponse{
		CommandId: res.CommandID,
		RequestId: res.RequestID,
		Replayed:  res.Replayed,
		State:     api.DialogState(res.State),
	}
	if res.DeliveryAttemptID != "" {
		id := res.DeliveryAttemptID
		resp.DeliveryAttemptId = &id
	}
	if res.DeliveryState != "" {
		st := api.DeliveryState(res.DeliveryState)
		resp.DeliveryState = &st
	}
	return resp, nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

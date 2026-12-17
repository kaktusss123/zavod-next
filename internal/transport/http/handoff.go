package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type sessionHandoffPeerRouter interface {
	HandoffSession(ctx context.Context, nodeID string, cmd domain.HandoffSessionCmd) (domain.HandoffSessionResult, error)
}

func (s *Server) HandoffSession(
	ctx context.Context,
	req api.HandoffSessionRequestObject,
) (api.HandoffSessionResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	cmd := domain.HandoffSessionCmd{
		SessionID: req.Id,
		Harness:   req.Body.Harness,
	}
	if req.Body.ModelId != nil {
		cmd.ModelID = *req.Body.ModelId
	}
	if req.Body.ThinkingLevel != nil {
		cmd.ThinkingLevel = *req.Body.ThinkingLevel
	}
	if req.Body.ServiceTier != nil {
		cmd.ServiceTier = *req.Body.ServiceTier
	}
	if req.Body.PermissionMode != nil {
		cmd.PermissionMode = *req.Body.PermissionMode
	}
	if req.Body.PauseQueue != nil {
		cmd.PauseQueue = *req.Body.PauseQueue
	} else {
		cmd.PauseQueue = true
	}
	if err := cmd.Validate(); err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var res domain.HandoffSessionResult
	if isLocal {
		svc, ok := s.engine.(domain.SessionHandoffService)
		if !ok {
			return nil, fmt.Errorf("%w: session handoff is not supported", domain.ErrUnsupportedCapability)
		}
		res, err = svc.HandoffSession(ctx, cmd)
	} else {
		peers, pErr := s.requireSessionHandoffPeers()
		if pErr != nil {
			return nil, pErr
		}
		res, err = peers.HandoffSession(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}
	return api.HandoffSession200JSONResponse(convert.HandoffSessionResultToAPI(res)), nil
}

func (s *Server) requireSessionHandoffPeers() (sessionHandoffPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(sessionHandoffPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support session handoff", domain.ErrUnsupportedCapability)
	}
	return peers, nil
}

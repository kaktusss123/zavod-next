package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type sessionForkPeerRouter interface {
	ForkSession(ctx context.Context, nodeID string, cmd domain.ForkSessionCmd) (domain.ForkSessionResult, error)
}

func (s *Server) ForkSession(
	ctx context.Context,
	req api.ForkSessionRequestObject,
) (api.ForkSessionResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	cmd := domain.ForkSessionCmd{
		SessionID: req.Id,
		AnchorSeq: req.Body.AnchorSeq,
	}
	if req.Body.Mode != nil {
		cmd.Mode = domain.ForkAnchorMode(*req.Body.Mode)
	}
	if req.Body.Title != nil {
		cmd.Title = *req.Body.Title
	}
	if req.Body.Harness != nil {
		cmd.Harness = *req.Body.Harness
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
	if err := cmd.Validate(); err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var res domain.ForkSessionResult
	if isLocal {
		svc, ok := s.engine.(domain.SessionForkService)
		if !ok {
			return nil, fmt.Errorf("%w: session fork is not supported", domain.ErrUnsupportedCapability)
		}
		res, err = svc.ForkSession(ctx, cmd)
	} else {
		peers, pErr := s.requireSessionForkPeers()
		if pErr != nil {
			return nil, pErr
		}
		res, err = peers.ForkSession(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}
	return api.ForkSession201JSONResponse(convert.ForkSessionResultToAPI(res)), nil
}

func (s *Server) requireSessionForkPeers() (sessionForkPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(sessionForkPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support session fork", domain.ErrUnsupportedCapability)
	}
	return peers, nil
}

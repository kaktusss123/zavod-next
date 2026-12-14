package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type forgePeerRouter interface {
	GetForgeStatus(ctx context.Context, nodeID string, force bool) (domain.NodeForgeStatus, error)
	UpdateForgeConfig(ctx context.Context, nodeID string, cfg domain.NodeForgeConfig) (domain.NodeForgeStatus, error)
	LoginForgeHost(ctx context.Context, nodeID string, cmd domain.ForgeAuthLoginCmd) (domain.NodeForgeStatus, error)
	LogoutForgeHost(ctx context.Context, nodeID string, cmd domain.ForgeAuthLogoutCmd) (domain.NodeForgeStatus, error)
	RefreshSessionChangeRequests(ctx context.Context, nodeID, sessionID string) ([]domain.ChangeRequest, error)
}

func (s *Server) GetForgeStatus(
	ctx context.Context,
	req api.GetForgeStatusRequestObject,
) (api.GetForgeStatusResponseObject, error) {
	force := req.Params.Force != nil && *req.Params.Force
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var status domain.NodeForgeStatus
	if isLocal {
		svc, ok := s.engine.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		status, err = svc.GetForgeStatus(ctx, force)
	} else {
		peers, pErr := s.requireForgePeers()
		if pErr != nil {
			return nil, pErr
		}
		status, err = peers.GetForgeStatus(ctx, req.NodeId, force)
	}
	if err != nil {
		return nil, err
	}
	return api.GetForgeStatus200JSONResponse(convert.NodeForgeStatusToAPI(status)), nil
}

func (s *Server) UpdateForgeConfig(
	ctx context.Context,
	req api.UpdateForgeConfigRequestObject,
) (api.UpdateForgeConfigResponseObject, error) {
	if req.Body == nil || req.Body.Providers == nil {
		return nil, fmt.Errorf("%w: providers object is required", domain.ErrBadRequest)
	}
	cfg := convert.ForgeConfigFromAPI(*req.Body)

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var status domain.NodeForgeStatus
	if isLocal {
		svc, ok := s.engine.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		status, err = svc.UpdateForgeConfig(ctx, cfg)
	} else {
		peers, pErr := s.requireForgePeers()
		if pErr != nil {
			return nil, pErr
		}
		status, err = peers.UpdateForgeConfig(ctx, req.NodeId, cfg)
	}
	if err != nil {
		return nil, err
	}
	return api.UpdateForgeConfig200JSONResponse(convert.NodeForgeStatusToAPI(status)), nil
}

func (s *Server) LoginForgeHost(
	ctx context.Context,
	req api.LoginForgeHostRequestObject,
) (api.LoginForgeHostResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	cmd := convert.ForgeAuthLoginFromAPI(*req.Body)

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var status domain.NodeForgeStatus
	if isLocal {
		svc, ok := s.engine.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		status, err = svc.LoginForgeHost(ctx, cmd)
	} else {
		peers, pErr := s.requireForgePeers()
		if pErr != nil {
			return nil, pErr
		}
		status, err = peers.LoginForgeHost(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}
	return api.LoginForgeHost200JSONResponse(convert.NodeForgeStatusToAPI(status)), nil
}

func (s *Server) LogoutForgeHost(
	ctx context.Context,
	req api.LogoutForgeHostRequestObject,
) (api.LogoutForgeHostResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	cmd := convert.ForgeAuthLogoutFromAPI(*req.Body)

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var status domain.NodeForgeStatus
	if isLocal {
		svc, ok := s.engine.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		status, err = svc.LogoutForgeHost(ctx, cmd)
	} else {
		peers, pErr := s.requireForgePeers()
		if pErr != nil {
			return nil, pErr
		}
		status, err = peers.LogoutForgeHost(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}
	return api.LogoutForgeHost200JSONResponse(convert.NodeForgeStatusToAPI(status)), nil
}

func (s *Server) RefreshSessionChangeRequests(
	ctx context.Context,
	req api.RefreshSessionChangeRequestsRequestObject,
) (api.RefreshSessionChangeRequestsResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var items []domain.ChangeRequest
	if isLocal {
		svc, ok := s.engine.(domain.ForgeService)
		if !ok {
			return nil, fmt.Errorf("%w: forge integration is not supported", domain.ErrBadRequest)
		}
		items, err = svc.RefreshSessionChangeRequests(ctx, req.Id)
	} else {
		peers, pErr := s.requireForgePeers()
		if pErr != nil {
			return nil, pErr
		}
		items, err = peers.RefreshSessionChangeRequests(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	return api.RefreshSessionChangeRequests200JSONResponse{
		ChangeRequests: convert.ChangeRequestsToAPI(items),
	}, nil
}

type changeRequestLinkPeerRouter interface {
	SetSessionChangeRequestLink(ctx context.Context, nodeID, sessionID, url string, linked bool) ([]domain.ChangeRequest, error)
}

func (l inputBodyLimiter) SetSessionChangeRequestLink(w http.ResponseWriter, r *http.Request, nodeID api.NodeId, id api.SessionId) {
	const maxLinkBodyBytes = 256 * 1024
	var req api.SetSessionChangeRequestLinkRequest
	if validateStrictJSONBody(w, r, &req, maxLinkBodyBytes, "invalid change request link payload") {
		l.ServerInterface.SetSessionChangeRequestLink(w, r, nodeID, id)
	}
}

func (s *Server) SetSessionChangeRequestLink(
	ctx context.Context,
	req api.SetSessionChangeRequestLinkRequestObject,
) (api.SetSessionChangeRequestLinkResponseObject, error) {
	if req.Body == nil || req.Body.Linked == nil || strings.TrimSpace(req.Body.Url) == "" {
		return nil, fmt.Errorf("%w: url and linked are required", domain.ErrBadRequest)
	}
	local, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var items []domain.ChangeRequest
	if local {
		svc, ok := s.engine.(domain.ChangeRequestLinkService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		items, err = svc.SetSessionChangeRequestLink(ctx, req.Id, req.Body.Url, *req.Body.Linked)
	} else {
		if s.peers == nil {
			return nil, domain.ErrNodeOffline
		}
		peers, ok := s.peers.(changeRequestLinkPeerRouter)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		items, err = peers.SetSessionChangeRequestLink(ctx, req.NodeId, req.Id, req.Body.Url, *req.Body.Linked)
	}
	if err != nil {
		return nil, err
	}
	return api.SetSessionChangeRequestLink200JSONResponse{
		ChangeRequests: convert.ChangeRequestsToAPI(items),
	}, nil
}

func (s *Server) requireForgePeers() (forgePeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(forgePeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support forge integration", domain.ErrBadRequest)
	}
	return peers, nil
}

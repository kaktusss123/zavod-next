package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type updatesPeerRouter interface {
	GetUpdateStatus(ctx context.Context, nodeID string) (domain.NodeUpdateStatus, error)
	CheckForUpdates(ctx context.Context, nodeID string) (domain.NodeUpdateStatus, error)
	ApplyUpdate(ctx context.Context, nodeID string) (domain.NodeUpdateStatus, error)
}

func (s *Server) GetNodeUpdate(
	ctx context.Context,
	req api.GetNodeUpdateRequestObject,
) (api.GetNodeUpdateResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var status domain.NodeUpdateStatus
	if isLocal {
		svc, ok := s.engine.(domain.NodeUpdateService)
		if !ok {
			return nil, fmt.Errorf("%w: updates are not supported", domain.ErrUnsupportedCapability)
		}
		status, err = svc.GetUpdateStatus(ctx)
	} else {
		peers, pErr := s.requireUpdatesPeers()
		if pErr != nil {
			return nil, pErr
		}
		status, err = peers.GetUpdateStatus(ctx, req.NodeId)
	}
	if err != nil {
		return nil, err
	}
	return api.GetNodeUpdate200JSONResponse(convert.NodeUpdateStatusToAPI(status)), nil
}

func (s *Server) CheckNodeUpdate(
	ctx context.Context,
	req api.CheckNodeUpdateRequestObject,
) (api.CheckNodeUpdateResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var status domain.NodeUpdateStatus
	if isLocal {
		svc, ok := s.engine.(domain.NodeUpdateService)
		if !ok {
			return nil, fmt.Errorf("%w: updates are not supported", domain.ErrUnsupportedCapability)
		}
		status, err = svc.CheckForUpdates(ctx)
	} else {
		peers, pErr := s.requireUpdatesPeers()
		if pErr != nil {
			return nil, pErr
		}
		status, err = peers.CheckForUpdates(ctx, req.NodeId)
	}
	if err != nil {
		return nil, err
	}
	return api.CheckNodeUpdate200JSONResponse(convert.NodeUpdateStatusToAPI(status)), nil
}

func (s *Server) ApplyNodeUpdate(
	ctx context.Context,
	req api.ApplyNodeUpdateRequestObject,
) (api.ApplyNodeUpdateResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var status domain.NodeUpdateStatus
	if isLocal {
		svc, ok := s.engine.(domain.NodeUpdateService)
		if !ok {
			return nil, fmt.Errorf("%w: updates are not supported", domain.ErrUnsupportedCapability)
		}
		status, err = svc.ApplyUpdate(ctx)
	} else {
		peers, pErr := s.requireUpdatesPeers()
		if pErr != nil {
			return nil, pErr
		}
		status, err = peers.ApplyUpdate(ctx, req.NodeId)
	}
	if err != nil {
		return nil, err
	}
	return api.ApplyNodeUpdate200JSONResponse(convert.NodeUpdateStatusToAPI(status)), nil
}

func (s *Server) requireUpdatesPeers() (updatesPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(updatesPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support updates", domain.ErrUnsupportedCapability)
	}
	return peers, nil
}

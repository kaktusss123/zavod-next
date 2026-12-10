package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type harnessLaunchPeerRouter interface {
	GetHarnessLaunchConfig(ctx context.Context, nodeID string) (domain.NodeHarnessLaunchState, error)
	SetHarnessLaunchConfig(ctx context.Context, nodeID string, cfg domain.NodeHarnessLaunchConfig) (domain.NodeHarnessLaunchState, error)
}

func (s *Server) GetHarnessLaunchConfig(
	ctx context.Context,
	req api.GetHarnessLaunchConfigRequestObject,
) (api.GetHarnessLaunchConfigResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var state domain.NodeHarnessLaunchState
	if isLocal {
		svc, ok := s.engine.(domain.HarnessLaunchConfigService)
		if !ok {
			return nil, fmt.Errorf("%w: harness launch config is not supported", domain.ErrBadRequest)
		}
		state, err = svc.GetHarnessLaunchConfig(ctx)
	} else {
		peers, pErr := s.requireHarnessLaunchPeers()
		if pErr != nil {
			return nil, pErr
		}
		state, err = peers.GetHarnessLaunchConfig(ctx, req.NodeId)
	}
	if err != nil {
		return nil, err
	}
	return api.GetHarnessLaunchConfig200JSONResponse(convert.NodeHarnessLaunchStateToAPI(state)), nil
}

func (s *Server) UpdateHarnessLaunchConfig(
	ctx context.Context,
	req api.UpdateHarnessLaunchConfigRequestObject,
) (api.UpdateHarnessLaunchConfigResponseObject, error) {
	if req.Body == nil || req.Body.Harnesses == nil {
		return nil, fmt.Errorf("%w: harnesses object is required", domain.ErrBadRequest)
	}
	cfg := convert.HarnessLaunchConfigFromAPI(*req.Body)

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var state domain.NodeHarnessLaunchState
	if isLocal {
		svc, ok := s.engine.(domain.HarnessLaunchConfigService)
		if !ok {
			return nil, fmt.Errorf("%w: harness launch config is not supported", domain.ErrBadRequest)
		}
		state, err = svc.SetHarnessLaunchConfig(ctx, cfg)
	} else {
		peers, pErr := s.requireHarnessLaunchPeers()
		if pErr != nil {
			return nil, pErr
		}
		state, err = peers.SetHarnessLaunchConfig(ctx, req.NodeId, cfg)
	}
	if err != nil {
		return nil, err
	}
	return api.UpdateHarnessLaunchConfig200JSONResponse(convert.NodeHarnessLaunchStateToAPI(state)), nil
}

func (s *Server) requireHarnessLaunchPeers() (harnessLaunchPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(harnessLaunchPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support harness launch config", domain.ErrBadRequest)
	}
	return peers, nil
}

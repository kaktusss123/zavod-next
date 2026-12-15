package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type quotasPeerRouter interface {
	GetNodeQuotas(ctx context.Context, nodeID string, force bool) (domain.NodeQuotas, error)
}

func (s *Server) GetNodeQuotas(
	ctx context.Context,
	req api.GetNodeQuotasRequestObject,
) (api.GetNodeQuotasResponseObject, error) {
	force := req.Params.Force != nil && *req.Params.Force
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var quotas domain.NodeQuotas
	if isLocal {
		svc, ok := s.engine.(domain.NodeQuotasService)
		if !ok {
			return nil, fmt.Errorf("%w: quotas are not supported", domain.ErrUnsupportedCapability)
		}
		quotas, err = svc.GetNodeQuotas(ctx, force)
	} else {
		peers, pErr := s.requireQuotasPeers()
		if pErr != nil {
			return nil, pErr
		}
		quotas, err = peers.GetNodeQuotas(ctx, req.NodeId, force)
	}
	if err != nil {
		return nil, err
	}
	return api.GetNodeQuotas200JSONResponse(convert.NodeQuotasToAPI(quotas)), nil
}

func (s *Server) requireQuotasPeers() (quotasPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(quotasPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support quotas", domain.ErrUnsupportedCapability)
	}
	return peers, nil
}

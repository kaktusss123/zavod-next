package httpapi

import (
	"context"
	"encoding/json"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

type schedulePeers interface {
	SessionSchedules(context.Context, string, string) (domain.SessionSchedules, error)
}

func (s *Server) GetSessionSchedules(ctx context.Context, req api.GetSessionSchedulesRequestObject) (api.GetSessionSchedulesResponseObject, error) {
	local, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}
	var state domain.SessionSchedules
	if local {
		svc, ok := s.engine.(domain.ScheduleReader)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		state, err = svc.SessionSchedules(ctx, req.Id)
	} else {
		if s.peers == nil {
			return nil, domain.ErrNodeOffline
		}
		peers, ok := s.peers.(schedulePeers)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		state, err = peers.SessionSchedules(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	var out api.GetSessionSchedules200JSONResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

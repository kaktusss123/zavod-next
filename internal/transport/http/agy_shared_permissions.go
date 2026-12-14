package httpapi

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type agySharedPermissionsPeerRouter interface {
	GetAgySharedPermissions(ctx context.Context, nodeID string) (domain.AgySharedPermissions, error)
	UpdateAgySharedPermissions(ctx context.Context, nodeID string, req domain.UpdateAgySharedPermissionsRequest) (domain.AgySharedPermissions, error)
}

// Reject duplicate keys and trailing data before the generated handler decodes
// the replacement lists. Never echo malformed profile contents in errors.
func (l inputBodyLimiter) UpdateAgySharedPermissions(w http.ResponseWriter, r *http.Request, nodeID api.NodeId) {
	if r.Body == nil {
		convert.WriteError(w, domain.ErrBadRequest)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxNodeSettingsBodyBytes+1))
	if len(raw) > maxNodeSettingsBodyBytes {
		convert.WriteError(w, domain.ErrPayloadTooLarge)
		return
	}
	var req api.UpdateAgySharedPermissionsRequest
	if err != nil || json.Unmarshal(raw, &req, json.RejectUnknownMembers(true)) != nil {
		convert.WriteError(w, fmt.Errorf("%w: invalid Shared permissions payload", domain.ErrBadRequest))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	l.ServerInterface.UpdateAgySharedPermissions(w, r, nodeID)
}

func (s *Server) GetAgySharedPermissions(ctx context.Context, req api.GetAgySharedPermissionsRequestObject) (api.GetAgySharedPermissionsResponseObject, error) {
	state, err := s.agySharedPermissions(ctx, req.NodeId, nil)
	if err != nil {
		return nil, err
	}
	return api.GetAgySharedPermissions200JSONResponse(state), nil
}

func (s *Server) UpdateAgySharedPermissions(ctx context.Context, req api.UpdateAgySharedPermissionsRequestObject) (api.UpdateAgySharedPermissionsResponseObject, error) {
	if req.Body == nil {
		return nil, domain.ErrBadRequest
	}
	update := domain.UpdateAgySharedPermissionsRequest(*req.Body)
	state, err := s.agySharedPermissions(ctx, req.NodeId, &update)
	if err != nil {
		return nil, err
	}
	return api.UpdateAgySharedPermissions200JSONResponse(state), nil
}

func (s *Server) agySharedPermissions(ctx context.Context, nodeID string, update *domain.UpdateAgySharedPermissionsRequest) (domain.AgySharedPermissions, error) {
	local, err := s.isLocalNode(ctx, nodeID)
	if err != nil {
		return domain.AgySharedPermissions{}, err
	}
	if local {
		svc, ok := s.engine.(domain.AgySharedPermissionsService)
		if !ok {
			return domain.AgySharedPermissions{}, domain.ErrUnsupportedCapability
		}
		if update == nil {
			return svc.GetAgySharedPermissions(ctx)
		}
		return svc.UpdateAgySharedPermissions(ctx, *update)
	}
	if s.peers == nil {
		return domain.AgySharedPermissions{}, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(agySharedPermissionsPeerRouter)
	if !ok {
		return domain.AgySharedPermissions{}, domain.ErrUnsupportedCapability
	}
	if update == nil {
		return peers.GetAgySharedPermissions(ctx, nodeID)
	}
	return peers.UpdateAgySharedPermissions(ctx, nodeID, *update)
}

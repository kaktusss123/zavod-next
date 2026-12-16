package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

const maxNodeSettingsBodyBytes = 256 * 1024

func (l inputBodyLimiter) UpdateNodeSettings(w http.ResponseWriter, r *http.Request, nodeID api.NodeId) {
	if r.Body == nil {
		convert.WriteError(w, fmt.Errorf("%w: request body is required", domain.ErrBadRequest))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxNodeSettingsBodyBytes+1))
	if err != nil {
		convert.WriteError(w, fmt.Errorf("%w: read request body: %w", domain.ErrBadRequest, err))
		return
	}
	if int64(len(raw)) > maxNodeSettingsBodyBytes {
		convert.WriteError(w, fmt.Errorf("%w: settings payload too large", domain.ErrPayloadTooLarge))
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		convert.WriteError(w, fmt.Errorf("%w: invalid JSON object", domain.ErrBadRequest))
		return
	}
	expRaw, hasExp := fields["expectedVersion"]
	settingsRaw, hasSettings := fields["settings"]
	if !hasExp || len(bytes.TrimSpace(expRaw)) == 0 || bytes.Equal(bytes.TrimSpace(expRaw), []byte("null")) {
		convert.WriteError(w, fmt.Errorf("%w: expectedVersion is required", domain.ErrBadRequest))
		return
	}
	trimmedSettings := bytes.TrimSpace(settingsRaw)
	if !hasSettings || len(trimmedSettings) == 0 || trimmedSettings[0] != '{' {
		convert.WriteError(w, fmt.Errorf("%w: settings object is required", domain.ErrBadRequest))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	l.ServerInterface.UpdateNodeSettings(w, r, nodeID)
}

type searchAndSettingsPeerRouter interface {
	SearchSessions(ctx context.Context, nodeID, query string, limit int, includeArchived bool) (domain.SessionSearchResult, error)
	GetNodeSettings(ctx context.Context, nodeID string) (domain.NodeSettingsState, error)
	UpdateNodeSettings(ctx context.Context, nodeID string, req domain.UpdateNodeSettingsRequest) (domain.NodeSettingsState, error)
}

type sessionTitlePeerRouter interface {
	RegenerateSessionTitle(ctx context.Context, nodeID, sessionID string) (domain.Session, error)
}

func (s *Server) SearchNodeSessions(
	ctx context.Context,
	req api.SearchNodeSessionsRequestObject,
) (api.SearchNodeSessionsResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	limit := 20
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	includeArchived := true
	if req.Params.IncludeArchived != nil {
		includeArchived = *req.Params.IncludeArchived
	}

	var result domain.SessionSearchResult
	if isLocal {
		svc, ok := s.engine.(domain.SessionSearchService)
		if !ok {
			return nil, fmt.Errorf("%w: server search is not supported", domain.ErrUnsupportedCapability)
		}
		result, err = svc.SearchSessions(ctx, req.Params.Q, limit, includeArchived)
	} else {
		peers, pErr := s.requireSearchAndSettingsPeers()
		if pErr != nil {
			return nil, pErr
		}
		result, err = peers.SearchSessions(ctx, req.NodeId, req.Params.Q, limit, includeArchived)
	}
	if err != nil {
		return nil, err
	}
	return api.SearchNodeSessions200JSONResponse(convert.SessionSearchResultToAPI(result)), nil
}

func (s *Server) GetNodeSettings(
	ctx context.Context,
	req api.GetNodeSettingsRequestObject,
) (api.GetNodeSettingsResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var state domain.NodeSettingsState
	if isLocal {
		svc, ok := s.engine.(domain.NodeSettingsService)
		if !ok {
			return nil, fmt.Errorf("%w: node settings are not supported", domain.ErrUnsupportedCapability)
		}
		state, err = svc.GetNodeSettings(ctx)
	} else {
		peers, pErr := s.requireSearchAndSettingsPeers()
		if pErr != nil {
			return nil, pErr
		}
		state, err = peers.GetNodeSettings(ctx, req.NodeId)
	}
	if err != nil {
		return nil, err
	}
	return api.GetNodeSettings200JSONResponse(convert.NodeSettingsStateToAPI(state)), nil
}

func (s *Server) UpdateNodeSettings(
	ctx context.Context,
	req api.UpdateNodeSettingsRequestObject,
) (api.UpdateNodeSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	updateReq := domain.UpdateNodeSettingsRequest{
		ExpectedVersion: req.Body.ExpectedVersion,
		Settings:        convert.NodeSettingsFromAPI(req.Body.Settings),
	}

	var state domain.NodeSettingsState
	if isLocal {
		svc, ok := s.engine.(domain.NodeSettingsService)
		if !ok {
			return nil, fmt.Errorf("%w: node settings are not supported", domain.ErrUnsupportedCapability)
		}
		state, err = svc.UpdateNodeSettings(ctx, updateReq)
	} else {
		peers, pErr := s.requireSearchAndSettingsPeers()
		if pErr != nil {
			return nil, pErr
		}
		state, err = peers.UpdateNodeSettings(ctx, req.NodeId, updateReq)
	}
	if err != nil {
		return nil, err
	}
	return api.UpdateNodeSettings200JSONResponse(convert.NodeSettingsStateToAPI(state)), nil
}

func (s *Server) RegenerateSessionTitle(
	ctx context.Context,
	req api.RegenerateSessionTitleRequestObject,
) (api.RegenerateSessionTitleResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var sess domain.Session
	if isLocal {
		svc, ok := s.engine.(domain.SessionTitleService)
		if !ok {
			return nil, fmt.Errorf("%w: session title regeneration is not supported", domain.ErrUnsupportedCapability)
		}
		sess, err = svc.RegenerateSessionTitle(ctx, req.Id)
	} else {
		if s.peers == nil {
			return nil, domain.ErrNodeOffline
		}
		peers, ok := s.peers.(sessionTitlePeerRouter)
		if !ok {
			return nil, fmt.Errorf("%w: peer router does not support session title regeneration", domain.ErrUnsupportedCapability)
		}
		sess, err = peers.RegenerateSessionTitle(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	return api.RegenerateSessionTitle200JSONResponse(convert.SessionToAPI(sess)), nil
}

func (s *Server) requireSearchAndSettingsPeers() (searchAndSettingsPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(searchAndSettingsPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support search and node settings", domain.ErrUnsupportedCapability)
	}
	return peers, nil
}

package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type sessionReadPeerRouter interface {
	ListSessions(ctx context.Context, nodeID string, filter domain.SessionListFilter) ([]domain.SessionSummary, error)
	GetSessionDetail(ctx context.Context, nodeID, sessionID string) (domain.SessionDetail, error)
	ReadSessionMessages(ctx context.Context, nodeID, sessionID string, opts domain.ReadSessionMessagesOpts) (domain.SessionMessagesPage, error)
	GetToolCallDetails(ctx context.Context, nodeID, sessionID, streamID, turnID, toolCallID string) (domain.ToolCallDetails, error)
}

func (s *Server) ListSessions(
	ctx context.Context,
	req api.ListSessionsRequestObject,
) (api.ListSessionsResponseObject, error) {
	filter := domain.SessionListFilter{
		Status:           derefStr(req.Params.Status),
		IncludeArchived:  req.Params.IncludeArchived != nil && *req.Params.IncludeArchived,
		IncludeSubagents: req.Params.IncludeSubagents != nil && *req.Params.IncludeSubagents,
		ParentSessionID:  derefStr(req.Params.ParentSessionId),
		Query:            derefStr(req.Params.Query),
	}
	if req.Params.Limit != nil {
		filter.Limit = *req.Params.Limit
	}
	normFilter, err := filter.NormalizeAndValidate()
	if err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var items []domain.SessionSummary
	if isLocal {
		svc, ok := s.engine.(domain.SessionReadService)
		if !ok {
			return nil, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
		}
		items, err = svc.ListSessions(ctx, normFilter)
	} else {
		peers, pErr := s.requireSessionReadPeers()
		if pErr != nil {
			return nil, pErr
		}
		items, err = peers.ListSessions(ctx, req.NodeId, normFilter)
	}
	if err != nil {
		return nil, err
	}
	return api.ListSessions200JSONResponse(convert.ListSessionsToAPI(items)), nil
}

func (s *Server) GetSessionDetail(
	ctx context.Context,
	req api.GetSessionDetailRequestObject,
) (api.GetSessionDetailResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var detail domain.SessionDetail
	if isLocal {
		svc, ok := s.engine.(domain.SessionReadService)
		if !ok {
			return nil, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
		}
		detail, err = svc.GetSessionDetail(ctx, req.Id)
	} else {
		peers, pErr := s.requireSessionReadPeers()
		if pErr != nil {
			return nil, pErr
		}
		detail, err = peers.GetSessionDetail(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	return api.GetSessionDetail200JSONResponse(convert.SessionDetailToAPI(detail)), nil
}

func (s *Server) ReadSessionMessages(
	ctx context.Context,
	req api.ReadSessionMessagesRequestObject,
) (api.ReadSessionMessagesResponseObject, error) {
	opts := domain.ReadSessionMessagesOpts{
		AfterSeq:     req.Params.AfterSeq,
		IncludeTools: req.Params.IncludeTools != nil && *req.Params.IncludeTools,
	}
	if req.Params.Tail != nil {
		opts.Tail = *req.Params.Tail
	}
	if req.Params.Limit != nil {
		opts.Limit = *req.Params.Limit
	}
	normOpts, err := opts.NormalizeAndValidate()
	if err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var page domain.SessionMessagesPage
	if isLocal {
		svc, ok := s.engine.(domain.SessionReadService)
		if !ok {
			return nil, fmt.Errorf("%w: session read API is not supported", domain.ErrUnsupportedCapability)
		}
		page, err = svc.ReadSessionMessages(ctx, req.Id, normOpts)
	} else {
		peers, pErr := s.requireSessionReadPeers()
		if pErr != nil {
			return nil, pErr
		}
		page, err = peers.ReadSessionMessages(ctx, req.NodeId, req.Id, normOpts)
	}
	if err != nil {
		return nil, err
	}
	return api.ReadSessionMessages200JSONResponse(convert.SessionMessagesPageToAPI(page)), nil
}

func (s *Server) GetSessionToolCallDetails(
	ctx context.Context,
	req api.GetSessionToolCallDetailsRequestObject,
) (api.GetSessionToolCallDetailsResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	turnID := derefStr(req.Params.TurnId)
	var details domain.ToolCallDetails
	if isLocal {
		svc, ok := s.engine.(domain.SessionReadService)
		if !ok {
			return nil, fmt.Errorf("%w: tool call details API is not supported", domain.ErrUnsupportedCapability)
		}
		details, err = svc.GetToolCallDetails(ctx, req.Id, req.Params.StreamId, turnID, req.Params.ToolCallId)
	} else {
		peers, pErr := s.requireSessionReadPeers()
		if pErr != nil {
			return nil, pErr
		}
		details, err = peers.GetToolCallDetails(ctx, req.NodeId, req.Id, req.Params.StreamId, turnID, req.Params.ToolCallId)
	}
	if err != nil {
		return nil, err
	}
	return api.GetSessionToolCallDetails200JSONResponse(convert.ToolCallDetailsToAPI(details)), nil
}

func (s *Server) requireSessionReadPeers() (sessionReadPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(sessionReadPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support session read API", domain.ErrUnsupportedCapability)
	}
	return peers, nil
}

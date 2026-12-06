package httpapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func (s *Server) ListKnownProjects(ctx context.Context, req api.ListKnownProjectsRequestObject) (api.ListKnownProjectsResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var paths []string
	if isLocal {
		paths, err = s.engine.ListProjectPaths(ctx)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		paths, err = peers.ListProjectPaths(ctx, req.NodeId)
	}
	if err != nil {
		return nil, err
	}
	if paths == nil {
		paths = []string{}
	}
	return api.ListKnownProjects200JSONResponse{Paths: paths}, nil
}

func (s *Server) GetCreationReceipt(ctx context.Context, req api.GetCreationReceiptRequestObject) (api.GetCreationReceiptResponseObject, error) {
	if strings.TrimSpace(req.CommandId) == "" {
		return nil, fmt.Errorf("%w: commandId is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var sessionID string
	if isLocal {
		sessionID, err = s.engine.LookupCreateReceipt(ctx, req.CommandId)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		sessionID, err = peers.LookupCreateReceipt(ctx, req.NodeId, req.CommandId)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(sessionID) == "" {
		return nil, invalidReceiptError(isLocal, "empty creation receipt sessionId")
	}
	return api.GetCreationReceipt200JSONResponse{SessionId: sessionID}, nil
}

func (s *Server) GetInputReceipt(ctx context.Context, req api.GetInputReceiptRequestObject) (api.GetInputReceiptResponseObject, error) {
	if strings.TrimSpace(req.Id) == "" || strings.TrimSpace(req.CommandId) == "" {
		return nil, fmt.Errorf("%w: sessionId and commandId are required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var receipt domain.InputReceipt
	if isLocal {
		receipt, err = s.engine.LookupInputReceipt(ctx, req.Id, req.CommandId)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		receipt, err = peers.LookupInputReceipt(ctx, req.NodeId, req.Id, req.CommandId)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(receipt.SessionID) == "" || receipt.SessionID != req.Id ||
		strings.TrimSpace(receipt.DeliveryAttemptID) == "" || !receipt.DeliveryState.Valid() {
		return nil, invalidReceiptError(isLocal, "invalid input receipt")
	}
	return api.GetInputReceipt200JSONResponse(convert.InputReceiptToAPI(receipt)), nil
}

func invalidReceiptError(isLocal bool, detail string) error {
	if isLocal {
		return fmt.Errorf("%s", detail)
	}
	return fmt.Errorf("%w: %s", domain.ErrPeerUncertain, detail)
}

package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func (s *Server) UpdateQueuedMessage(ctx context.Context, req api.UpdateQueuedMessageRequestObject) (api.UpdateQueuedMessageResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var msg domain.QueuedMessage
	if isLocal {
		msg, err = s.engine.UpdateQueuedMessage(ctx, req.Id, req.MsgId, req.Body.Text)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		msg, err = peers.UpdateQueuedMessage(ctx, req.NodeId, req.Id, req.MsgId, req.Body.Text)
	}
	if err != nil {
		return nil, err
	}
	return api.UpdateQueuedMessage200JSONResponse(convert.QueuedMessageToAPI(msg)), nil
}

func (s *Server) UpdateQueuedMessageVersion(ctx context.Context, req api.UpdateQueuedMessageVersionRequestObject) (api.UpdateQueuedMessageVersionResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	if req.Version < 1 {
		return nil, fmt.Errorf("%w: version must be >= 1", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var msg domain.QueuedMessage
	if isLocal {
		msg, err = s.engine.UpdateQueuedMessageVersion(ctx, req.Id, req.MsgId, req.Version, req.Body.Text)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		msg, err = peers.UpdateQueuedMessageVersion(ctx, req.NodeId, req.Id, req.MsgId, req.Version, req.Body.Text)
	}
	if err != nil {
		return nil, err
	}
	return api.UpdateQueuedMessageVersion200JSONResponse(convert.QueuedMessageToAPI(msg)), nil
}

func (s *Server) DeleteQueuedMessage(ctx context.Context, req api.DeleteQueuedMessageRequestObject) (api.DeleteQueuedMessageResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	if isLocal {
		err = s.engine.DeleteQueuedMessage(ctx, req.Id, req.MsgId)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		err = peers.DeleteQueuedMessage(ctx, req.NodeId, req.Id, req.MsgId)
	}
	if err != nil {
		return nil, err
	}
	return api.DeleteQueuedMessage200JSONResponse{Ok: true}, nil
}

func (s *Server) DeleteQueuedMessageVersion(ctx context.Context, req api.DeleteQueuedMessageVersionRequestObject) (api.DeleteQueuedMessageVersionResponseObject, error) {
	if req.Version < 1 {
		return nil, fmt.Errorf("%w: version must be >= 1", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	if isLocal {
		err = s.engine.DeleteQueuedMessageVersion(ctx, req.Id, req.MsgId, req.Version)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		err = peers.DeleteQueuedMessageVersion(ctx, req.NodeId, req.Id, req.MsgId, req.Version)
	}
	if err != nil {
		return nil, err
	}
	return api.DeleteQueuedMessageVersion200JSONResponse{Ok: true}, nil
}

func (s *Server) ResumeQueue(ctx context.Context, req api.ResumeQueueRequestObject) (api.ResumeQueueResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	if isLocal {
		err = s.engine.ResumeQueue(ctx, req.Id)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		err = peers.ResumeQueue(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}
	return api.ResumeQueue200JSONResponse{Ok: true}, nil
}

func (s *Server) ResumeQueueGuarded(ctx context.Context, req api.ResumeQueueGuardedRequestObject) (api.ResumeQueueGuardedResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	cmd := domain.ResumeQueueGuardedCmd{
		SessionID: req.Id,
		NodeEpoch: req.Body.NodeEpoch,
		Seq:       req.Body.Seq,
	}
	if err := cmd.Validate(); err != nil {
		return nil, err
	}

	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	if isLocal {
		err = s.engine.ResumeQueueGuarded(ctx, cmd)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		err = peers.ResumeQueueGuarded(ctx, req.NodeId, cmd)
	}
	if err != nil {
		return nil, err
	}
	return api.ResumeQueueGuarded200JSONResponse{Ok: true}, nil
}

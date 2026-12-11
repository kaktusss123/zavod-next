package httpapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type peerComposerCatalogRouter interface {
	SearchSessionFiles(ctx context.Context, nodeID, sessionID, query string, limit int) (domain.ProjectFileSearchResult, error)
	SearchProjectFiles(ctx context.Context, nodeID string, projectPaths []string, query string, limit int) (domain.ProjectFileSearchResult, error)
	ListHarnessCommands(ctx context.Context, nodeID, harness, sessionID string, projectPaths []string) (domain.HarnessCommandCatalog, error)
}

func (s *Server) SearchSessionFiles(ctx context.Context, req api.SearchSessionFilesRequestObject) (api.SearchSessionFilesResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}
	query := derefStr(req.Params.Q)
	limit := 0
	if req.Params.Limit != nil {
		limit = int(*req.Params.Limit)
	}

	var res domain.ProjectFileSearchResult
	if isLocal {
		svc, ok := s.engine.(domain.ComposerCatalogService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		res, err = svc.SearchSessionFiles(ctx, req.Id, query, limit)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		catPeers, ok := peers.(peerComposerCatalogRouter)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		res, err = catPeers.SearchSessionFiles(ctx, req.NodeId, req.Id, query, limit)
	}
	if err != nil {
		return nil, err
	}
	return api.SearchSessionFiles200JSONResponse(convert.ProjectFileSearchResultToAPI(res)), nil
}

func (s *Server) SearchProjectFiles(ctx context.Context, req api.SearchProjectFilesRequestObject) (api.SearchProjectFilesResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}
	paths := req.Params.Path
	query := derefStr(req.Params.Q)
	limit := 0
	if req.Params.Limit != nil {
		limit = int(*req.Params.Limit)
	}

	var res domain.ProjectFileSearchResult
	if isLocal {
		svc, ok := s.engine.(domain.ComposerCatalogService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		res, err = svc.SearchProjectFiles(ctx, paths, query, limit)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		catPeers, ok := peers.(peerComposerCatalogRouter)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		res, err = catPeers.SearchProjectFiles(ctx, req.NodeId, paths, query, limit)
	}
	if err != nil {
		return nil, err
	}
	return api.SearchProjectFiles200JSONResponse(convert.ProjectFileSearchResultToAPI(res)), nil
}

func (s *Server) ListHarnessCommands(ctx context.Context, req api.ListHarnessCommandsRequestObject) (api.ListHarnessCommandsResponseObject, error) {
	if strings.TrimSpace(req.Params.Harness) == "" {
		return nil, fmt.Errorf("%w: harness is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}
	sessionID := derefStr(req.Params.SessionId)
	paths := req.Params.Path

	var res domain.HarnessCommandCatalog
	if isLocal {
		svc, ok := s.engine.(domain.ComposerCatalogService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		res, err = svc.ListHarnessCommands(ctx, req.Params.Harness, sessionID, paths)
	} else {
		peers, pErr := s.requirePeers()
		if pErr != nil {
			return nil, pErr
		}
		catPeers, ok := peers.(peerComposerCatalogRouter)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		res, err = catPeers.ListHarnessCommands(ctx, req.NodeId, req.Params.Harness, sessionID, paths)
	}
	if err != nil {
		return nil, err
	}
	return api.ListHarnessCommands200JSONResponse(convert.HarnessCommandCatalogToAPI(res)), nil
}

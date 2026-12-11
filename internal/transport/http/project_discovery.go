package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type projectDiscoveryPeerRouter interface {
	GetProjectCatalog(ctx context.Context, nodeID string) (domain.ProjectCatalog, error)
	ListDirectories(ctx context.Context, nodeID, rawPath string, includeHidden bool) (domain.DirectoryListing, error)
}

func (s *Server) GetProjectCatalog(
	ctx context.Context,
	req api.GetProjectCatalogRequestObject,
) (api.GetProjectCatalogResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var catalog domain.ProjectCatalog
	if isLocal {
		svc, ok := s.engine.(domain.ProjectDiscoveryService)
		if !ok {
			return nil, fmt.Errorf("%w: project discovery is not supported", domain.ErrUnsupportedCapability)
		}
		catalog, err = svc.GetProjectCatalog(ctx)
	} else {
		peers, pErr := s.requireProjectDiscoveryPeers()
		if pErr != nil {
			return nil, pErr
		}
		catalog, err = peers.GetProjectCatalog(ctx, req.NodeId)
	}
	if err != nil {
		return nil, err
	}
	return api.GetProjectCatalog200JSONResponse(convert.ProjectCatalogToAPI(catalog)), nil
}

func (s *Server) ListNodeDirectories(
	ctx context.Context,
	req api.ListNodeDirectoriesRequestObject,
) (api.ListNodeDirectoriesResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	rawPath := derefStr(req.Params.Path)
	includeHidden := req.Params.IncludeHidden != nil && *req.Params.IncludeHidden

	var listing domain.DirectoryListing
	if isLocal {
		svc, ok := s.engine.(domain.ProjectDiscoveryService)
		if !ok {
			return nil, fmt.Errorf("%w: project discovery is not supported", domain.ErrUnsupportedCapability)
		}
		listing, err = svc.ListDirectories(ctx, rawPath, includeHidden)
	} else {
		peers, pErr := s.requireProjectDiscoveryPeers()
		if pErr != nil {
			return nil, pErr
		}
		listing, err = peers.ListDirectories(ctx, req.NodeId, rawPath, includeHidden)
	}
	if err != nil {
		return nil, err
	}
	return api.ListNodeDirectories200JSONResponse(convert.DirectoryListingToAPI(listing)), nil
}

func (s *Server) requireProjectDiscoveryPeers() (projectDiscoveryPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(projectDiscoveryPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support project discovery", domain.ErrUnsupportedCapability)
	}
	return peers, nil
}

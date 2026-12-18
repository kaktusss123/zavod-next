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

type projectClonePeerRouter interface {
	CloneProject(ctx context.Context, nodeID string, req domain.CloneProjectRequest) (domain.ProjectCatalogEntry, error)
}

type projectCloneJobsPeerRouter interface {
	StartProjectClone(ctx context.Context, nodeID string, req domain.CloneProjectRequest) (domain.ProjectCloneJob, error)
	ListProjectClones(ctx context.Context, nodeID string) ([]domain.ProjectCloneJob, error)
	CancelProjectClone(ctx context.Context, nodeID, jobID string) (domain.ProjectCloneJob, error)
}

type projectBranchPeerRouter interface {
	ProjectBranches(ctx context.Context, nodeID, path string) (domain.ProjectBranches, error)
}

func (s *Server) GetProjectBranches(ctx context.Context, req api.GetProjectBranchesRequestObject) (api.GetProjectBranchesResponseObject, error) {
	local, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}
	var result domain.ProjectBranches
	if local {
		reader, ok := s.engine.(domain.ProjectBranchReader)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		result, err = reader.ProjectBranches(ctx, req.Params.Path)
	} else {
		if s.peers == nil {
			return nil, domain.ErrNodeOffline
		}
		peers, ok := s.peers.(projectBranchPeerRouter)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		result, err = peers.ProjectBranches(ctx, req.NodeId, req.Params.Path)
	}
	if err != nil {
		return nil, err
	}
	return api.GetProjectBranches200JSONResponse{
		Current: result.Current, Upstream: result.Upstream, Kind: api.ProjectKind(result.Kind),
		Branches: result.Branches, Truncated: result.Truncated,
	}, nil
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

func (s *Server) CloneProject(
	ctx context.Context,
	req api.CloneProjectRequestObject,
) (api.CloneProjectResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	cloneReq := domain.CloneProjectRequest{
		URL:        req.Body.Url,
		TargetDir:  derefStr(req.Body.TargetDir),
		FolderName: derefStr(req.Body.FolderName),
	}

	var entry domain.ProjectCatalogEntry
	if isLocal {
		svc, ok := s.engine.(domain.ProjectCloneService)
		if !ok {
			return nil, fmt.Errorf("%w: project cloning is not supported", domain.ErrUnsupportedCapability)
		}
		entry, err = svc.CloneProject(ctx, cloneReq)
	} else {
		if s.peers == nil {
			return nil, domain.ErrNodeOffline
		}
		peers, ok := s.peers.(projectClonePeerRouter)
		if !ok {
			return nil, fmt.Errorf("%w: peer router does not support project cloning", domain.ErrUnsupportedCapability)
		}
		entry, err = peers.CloneProject(ctx, req.NodeId, cloneReq)
	}
	if err != nil {
		return nil, err
	}
	return api.CloneProject200JSONResponse{
		Project: convert.ProjectCatalogEntryToAPI(entry),
	}, nil
}

func (s *Server) ListProjectClones(
	ctx context.Context,
	req api.ListProjectClonesRequestObject,
) (api.ListProjectClonesResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var jobs []domain.ProjectCloneJob
	if isLocal {
		svc, ok := s.engine.(domain.ProjectCloneJobService)
		if !ok {
			return nil, fmt.Errorf("%w: async project cloning is not supported", domain.ErrUnsupportedCapability)
		}
		jobs, err = svc.ListProjectClones(ctx)
	} else {
		peers, pErr := s.requireProjectCloneJobsPeers()
		if pErr != nil {
			return nil, pErr
		}
		jobs, err = peers.ListProjectClones(ctx, req.NodeId)
	}
	if err != nil {
		return nil, err
	}
	return api.ListProjectClones200JSONResponse{
		Jobs: convert.ProjectCloneJobsToAPI(jobs),
	}, nil
}

func (s *Server) StartProjectClone(
	ctx context.Context,
	req api.StartProjectCloneRequestObject,
) (api.StartProjectCloneResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", domain.ErrBadRequest)
	}
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	cloneReq := domain.CloneProjectRequest{
		URL:        req.Body.Url,
		TargetDir:  derefStr(req.Body.TargetDir),
		FolderName: derefStr(req.Body.FolderName),
	}

	var job domain.ProjectCloneJob
	if isLocal {
		svc, ok := s.engine.(domain.ProjectCloneJobService)
		if !ok {
			return nil, fmt.Errorf("%w: async project cloning is not supported", domain.ErrUnsupportedCapability)
		}
		job, err = svc.StartProjectClone(ctx, cloneReq)
	} else {
		peers, pErr := s.requireProjectCloneJobsPeers()
		if pErr != nil {
			return nil, pErr
		}
		job, err = peers.StartProjectClone(ctx, req.NodeId, cloneReq)
	}
	if err != nil {
		return nil, err
	}
	return api.StartProjectClone202JSONResponse{
		Job: convert.ProjectCloneJobToAPI(job),
	}, nil
}

func (s *Server) CancelProjectClone(
	ctx context.Context,
	req api.CancelProjectCloneRequestObject,
) (api.CancelProjectCloneResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var job domain.ProjectCloneJob
	if isLocal {
		svc, ok := s.engine.(domain.ProjectCloneJobService)
		if !ok {
			return nil, fmt.Errorf("%w: async project cloning is not supported", domain.ErrUnsupportedCapability)
		}
		job, err = svc.CancelProjectClone(ctx, req.JobId)
	} else {
		peers, pErr := s.requireProjectCloneJobsPeers()
		if pErr != nil {
			return nil, pErr
		}
		job, err = peers.CancelProjectClone(ctx, req.NodeId, req.JobId)
	}
	if err != nil {
		return nil, err
	}
	return api.CancelProjectClone200JSONResponse{
		Job: convert.ProjectCloneJobToAPI(job),
	}, nil
}

func (s *Server) requireProjectCloneJobsPeers() (projectCloneJobsPeerRouter, error) {
	if s.peers == nil {
		return nil, domain.ErrNodeOffline
	}
	peers, ok := s.peers.(projectCloneJobsPeerRouter)
	if !ok {
		return nil, fmt.Errorf("%w: peer router does not support async project cloning", domain.ErrUnsupportedCapability)
	}
	return peers, nil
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

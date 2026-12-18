package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const defaultRecentProjectCatalogLimit = 50

var (
	_ domain.ProjectDiscoveryService = (*Engine)(nil)
	_ domain.ProjectCloneService     = (*Engine)(nil)
	_ domain.ProjectCloneJobService  = (*Engine)(nil)
)

func (e *Engine) supportsProjectDiscovery() bool {
	_, ok := e.workspace.(domain.ProjectDiscoverer)
	return ok
}

func (e *Engine) supportsProjectCloneJobs() bool {
	_, ok := e.workspace.(domain.ProjectCloneJobManager)
	return ok
}

func (e *Engine) ProjectBranches(ctx context.Context, path string) (domain.ProjectBranches, error) {
	reader, ok := e.workspace.(domain.ProjectBranchReader)
	if !ok {
		return domain.ProjectBranches{}, domain.ErrUnsupportedCapability
	}
	branches, err := reader.ProjectBranches(ctx, path)
	if branches.Branches == nil {
		branches.Branches = []string{}
	}
	return branches, err
}

// GetProjectCatalog returns recent projects ordered by recency plus bounded depth-1
// discovered projects and quick filesystem roots on the local node.
func (e *Engine) GetProjectCatalog(ctx context.Context) (domain.ProjectCatalog, error) {
	discoverer, ok := e.workspace.(domain.ProjectDiscoverer)
	if !ok {
		return domain.ProjectCatalog{}, fmt.Errorf("%w: project discovery is not configured", domain.ErrUnsupportedCapability)
	}

	var recent []domain.RecentProjectRecord
	if recentStore, ok := e.store.(domain.RecentProjectStore); ok {
		var err error
		recent, err = recentStore.ListRecentProjects(ctx, defaultRecentProjectCatalogLimit)
		if err != nil {
			return domain.ProjectCatalog{}, err
		}
	} else {
		paths, err := e.store.ListProjectPaths(ctx)
		if err != nil {
			return domain.ProjectCatalog{}, err
		}
		recent = make([]domain.RecentProjectRecord, 0, len(paths))
		for _, p := range paths {
			recent = append(recent, domain.RecentProjectRecord{
				CanonicalPath: p,
				Kind:          domain.ProjectKindDir,
			})
		}
	}

	return discoverer.BuildProjectCatalog(ctx, recent)
}

// ListDirectories performs a bounded read-only depth-1 directory listing on the local node.
func (e *Engine) ListDirectories(ctx context.Context, rawPath string, includeHidden bool) (domain.DirectoryListing, error) {
	discoverer, ok := e.workspace.(domain.ProjectDiscoverer)
	if !ok {
		return domain.DirectoryListing{}, fmt.Errorf("%w: project discovery is not configured", domain.ErrUnsupportedCapability)
	}
	return discoverer.ListDirectories(ctx, rawPath, includeHidden)
}

// CloneProject clones a remote git repository into a directory on the local node.
func (e *Engine) CloneProject(ctx context.Context, req domain.CloneProjectRequest) (domain.ProjectCatalogEntry, error) {
	cloner, ok := e.workspace.(domain.ProjectCloner)
	if !ok {
		return domain.ProjectCatalogEntry{}, fmt.Errorf("%w: project cloning is not configured", domain.ErrUnsupportedCapability)
	}
	return cloner.CloneProject(ctx, req)
}

// StartProjectClone starts an observable background git clone job on the local node.
func (e *Engine) StartProjectClone(ctx context.Context, req domain.CloneProjectRequest) (domain.ProjectCloneJob, error) {
	mgr, ok := e.workspace.(domain.ProjectCloneJobManager)
	if !ok {
		return domain.ProjectCloneJob{}, fmt.Errorf("%w: async project cloning is not configured", domain.ErrUnsupportedCapability)
	}
	return mgr.StartCloneJob(ctx, req)
}

// ListProjectClones lists active and recently finished clone jobs on the local node.
func (e *Engine) ListProjectClones(ctx context.Context) ([]domain.ProjectCloneJob, error) {
	mgr, ok := e.workspace.(domain.ProjectCloneJobManager)
	if !ok {
		return nil, fmt.Errorf("%w: async project cloning is not configured", domain.ErrUnsupportedCapability)
	}
	return mgr.ListCloneJobs(ctx)
}

// CancelProjectClone stops a running clone job or dismisses a finished/failed card on the local node.
func (e *Engine) CancelProjectClone(ctx context.Context, jobID string) (domain.ProjectCloneJob, error) {
	mgr, ok := e.workspace.(domain.ProjectCloneJobManager)
	if !ok {
		return domain.ProjectCloneJob{}, fmt.Errorf("%w: async project cloning is not configured", domain.ErrUnsupportedCapability)
	}
	return mgr.CancelCloneJob(ctx, jobID)
}

// SubscribeProjectClones streams live node clone job snapshots.
func (e *Engine) SubscribeProjectClones(ctx context.Context) (domain.ProjectCloneSubscription, error) {
	mgr, ok := e.workspace.(domain.ProjectCloneJobManager)
	if !ok {
		return nil, fmt.Errorf("%w: async project cloning is not configured", domain.ErrUnsupportedCapability)
	}
	return mgr.SubscribeCloneJobs(ctx)
}

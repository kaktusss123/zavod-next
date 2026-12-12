package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const defaultRecentProjectCatalogLimit = 50

var _ domain.ProjectDiscoveryService = (*Engine)(nil)
var _ domain.ProjectCloneService = (*Engine)(nil)

func (e *Engine) supportsProjectDiscovery() bool {
	_, ok := e.workspace.(domain.ProjectDiscoverer)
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

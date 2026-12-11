package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const maxDraftProjectPathsForCatalog = 10

type composerCatalogInspector interface {
	SearchProjectFiles(ctx context.Context, projects []domain.ProjectRef, query string, limit int) (domain.ProjectFileSearchResult, error)
	ListHarnessCommands(ctx context.Context, harness string, projects []domain.ProjectRef) (domain.HarnessCommandCatalog, error)
}

var _ domain.ComposerCatalogService = (*Engine)(nil)

func (e *Engine) SearchSessionFiles(
	ctx context.Context,
	sessionID string,
	query string,
	limit int,
) (domain.ProjectFileSearchResult, error) {
	if strings.TrimSpace(sessionID) == "" {
		return domain.ProjectFileSearchResult{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.ProjectFileSearchResult{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}
	inspector, ok := e.workspace.(composerCatalogInspector)
	if !ok {
		return domain.ProjectFileSearchResult{}, domain.ErrUnsupportedCapability
	}

	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		return domain.ProjectFileSearchResult{}, err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.ProjectFileSearchResult{}, err
	}
	if len(projects) == 0 {
		return domain.ProjectFileSearchResult{Files: []domain.ProjectFileMatch{}}, nil
	}
	sessionWTs, err := e.resolveSessionWorktrees(ctx, sessionID, projects)
	if err != nil {
		return domain.ProjectFileSearchResult{}, err
	}
	effectiveProjects := appendProjectRefs(projects, sessionWTs.allRefs)

	res, err := inspector.SearchProjectFiles(ctx, effectiveProjects, query, limit)
	if err != nil {
		return domain.ProjectFileSearchResult{}, err
	}

	// Re-verify session and project bindings after I/O so revoked projects never leak file listings.
	if _, err := e.store.GetSession(ctx, sessionID); err != nil {
		return domain.ProjectFileSearchResult{}, err
	}
	currentProjects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.ProjectFileSearchResult{}, err
	}
	allowedNames := make(map[string]struct{}, len(effectiveProjects))
	for _, target := range effectiveProjects {
		required := sessionWTs.parentFor(target)
		if hasProjectBinding(currentProjects, required) {
			allowedNames[target.Name] = struct{}{}
		}
	}
	if len(res.Files) > 0 {
		filtered := make([]domain.ProjectFileMatch, 0, len(res.Files))
		for _, f := range res.Files {
			if _, allowed := allowedNames[f.ProjectName]; allowed {
				filtered = append(filtered, f)
			}
		}
		res.Files = filtered
	}
	return res, nil
}

func (e *Engine) SearchProjectFiles(
	ctx context.Context,
	projectPaths []string,
	query string,
	limit int,
) (domain.ProjectFileSearchResult, error) {
	if e.workspace == nil {
		return domain.ProjectFileSearchResult{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}
	inspector, ok := e.workspace.(composerCatalogInspector)
	if !ok {
		return domain.ProjectFileSearchResult{}, domain.ErrUnsupportedCapability
	}
	projects := e.canonicalizeCatalogProjectPaths(projectPaths)
	if len(projects) == 0 {
		return domain.ProjectFileSearchResult{Files: []domain.ProjectFileMatch{}}, nil
	}
	return inspector.SearchProjectFiles(ctx, projects, query, limit)
}

func (e *Engine) ListHarnessCommands(
	ctx context.Context,
	harness string,
	sessionID string,
	projectPaths []string,
) (domain.HarnessCommandCatalog, error) {
	if strings.TrimSpace(harness) == "" {
		return domain.HarnessCommandCatalog{}, fmt.Errorf("%w: harness is required", domain.ErrBadRequest)
	}
	if e.workspace == nil {
		return domain.HarnessCommandCatalog{}, fmt.Errorf("%w: workspace inspector not configured", domain.ErrBadRequest)
	}
	inspector, ok := e.workspace.(composerCatalogInspector)
	if !ok {
		return domain.HarnessCommandCatalog{}, domain.ErrUnsupportedCapability
	}

	var projects []domain.ProjectRef
	if sid := strings.TrimSpace(sessionID); sid != "" {
		if _, err := e.store.GetSession(ctx, sid); err != nil {
			return domain.HarnessCommandCatalog{}, err
		}
		attached, err := e.store.ListProjects(ctx, sid)
		if err != nil {
			return domain.HarnessCommandCatalog{}, err
		}
		projects = attached
	} else if len(projectPaths) > 0 {
		projects = e.canonicalizeCatalogProjectPaths(projectPaths)
	}

	return inspector.ListHarnessCommands(ctx, harness, projects)
}

func (e *Engine) canonicalizeCatalogProjectPaths(rawPaths []string) []domain.ProjectRef {
	if len(rawPaths) == 0 {
		return nil
	}
	limit := min(len(rawPaths), maxDraftProjectPathsForCatalog)
	out := make([]domain.ProjectRef, 0, limit)
	seen := make(map[string]struct{}, limit)
	for _, raw := range rawPaths[:limit] {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		ref, err := e.workspace.CanonicalizeProject(trimmed)
		if err != nil {
			continue
		}
		if _, dup := seen[ref.CanonicalPath]; dup {
			continue
		}
		seen[ref.CanonicalPath] = struct{}{}
		out = append(out, ref)
	}
	return out
}

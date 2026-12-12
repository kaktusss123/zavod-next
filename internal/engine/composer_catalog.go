package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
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

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return domain.ProjectFileSearchResult{}, err
	}
	projects, err := e.store.ListProjects(ctx, sessionID)
	if err != nil {
		return domain.ProjectFileSearchResult{}, err
	}
	if len(projects) == 0 {
		return domain.ProjectFileSearchResult{Files: []domain.ProjectFileMatch{}}, nil
	}
	sessionWTs, err := e.resolveSessionWorktrees(ctx, sessionID, sess.CreatedAt, projects)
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

	var (
		projects   []domain.ProjectRef
		sessionWTs sessionWorktreeResolution
		sid        = strings.TrimSpace(sessionID)
	)
	if sid != "" {
		sess, err := e.store.GetSession(ctx, sid)
		if err != nil {
			return domain.HarnessCommandCatalog{}, err
		}
		attached, err := e.store.ListProjects(ctx, sid)
		if err != nil {
			return domain.HarnessCommandCatalog{}, err
		}
		sessionWTs, err = e.resolveSessionWorktrees(ctx, sid, sess.CreatedAt, attached)
		if err != nil {
			return domain.HarnessCommandCatalog{}, err
		}
		projects = appendProjectRefs(attached, sessionWTs.allRefs)
	} else if len(projectPaths) > 0 {
		projects = e.canonicalizeCatalogProjectPaths(projectPaths)
	}

	catalog, err := inspector.ListHarnessCommands(ctx, harness, projects)
	if err != nil {
		return domain.HarnessCommandCatalog{}, err
	}

	if sid != "" {
		if _, err := e.store.GetSession(ctx, sid); err != nil {
			return domain.HarnessCommandCatalog{}, err
		}
		currentProjects, err := e.store.ListProjects(ctx, sid)
		if err != nil {
			return domain.HarnessCommandCatalog{}, err
		}
		allStillAuthorized := true
		for _, target := range projects {
			required := sessionWTs.parentFor(target)
			if !hasProjectBinding(currentProjects, required) {
				allStillAuthorized = false
				break
			}
		}
		if !allStillAuthorized {
			filtered := make([]domain.HarnessCommandItem, 0, len(catalog.Commands))
			for _, item := range catalog.Commands {
				if item.Source != "project" {
					filtered = append(filtered, item)
				}
			}
			catalog.Commands = filtered
		}
	}
	return catalog, nil
}

func (e *Engine) canonicalizeCatalogProjectPaths(rawPaths []string) []domain.ProjectRef {
	if len(rawPaths) == 0 {
		return nil
	}
	out := make([]domain.ProjectRef, 0, min(len(rawPaths), maxDraftProjectPathsForCatalog))
	seenPaths := make(map[string]struct{}, maxDraftProjectPathsForCatalog)
	usedNames := make(map[string]struct{}, maxDraftProjectPathsForCatalog)
	for _, raw := range rawPaths {
		if len(out) >= maxDraftProjectPathsForCatalog {
			break
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			continue
		}
		ref, err := e.workspace.CanonicalizeProject(trimmed)
		if err != nil {
			continue
		}
		if _, dup := seenPaths[ref.CanonicalPath]; dup {
			continue
		}
		seenPaths[ref.CanonicalPath] = struct{}{}
		baseName := ref.Name
		if baseName != "" {
			candidate := baseName
			for n := 2; ; n++ {
				if _, taken := usedNames[candidate]; !taken {
					break
				}
				candidate = baseName + "-" + strconv.Itoa(n)
			}
			usedNames[candidate] = struct{}{}
			ref.Name = candidate
		}
		out = append(out, ref)
	}
	return out
}

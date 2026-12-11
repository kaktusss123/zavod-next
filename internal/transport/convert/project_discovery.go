package convert

import (
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func projectCatalogEntriesToAPI(entries []domain.ProjectCatalogEntry) []api.ProjectCatalogEntry {
	out := make([]api.ProjectCatalogEntry, 0, len(entries))
	for _, entry := range entries {
		kind := api.ProjectKind(entry.Kind)
		if kind == "" {
			kind = api.ProjectKindDir
		}
		out = append(out, api.ProjectCatalogEntry{
			Path:       entry.Path,
			Name:       entry.Name,
			Kind:       kind,
			Exists:     entry.Exists,
			LastUsedAt: entry.LastUsedAt,
		})
	}
	return out
}

// ProjectCatalogToAPI converts domain.ProjectCatalog to the OpenAPI wire schema.
func ProjectCatalogToAPI(c domain.ProjectCatalog) api.ProjectCatalogResponse {
	roots := make([]api.DirectoryRoot, 0, len(c.Roots))
	for _, root := range c.Roots {
		roots = append(roots, api.DirectoryRoot{
			Path:  root.Path,
			Label: root.Label,
		})
	}
	return api.ProjectCatalogResponse{
		HomeDir:    strPtr(c.HomeDir),
		Recent:     projectCatalogEntriesToAPI(c.Recent),
		Discovered: projectCatalogEntriesToAPI(c.Discovered),
		Roots:      roots,
	}
}

// DirectoryListingToAPI converts domain.DirectoryListing to the OpenAPI wire schema.
func DirectoryListingToAPI(l domain.DirectoryListing) api.DirectoryListingResponse {
	entries := make([]api.DirectoryEntry, 0, len(l.Entries))
	for _, entry := range l.Entries {
		kind := api.ProjectKind(entry.Kind)
		if kind == "" {
			kind = api.ProjectKindDir
		}
		entries = append(entries, api.DirectoryEntry{
			Path:   entry.Path,
			Name:   entry.Name,
			Kind:   kind,
			Hidden: entry.Hidden,
		})
	}
	curKind := api.ProjectKind(l.CurrentKind)
	if curKind == "" {
		curKind = api.ProjectKindDir
	}
	return api.DirectoryListingResponse{
		CurrentPath: l.CurrentPath,
		ParentPath:  strPtr(l.ParentPath),
		HomeDir:     strPtr(l.HomeDir),
		CurrentKind: curKind,
		Entries:     entries,
		Truncated:   l.Truncated,
	}
}

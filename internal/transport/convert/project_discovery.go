package convert

import (
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func projectCatalogEntriesToAPI(entries []domain.ProjectCatalogEntry) []api.ProjectCatalogEntry {
	out := make([]api.ProjectCatalogEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, ProjectCatalogEntryToAPI(entry))
	}
	return out
}

// ProjectCatalogEntryToAPI converts a single domain.ProjectCatalogEntry to the OpenAPI wire schema.
func ProjectCatalogEntryToAPI(entry domain.ProjectCatalogEntry) api.ProjectCatalogEntry {
	kind := api.ProjectKind(entry.Kind)
	if kind == "" {
		kind = api.ProjectKindDir
	}
	return api.ProjectCatalogEntry{
		Path:       entry.Path,
		Name:       entry.Name,
		Kind:       kind,
		Exists:     entry.Exists,
		LastUsedAt: entry.LastUsedAt,
	}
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

// ProjectCloneJobToAPI converts a domain.ProjectCloneJob to the OpenAPI wire schema.
func ProjectCloneJobToAPI(job domain.ProjectCloneJob) api.ProjectCloneJob {
	var progress *api.ProjectCloneProgress
	if job.Progress != nil {
		p := api.ProjectCloneProgress{
			Phase:         api.ProjectClonePhase(job.Progress.Phase),
			BytesReceived: strPtr(job.Progress.BytesReceived),
			TransferRate:  strPtr(job.Progress.TransferRate),
		}
		if job.Progress.Percent != nil {
			v := *job.Progress.Percent
			p.Percent = &v
		}
		if job.Progress.ObjectsDone != nil {
			v := *job.Progress.ObjectsDone
			p.ObjectsDone = &v
		}
		if job.Progress.ObjectsTotal != nil {
			v := *job.Progress.ObjectsTotal
			p.ObjectsTotal = &v
		}
		progress = &p
	}
	var project *api.ProjectCatalogEntry
	if job.Project != nil {
		converted := ProjectCatalogEntryToAPI(*job.Project)
		project = &converted
	}
	var finishedAt *time.Time
	if job.FinishedAt != nil {
		t := job.FinishedAt.UTC()
		finishedAt = &t
	}
	return api.ProjectCloneJob{
		Id:             job.ID,
		Url:            job.URL,
		Destination:    job.Destination,
		FolderName:     job.FolderName,
		State:          api.ProjectCloneState(job.State),
		Progress:       progress,
		Project:        project,
		Error:          strPtr(job.Error),
		StartedAt:      job.StartedAt.UTC(),
		UpdatedAt:      job.UpdatedAt.UTC(),
		LastActivityAt: job.LastActivityAt.UTC(),
		FinishedAt:     finishedAt,
	}
}

// ProjectCloneJobsToAPI converts a slice of domain.ProjectCloneJob to the OpenAPI wire slice.
func ProjectCloneJobsToAPI(jobs []domain.ProjectCloneJob) []api.ProjectCloneJob {
	out := make([]api.ProjectCloneJob, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, ProjectCloneJobToAPI(job))
	}
	return out
}

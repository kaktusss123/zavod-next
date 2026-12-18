package domain

import (
	"context"
	"time"
)

// RecentProjectRecord is a persisted recent project entry ordered by last usage.
type RecentProjectRecord struct {
	CanonicalPath string
	Kind          ProjectKind
	LastUsedAt    time.Time
}

// ProjectCatalogEntry represents a recent or auto-discovered project/folder on a node.
type ProjectCatalogEntry struct {
	Path       string      `json:"path"`
	Name       string      `json:"name"`
	Kind       ProjectKind `json:"kind"`
	Exists     bool        `json:"exists"`
	LastUsedAt *time.Time  `json:"lastUsedAt,omitempty"`
}

// DirectoryRoot is a quick-jump root shown in the filesystem browser.
type DirectoryRoot struct {
	Path  string `json:"path"`
	Label string `json:"label"`
}

// ProjectCatalog combines recent node projects, bounded depth-1 discovered projects, and quick roots.
type ProjectCatalog struct {
	HomeDir    string                `json:"homeDir,omitempty"`
	Recent     []ProjectCatalogEntry `json:"recent"`
	Discovered []ProjectCatalogEntry `json:"discovered"`
	Roots      []DirectoryRoot       `json:"roots"`
}

// DirectoryEntry represents a single subdirectory returned by ListDirectories.
type DirectoryEntry struct {
	Path   string      `json:"path"`
	Name   string      `json:"name"`
	Kind   ProjectKind `json:"kind"`
	Hidden bool        `json:"hidden"`
}

// DirectoryListing is a bounded depth-1 read-only directory listing on a node.
type DirectoryListing struct {
	CurrentPath string           `json:"currentPath"`
	ParentPath  string           `json:"parentPath,omitempty"`
	HomeDir     string           `json:"homeDir,omitempty"`
	CurrentKind ProjectKind      `json:"currentKind"`
	Entries     []DirectoryEntry `json:"entries"`
	Truncated   bool             `json:"truncated"`
}

// RecentProjectStore is an optional Store capability returning recent projects ordered by usage.
type RecentProjectStore interface {
	ListRecentProjects(ctx context.Context, limit int) ([]RecentProjectRecord, error)
}

// ProjectDiscoverer is an optional WorkspaceInspector capability for bounded discovery and directory listing.
type ProjectDiscoverer interface {
	BuildProjectCatalog(ctx context.Context, recent []RecentProjectRecord) (ProjectCatalog, error)
	ListDirectories(ctx context.Context, rawPath string, includeHidden bool) (DirectoryListing, error)
}

// ProjectDiscoveryService is an optional EngineService capability for project catalog and directory listing.
type ProjectDiscoveryService interface {
	GetProjectCatalog(ctx context.Context) (ProjectCatalog, error)
	ListDirectories(ctx context.Context, rawPath string, includeHidden bool) (DirectoryListing, error)
}

// CloneProjectRequest describes a repository clone request executed on the owning node.
type CloneProjectRequest struct {
	URL        string `json:"url"`
	TargetDir  string `json:"targetDir,omitempty"`
	FolderName string `json:"folderName,omitempty"`
}

// ProjectCloner is an optional WorkspaceInspector capability for cloning git repositories.
type ProjectCloner interface {
	CloneProject(ctx context.Context, req CloneProjectRequest) (ProjectCatalogEntry, error)
}

// ProjectCloneService is an optional EngineService capability for cloning git repositories.
type ProjectCloneService interface {
	CloneProject(ctx context.Context, req CloneProjectRequest) (ProjectCatalogEntry, error)
}

// ProjectCloneState represents the lifecycle state of an observable node clone job.
type ProjectCloneState string

const (
	ProjectCloneStateRunning   ProjectCloneState = "running"
	ProjectCloneStateCompleted ProjectCloneState = "completed"
	ProjectCloneStateFailed    ProjectCloneState = "failed"
	ProjectCloneStateCancelled ProjectCloneState = "cancelled"
)

// ProjectClonePhase represents the coarse git clone stage parsed from `git clone --progress`.
type ProjectClonePhase string

const (
	ProjectClonePhaseConnecting  ProjectClonePhase = "connecting"
	ProjectClonePhaseEnumerating ProjectClonePhase = "enumerating"
	ProjectClonePhaseCounting    ProjectClonePhase = "counting"
	ProjectClonePhaseCompressing ProjectClonePhase = "compressing"
	ProjectClonePhaseReceiving   ProjectClonePhase = "receiving"
	ProjectClonePhaseResolving   ProjectClonePhase = "resolving"
	ProjectClonePhaseCheckout    ProjectClonePhase = "checkout"
	ProjectClonePhaseFinalizing  ProjectClonePhase = "finalizing"
)

// ProjectCloneProgress holds structured progress telemetry parsed from git stderr.
type ProjectCloneProgress struct {
	Phase         ProjectClonePhase `json:"phase"`
	Percent       *int              `json:"percent,omitempty"`
	ObjectsDone   *int              `json:"objectsDone,omitempty"`
	ObjectsTotal  *int              `json:"objectsTotal,omitempty"`
	BytesReceived string            `json:"bytesReceived,omitempty"`
	TransferRate  string            `json:"transferRate,omitempty"`
}

// ProjectCloneJob describes an observable node-owned git clone job.
type ProjectCloneJob struct {
	ID             string                `json:"id"`
	URL            string                `json:"url"`
	Destination    string                `json:"destination"`
	FolderName     string                `json:"folderName"`
	State          ProjectCloneState     `json:"state"`
	Progress       *ProjectCloneProgress `json:"progress,omitempty"`
	Project        *ProjectCatalogEntry  `json:"project,omitempty"`
	Error          string                `json:"error,omitempty"`
	StartedAt      time.Time             `json:"startedAt"`
	UpdatedAt      time.Time             `json:"updatedAt"`
	LastActivityAt time.Time             `json:"lastActivityAt"`
	FinishedAt     *time.Time            `json:"finishedAt,omitempty"`
}

// ProjectCloneSubscription delivers live node clone-job snapshots to subscribers.
type ProjectCloneSubscription interface {
	Initial() []ProjectCloneJob
	Events() <-chan []ProjectCloneJob
	Close()
}

// ProjectCloneJobManager is an optional WorkspaceInspector capability for async observable clone jobs.
type ProjectCloneJobManager interface {
	StartCloneJob(ctx context.Context, req CloneProjectRequest) (ProjectCloneJob, error)
	ListCloneJobs(ctx context.Context) ([]ProjectCloneJob, error)
	CancelCloneJob(ctx context.Context, jobID string) (ProjectCloneJob, error)
	SubscribeCloneJobs(ctx context.Context) (ProjectCloneSubscription, error)
}

// ProjectCloneJobService is an optional EngineService capability for async observable clone jobs.
type ProjectCloneJobService interface {
	StartProjectClone(ctx context.Context, req CloneProjectRequest) (ProjectCloneJob, error)
	ListProjectClones(ctx context.Context) ([]ProjectCloneJob, error)
	CancelProjectClone(ctx context.Context, jobID string) (ProjectCloneJob, error)
	SubscribeProjectClones(ctx context.Context) (ProjectCloneSubscription, error)
}

package domain

import (
	"context"
	"time"
)

// UpdateChannel identifies the GitHub release channel inferred from a node's build version.
type UpdateChannel string

const (
	UpdateChannelEdge   UpdateChannel = "edge"
	UpdateChannelStable UpdateChannel = "stable"
	UpdateChannelDev    UpdateChannel = "dev"
)

// UpdateState represents the lifecycle state of a node's software updater.
type UpdateState string

const (
	UpdateStateIdle        UpdateState = "idle"
	UpdateStateChecking    UpdateState = "checking"
	UpdateStateAvailable   UpdateState = "available"
	UpdateStateDownloading UpdateState = "downloading"
	UpdateStateVerifying   UpdateState = "verifying"
	UpdateStateRestarting  UpdateState = "restarting"
	UpdateStateError       UpdateState = "error"
)

// UpdateBuildInfo describes the currently running executable build and target platform.
type UpdateBuildInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"builtAt,omitempty"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// UpdateRelease describes an available GitHub release candidate for a node.
type UpdateRelease struct {
	Tag         string     `json:"tag"`
	Version     string     `json:"version"`
	Commit      string     `json:"commit"`
	BuiltAt     string     `json:"builtAt,omitempty"`
	PublishedAt *time.Time `json:"publishedAt,omitempty"`
	HTMLURL     string     `json:"htmlUrl,omitempty"`
	Prerelease  bool       `json:"prerelease,omitempty"`
	IsDowngrade bool       `json:"isDowngrade,omitempty"`
}

// UpdateProgress tracks incremental progress while applying an update.
type UpdateProgress struct {
	Phase           string `json:"phase"`
	BytesDownloaded int64  `json:"bytesDownloaded,omitempty"`
	BytesTotal      int64  `json:"bytesTotal,omitempty"`
}

// UpdateActivity summarizes local session counts relevant before restarting for an update.
type UpdateActivity struct {
	RunningSessions       int            `json:"runningSessions"`
	WaitingInputSessions  int            `json:"waitingInputSessions"`
	OtherBlockingSessions int            `json:"otherBlockingSessions"`
	ResumableSessions     *int           `json:"resumableSessions,omitempty"`
	NonResumableReasons   map[string]int `json:"nonResumableReasons,omitempty"`
}

// ApplyUpdateOptions configures an update apply request.
type ApplyUpdateOptions struct {
	AllowDowngrade bool `json:"allowDowngrade,omitempty"`
}

// NodeUpdateStatus is the complete update snapshot for a single node.
type NodeUpdateStatus struct {
	Channel          UpdateChannel   `json:"channel"`
	State            UpdateState     `json:"state"`
	CanSelfUpdate    bool            `json:"canSelfUpdate"`
	DisabledReason   string          `json:"disabledReason,omitempty"`
	NoStableReleases bool            `json:"noStableReleases,omitempty"`
	Current          UpdateBuildInfo `json:"current"`
	Available        *UpdateRelease  `json:"available,omitempty"`
	Progress         *UpdateProgress `json:"progress,omitempty"`
	Activity         UpdateActivity  `json:"activity"`
	LastCheckedAt    *time.Time      `json:"lastCheckedAt,omitempty"`
	NextCheckAt      *time.Time      `json:"nextCheckAt,omitempty"`
	LastError        string          `json:"lastError,omitempty"`
}

// UpdateSubscription streams live NodeUpdateStatus updates after an atomic initial snapshot.
type UpdateSubscription interface {
	Initial() NodeUpdateStatus
	Events() <-chan NodeUpdateStatus
	Close()
}

// NodeUpdateService is the narrow consumer-side port for checking, switching channels,
// applying, and observing software updates on a node.
type NodeUpdateService interface {
	GetUpdateStatus(ctx context.Context) (NodeUpdateStatus, error)
	CheckForUpdates(ctx context.Context) (NodeUpdateStatus, error)
	SetUpdateChannel(ctx context.Context, channel UpdateChannel) (NodeUpdateStatus, error)
	ApplyUpdate(ctx context.Context, opts ApplyUpdateOptions) (NodeUpdateStatus, error)
	SubscribeUpdates(ctx context.Context) (UpdateSubscription, error)
}

// UpdateActivityStore is an optional Store capability counting local sessions by
// update-relevant status and checking for in-flight or uncertain deliveries.
type UpdateActivityStore interface {
	CountUpdateActivity(ctx context.Context) (UpdateActivity, error)
	SessionHasPendingOrUncertainDelivery(ctx context.Context, sessionID string) (bool, error)
}

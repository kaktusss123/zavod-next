package domain

import "context"

// AgySharedPermissions is the visible portion of the native agy profile.
// Version covers the entire file, including settings not exposed to the client.
type AgySharedPermissions struct {
	Allow   []string `json:"allow"`
	Ask     []string `json:"ask"`
	Deny    []string `json:"deny"`
	Version string   `json:"version"`
}

type UpdateAgySharedPermissionsRequest struct {
	Allow           []string `json:"allow"`
	Ask             []string `json:"ask"`
	Deny            []string `json:"deny"`
	ExpectedVersion string   `json:"expectedVersion"`
}

// AgySharedPermissionsService is optional on both drivers and nodes.
type AgySharedPermissionsService interface {
	GetAgySharedPermissions(context.Context) (AgySharedPermissions, error)
	UpdateAgySharedPermissions(context.Context, UpdateAgySharedPermissionsRequest) (AgySharedPermissions, error)
}

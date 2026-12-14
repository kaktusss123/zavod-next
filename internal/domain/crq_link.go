package domain

import "context"

// ChangeRequestLinkService manages explicit session links to pull and merge requests.
type ChangeRequestLinkService interface {
	SetSessionChangeRequestLink(ctx context.Context, sessionID, url string, linked bool) ([]ChangeRequest, error)
}

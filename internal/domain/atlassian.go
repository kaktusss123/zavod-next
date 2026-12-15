package domain

import "context"

// AtlassianConnection is safe to return to the settings UI. A credential
// belongs only to the connect request and the owning node.
type AtlassianConnection struct {
	Product string   `json:"product"`
	Edition string   `json:"edition"`
	BaseURL string   `json:"baseUrl"`
	Email   string   `json:"email"`
	CloudID string   `json:"cloudId"`
	Scope   []string `json:"scope"`
	Account string   `json:"account"`
}

type AtlassianLogin struct {
	Edition string   `json:"edition"`
	BaseURL string   `json:"baseUrl"`
	Email   string   `json:"email"`
	CloudID string   `json:"cloudId"`
	Scope   []string `json:"scope"`
	Token   string   `json:"token"`
}

type AtlassianStatus struct {
	Connections []AtlassianConnection `json:"connections"`
	Unavailable []string              `json:"unavailable,omitempty"`
}

type JiraLookup struct {
	Site  string `json:"site"`
	Query string `json:"query"`
}

type JiraIssue struct {
	Key         string  `json:"key"`
	Title       string  `json:"title"`
	URL         string  `json:"url"`
	Status      string  `json:"status"`
	Description *string `json:"description,omitempty"`
}

type JiraLookupResult struct {
	Issues    []JiraIssue `json:"issues"`
	Truncated bool        `json:"truncated"`
}

type AtlassianSettings interface {
	LookupJiraIssues(context.Context, JiraLookup) (JiraLookupResult, error)
	Status() AtlassianStatus
	Connect(context.Context, string, AtlassianLogin) error
	Disconnect(string) error
}

type AtlassianCommand struct {
	Product    string          `json:"product,omitempty"`
	Login      *AtlassianLogin `json:"login,omitempty"`
	Disconnect bool            `json:"disconnect,omitempty"`
}

type AtlassianProvider interface {
	LookupJiraIssues(context.Context, JiraLookup) (JiraLookupResult, error)
	ManageAtlassian(context.Context, AtlassianCommand) (AtlassianStatus, error)
}

package domain

import (
	"context"
	"regexp"
)

const (
	AtlassianAccessReadOnly  = "read_only"
	AtlassianAccessReadWrite = "read_write"
)

// AtlassianConnection is safe to return to the settings UI. A credential
// belongs only to the connect request and the owning node.
type AtlassianConnection struct {
	Product        string   `json:"product"`
	Edition        string   `json:"edition"`
	BaseURL        string   `json:"baseUrl"`
	Email          string   `json:"email"`
	CloudID        string   `json:"cloudId"`
	Scope          []string `json:"scope"`
	Account        string   `json:"account"`
	AccessMode     string   `json:"accessMode,omitempty"`
	DefaultProject string   `json:"defaultProject,omitempty"`
}

type AtlassianLogin struct {
	Edition        string   `json:"edition"`
	BaseURL        string   `json:"baseUrl"`
	Email          string   `json:"email"`
	CloudID        string   `json:"cloudId"`
	Scope          []string `json:"scope"`
	Token          string   `json:"token,omitempty"`
	AccessMode     string   `json:"accessMode,omitempty"`
	DefaultProject string   `json:"defaultProject,omitempty"`
}

type AtlassianStatus struct {
	Connections []AtlassianConnection `json:"connections"`
	Unavailable []string              `json:"unavailable,omitempty"`
}

var jiraIssueKey = regexp.MustCompile(`^([A-Z][A-Z0-9_]*)-[1-9][0-9]*$`)

// JiraProjectKey returns the project of a canonical issue key, or an empty
// string for an invalid key.
func JiraProjectKey(key string) string {
	if len(key) <= 128 {
		if match := jiraIssueKey.FindStringSubmatch(key); match != nil {
			return match[1]
		}
	}
	return ""
}

type JiraLookup struct {
	CloudID string `json:"cloudId"`
	Site    string `json:"site"`
	Query   string `json:"query"`
}

type JiraIssue struct {
	Key            string  `json:"key"`
	Title          string  `json:"title"`
	URL            string  `json:"url"`
	Status         string  `json:"status"`
	StatusCategory string  `json:"statusCategory,omitempty"`
	Assignee       string  `json:"assignee,omitempty"`
	Mine           bool    `json:"mine,omitempty"`
	Description    *string `json:"description,omitempty"`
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

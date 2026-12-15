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

type AtlassianSettings interface {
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
	ManageAtlassian(context.Context, AtlassianCommand) (AtlassianStatus, error)
}

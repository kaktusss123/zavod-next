package httpapi

import (
	"context"
	"net/http"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

type atlassianPeers interface {
	LookupJiraIssues(context.Context, string, domain.JiraLookup) (domain.JiraLookupResult, error)
	ManageAtlassian(context.Context, string, domain.AtlassianCommand) (domain.AtlassianStatus, error)
}

func (l inputBodyLimiter) LookupJiraIssues(w http.ResponseWriter, r *http.Request, nodeID api.NodeId) {
	var q api.JiraLookup
	if validateStrictJSONBody(w, r, &q, 16<<10, "invalid Jira lookup") {
		l.ServerInterface.LookupJiraIssues(w, r, nodeID)
	}
}

func (s *Server) LookupJiraIssues(ctx context.Context, req api.LookupJiraIssuesRequestObject) (api.LookupJiraIssuesResponseObject, error) {
	if req.Body == nil {
		return nil, domain.ErrBadRequest
	}
	local, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}
	query := domain.JiraLookup{Site: req.Body.Site, CloudID: req.Body.CloudId, Query: req.Body.Query}
	var result domain.JiraLookupResult
	if local {
		svc, ok := s.engine.(domain.AtlassianProvider)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		result, err = svc.LookupJiraIssues(ctx, query)
	} else {
		peers, ok := s.peers.(atlassianPeers)
		if !ok {
			return nil, domain.ErrNodeOffline
		}
		result, err = peers.LookupJiraIssues(ctx, req.NodeId, query)
	}
	if err != nil {
		return nil, err
	}
	out := api.LookupJiraIssues200JSONResponse{Issues: make([]api.JiraIssue, 0, len(result.Issues)), Truncated: result.Truncated}
	for _, i := range result.Issues {
		var cat *string
		if i.StatusCategory != "" {
			v := i.StatusCategory
			cat = &v
		}
		var assignee *string
		if i.Assignee != "" {
			v := i.Assignee
			assignee = &v
		}
		var mine *bool
		if i.Mine {
			v := true
			mine = &v
		}
		out.Issues = append(out.Issues, api.JiraIssue{
			Key:            i.Key,
			Title:          i.Title,
			Url:            i.URL,
			Status:         i.Status,
			StatusCategory: cat,
			Assignee:       assignee,
			Mine:           mine,
			Description:    i.Description,
		})
	}
	return out, nil
}

func (s *Server) atlassian(ctx context.Context, nodeID string, cmd domain.AtlassianCommand) (api.AtlassianStatus, error) {
	var out api.AtlassianStatus
	local, err := s.isLocalNode(ctx, nodeID)
	if err != nil {
		return out, err
	}
	var status domain.AtlassianStatus
	if local {
		svc, ok := s.engine.(domain.AtlassianProvider)
		if !ok {
			return out, domain.ErrUnsupportedCapability
		}
		status, err = svc.ManageAtlassian(ctx, cmd)
	} else {
		peers, ok := s.peers.(atlassianPeers)
		if !ok {
			return out, domain.ErrNodeOffline
		}
		status, err = peers.ManageAtlassian(ctx, nodeID, cmd)
	}
	if err != nil {
		return out, err
	}
	out.Connections = make([]api.AtlassianConnection, 0, len(status.Connections))
	for _, product := range status.Unavailable {
		out.Unavailable = append(out.Unavailable, api.AtlassianProduct(product))
	}
	for _, c := range status.Connections {
		mode := api.AtlassianAccessMode(c.AccessMode)
		if mode == "" {
			mode = api.AtlassianAccessMode(domain.AtlassianAccessReadOnly)
		}
		var defaultProject *string
		if c.DefaultProject != "" {
			v := c.DefaultProject
			defaultProject = &v
		}
		out.Connections = append(out.Connections, api.AtlassianConnection{
			Product: api.AtlassianProduct(c.Product), Edition: api.AtlassianEdition(c.Edition),
			BaseUrl: c.BaseURL, CloudId: c.CloudID, Email: c.Email, Account: c.Account, Scope: c.Scope,
			AccessMode: &mode, DefaultProject: defaultProject,
		})
	}
	return out, nil
}

func (s *Server) GetAtlassianStatus(ctx context.Context, req api.GetAtlassianStatusRequestObject) (api.GetAtlassianStatusResponseObject, error) {
	status, err := s.atlassian(ctx, req.NodeId, domain.AtlassianCommand{})
	return api.GetAtlassianStatus200JSONResponse(status), err
}

func (l inputBodyLimiter) ConnectAtlassian(w http.ResponseWriter, r *http.Request, nodeID api.NodeId, product api.AtlassianProduct) {
	var login api.AtlassianLogin
	if validateStrictJSONBody(w, r, &login, 32<<10, "invalid Atlassian login") {
		l.ServerInterface.ConnectAtlassian(w, r, nodeID, product)
	}
}

func (s *Server) ConnectAtlassian(ctx context.Context, req api.ConnectAtlassianRequestObject) (api.ConnectAtlassianResponseObject, error) {
	b := req.Body
	if b == nil {
		return nil, domain.ErrBadRequest
	}
	login := domain.AtlassianLogin{BaseURL: b.BaseUrl, Edition: string(b.Edition), Scope: b.Scope}
	if b.Token != nil {
		login.Token = *b.Token
	}
	if b.Email != nil {
		login.Email = *b.Email
	}
	if b.CloudId != nil {
		login.CloudID = *b.CloudId
	}
	if b.AccessMode != nil {
		login.AccessMode = string(*b.AccessMode)
	}
	if b.DefaultProject != nil {
		login.DefaultProject = *b.DefaultProject
	}
	status, err := s.atlassian(ctx, req.NodeId, domain.AtlassianCommand{Product: string(req.Product), Login: &login})
	return api.ConnectAtlassian200JSONResponse(status), err
}

func (s *Server) DisconnectAtlassian(ctx context.Context, req api.DisconnectAtlassianRequestObject) (api.DisconnectAtlassianResponseObject, error) {
	status, err := s.atlassian(ctx, req.NodeId, domain.AtlassianCommand{Product: string(req.Product), Disconnect: true})
	return api.DisconnectAtlassian200JSONResponse(status), err
}

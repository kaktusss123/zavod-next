package httpapi

import (
	"context"
	"net/http"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

type atlassianPeers interface {
	ManageAtlassian(context.Context, string, domain.AtlassianCommand) (domain.AtlassianStatus, error)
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
		out.Connections = append(out.Connections, api.AtlassianConnection{
			Product: api.AtlassianProduct(c.Product), Edition: api.AtlassianEdition(c.Edition),
			BaseUrl: c.BaseURL, CloudId: c.CloudID, Email: c.Email, Account: c.Account, Scope: c.Scope,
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
	if b == nil || b.Token == nil {
		return nil, domain.ErrBadRequest
	}
	login := domain.AtlassianLogin{BaseURL: b.BaseUrl, Edition: string(b.Edition), Scope: b.Scope, Token: *b.Token}
	if b.Email != nil {
		login.Email = *b.Email
	}
	if b.CloudId != nil {
		login.CloudID = *b.CloudId
	}
	status, err := s.atlassian(ctx, req.NodeId, domain.AtlassianCommand{Product: string(req.Product), Login: &login})
	return api.ConnectAtlassian200JSONResponse(status), err
}

func (s *Server) DisconnectAtlassian(ctx context.Context, req api.DisconnectAtlassianRequestObject) (api.DisconnectAtlassianResponseObject, error) {
	status, err := s.atlassian(ctx, req.NodeId, domain.AtlassianCommand{Product: string(req.Product), Disconnect: true})
	return api.DisconnectAtlassian200JSONResponse(status), err
}

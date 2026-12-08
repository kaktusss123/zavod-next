package httpapi

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

type secretFilePeerRouter interface {
	ListSecretFiles(ctx context.Context, nodeID, sessionID string) ([]domain.SecretFile, error)
}

func (s *Server) ListSecretFiles(ctx context.Context, req api.ListSecretFilesRequestObject) (api.ListSecretFilesResponseObject, error) {
	isLocal, err := s.isLocalNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	var items []domain.SecretFile
	if isLocal {
		svc, ok := s.engine.(domain.SecretFileService)
		if !ok {
			return nil, domain.ErrUnsupportedCapability
		}
		items, err = svc.ListSecretFiles(ctx, req.Id)
	} else {
		peers, ok := s.peers.(secretFilePeerRouter)
		if !ok {
			if s.peers == nil {
				return nil, domain.ErrNodeOffline
			}
			return nil, domain.ErrUnsupportedCapability
		}
		items, err = peers.ListSecretFiles(ctx, req.NodeId, req.Id)
	}
	if err != nil {
		return nil, err
	}

	out := make([]api.SecretFile, 0, len(items))
	for _, sf := range items {
		out = append(out, convert.SecretFileToAPI(sf))
	}
	return api.ListSecretFiles200JSONResponse{
		Items: out,
	}, nil
}

package engine

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) ManageAtlassian(ctx context.Context, cmd domain.AtlassianCommand) ([]domain.AtlassianConnection, error) {
	svc := e.cfg.Atlassian
	if svc == nil {
		return nil, domain.ErrUnsupportedCapability
	}
	var err error
	switch {
	case cmd.Login != nil && !cmd.Disconnect:
		err = svc.Connect(ctx, cmd.Product, *cmd.Login)
	case cmd.Login == nil && cmd.Disconnect:
		err = svc.Disconnect(cmd.Product)
	case cmd.Product != "" || cmd.Login != nil:
		return nil, domain.ErrBadRequest
	}
	if err != nil {
		return nil, err
	}
	return svc.Connections()
}

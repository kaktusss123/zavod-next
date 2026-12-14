package engine

import (
	"context"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (e *Engine) agyPermissions() domain.AgySharedPermissionsService {
	svc, _ := e.drivers["agy"].(domain.AgySharedPermissionsService)
	return svc
}

func (e *Engine) GetAgySharedPermissions(ctx context.Context) (domain.AgySharedPermissions, error) {
	if svc := e.agyPermissions(); svc != nil {
		return svc.GetAgySharedPermissions(ctx)
	}
	return domain.AgySharedPermissions{}, domain.ErrUnsupportedCapability
}

func (e *Engine) UpdateAgySharedPermissions(ctx context.Context, req domain.UpdateAgySharedPermissionsRequest) (domain.AgySharedPermissions, error) {
	if svc := e.agyPermissions(); svc != nil {
		return svc.UpdateAgySharedPermissions(ctx, req)
	}
	return domain.AgySharedPermissions{}, domain.ErrUnsupportedCapability
}

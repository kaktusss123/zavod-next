package httpapi

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func (s *Server) GetHarnessLaunchConfig(
	_ context.Context,
	_ api.GetHarnessLaunchConfigRequestObject,
) (api.GetHarnessLaunchConfigResponseObject, error) {
	return nil, fmt.Errorf("%w: harness launch config not implemented yet", domain.ErrBadRequest)
}

func (s *Server) UpdateHarnessLaunchConfig(
	_ context.Context,
	_ api.UpdateHarnessLaunchConfigRequestObject,
) (api.UpdateHarnessLaunchConfigResponseObject, error) {
	return nil, fmt.Errorf("%w: harness launch config not implemented yet", domain.ErrBadRequest)
}

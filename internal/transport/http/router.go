package httpapi

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

// MountOpenAPI registers all generated OpenAPI REST routes onto router using structured JSON errors.
func MountOpenAPI(router chi.Router, srv api.StrictServerInterface) {
	strict := api.NewStrictHandlerWithOptions(srv, nil, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			convert.WriteError(w, fmt.Errorf("%w: %w", domain.ErrBadRequest, err))
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			convert.WriteError(w, err)
		},
	})

	api.HandlerWithOptions(strict, api.ChiServerOptions{
		BaseRouter: router,
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			convert.WriteError(w, fmt.Errorf("%w: %w", domain.ErrBadRequest, err))
		},
	})
}

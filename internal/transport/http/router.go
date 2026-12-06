package httpapi

import (
	"context"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

// MountOpenAPI registers all generated OpenAPI REST routes onto router using structured JSON errors.
func MountOpenAPI(router chi.Router, srv api.StrictServerInterface) {
	mountOpenAPI(router, srv, maxInputBodyBytes)
}

func mountOpenAPI(router chi.Router, srv api.StrictServerInterface, inputBodyLimit int64) {
	strict := api.NewStrictHandlerWithOptions(srv, []api.StrictMiddlewareFunc{noStoreRecoveryReads, finishInputBody}, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			convert.WriteError(w, inputBodyError(err))
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			convert.WriteError(w, err)
		},
	})

	api.HandlerWithOptions(inputBodyLimiter{ServerInterface: strict, maxBytes: inputBodyLimit}, api.ChiServerOptions{
		BaseRouter: router,
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			convert.WriteError(w, fmt.Errorf("%w: %w", domain.ErrBadRequest, err))
		},
	})
}

func noStoreRecoveryReads(next api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
	switch operationID {
	case "ListKnownProjects", "GetCreationReceipt", "GetInputReceipt", "GetSessionUpload":
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			w.Header().Set("Cache-Control", "no-store")
			return next(ctx, w, r, request)
		}
	default:
		return next
	}
}

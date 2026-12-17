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
	mountOpenAPI(router, srv, maxInputBodyBytes)
}

func mountOpenAPI(router chi.Router, srv api.StrictServerInterface, inputBodyLimit int64) {
	strict := api.NewStrictHandlerWithOptions(srv, []api.StrictMiddlewareFunc{finishInputBody, attachUploadResponseController}, api.StrictHTTPServerOptions{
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

	if contentSrv, ok := srv.(interface {
		HandleGetSessionUploadContent(http.ResponseWriter, *http.Request)
	}); ok {
		router.Get("/api/nodes/{nodeId}/sessions/{id}/uploads/{attachmentId}/content", contentSrv.HandleGetSessionUploadContent)
	}
	if fileContentSrv, ok := srv.(interface {
		HandleGetSessionFileContent(http.ResponseWriter, *http.Request)
	}); ok {
		router.Get("/api/nodes/{nodeId}/sessions/{id}/file/content", fileContentSrv.HandleGetSessionFileContent)
		router.Head("/api/nodes/{nodeId}/sessions/{id}/file/content", fileContentSrv.HandleGetSessionFileContent)
	}
}

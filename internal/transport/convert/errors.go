package convert

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

// MapError maps a domain or transport error to an HTTP status code and OpenAPI ErrorResponse.
func MapError(err error) (int, api.ErrorResponse) {
	if err == nil {
		return http.StatusOK, api.ErrorResponse{}
	}
	msg := err.Error()

	switch {
	case errors.Is(err, domain.ErrNodeOffline):
		return http.StatusServiceUnavailable, api.ErrorResponse{
			Code:    api.ErrorCodeNodeOffline,
			Message: msg,
		}
	case errors.Is(err, domain.ErrPeerUncertain):
		return http.StatusBadGateway, api.ErrorResponse{
			Code:    api.ErrorCodePeerOutcomeUncertain,
			Message: msg,
		}
	case errors.Is(err, domain.ErrBadRequest), errors.Is(err, domain.ErrUnsupportedCapability):
		resp := api.ErrorResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: msg,
		}
		var failure *domain.ProjectPreparationError
		if errors.As(err, &failure) {
			resp.Preparation = &api.ProjectPreparationError{
				Path: failure.Path, Reason: failure.Reason, Ref: strPtr(failure.Ref),
				Message: failure.Message, Updated: failure.Updated,
			}
		}
		return http.StatusBadRequest, resp
	case errors.Is(err, domain.ErrUnauthorized):
		return http.StatusUnauthorized, api.ErrorResponse{
			Code:    api.ErrorCodeUnauthorized,
			Message: msg,
		}
	case errors.Is(err, domain.ErrForbidden):
		return http.StatusForbidden, api.ErrorResponse{
			Code:    api.ErrorCodeForbidden,
			Message: msg,
		}
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound, api.ErrorResponse{
			Code:    api.ErrorCodeNotFound,
			Message: msg,
		}
	case errors.Is(err, domain.ErrLaunchSuperseded):
		return http.StatusConflict, api.ErrorResponse{
			Code:    api.ErrorCodeLaunchSuperseded,
			Message: msg,
		}
	case errors.Is(err, domain.ErrConflict), errors.Is(err, domain.ErrQueuePaused):
		resp := api.ErrorResponse{
			Code:    api.ErrorCodeConflict,
			Message: msg,
		}
		if reason := domain.ConflictReasonOf(err); reason != "" {
			resp.Details = map[string]any{"reason": string(reason)}
		}
		return http.StatusConflict, resp
	case errors.Is(err, domain.ErrPayloadTooLarge):
		return http.StatusRequestEntityTooLarge, api.ErrorResponse{
			Code:    api.ErrorCodePayloadTooLarge,
			Message: msg,
		}
	default:
		return http.StatusInternalServerError, api.ErrorResponse{
			Code:    api.ErrorCodeInternalError,
			Message: msg,
		}
	}
}

// WriteError writes a domain error as an OpenAPI ErrorResponse JSON payload.
func WriteError(w http.ResponseWriter, err error) {
	status, resp := MapError(err)
	WriteErrorResponse(w, status, resp)
}

// WriteErrorResponse writes an explicit status code and ErrorResponse as JSON.
func WriteErrorResponse(w http.ResponseWriter, status int, resp api.ErrorResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

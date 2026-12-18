package httpapi

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

// Reserve up to six wire bytes per text byte for JSON Unicode escapes, plus
// room for the request envelope and attachment references (inline image bytes
// are uploaded separately up to 10 MiB each / 48 MiB per turn and encoded
// inside the 68 MiB driver write frame).
const maxInputBodyBytes = 32 << 20

// The generated strict handler decodes JSON before applying its middleware.
type inputBodyLimiter struct {
	api.ServerInterface
	maxBytes int64
}

// Reject duplicate keys and trailing data before the generated handler decodes
// a state change. Never echo malformed request contents in errors.
func validateStrictJSONBody(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64, message string) bool {
	if r.Body == nil {
		convert.WriteError(w, domain.ErrBadRequest)
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if int64(len(raw)) > maxBytes {
		convert.WriteError(w, domain.ErrPayloadTooLarge)
		return false
	}
	if err != nil || json.Unmarshal(raw, dst, json.RejectUnknownMembers(true)) != nil {
		convert.WriteError(w, fmt.Errorf("%w: %s", domain.ErrBadRequest, message))
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return true
}

func (l inputBodyLimiter) AcceptCommand(w http.ResponseWriter, r *http.Request, nodeID api.NodeId, nodeEpoch api.IntakeNodeEpoch, commandID api.IntakeCommandId) {
	if l.limit(w, r) {
		l.ServerInterface.AcceptCommand(w, r, nodeID, nodeEpoch, commandID)
	}
}

func (l inputBodyLimiter) SubmitInput(w http.ResponseWriter, r *http.Request, nodeID api.NodeId, id api.SessionId, params api.SubmitInputParams) {
	if l.limit(w, r) {
		l.ServerInterface.SubmitInput(w, r, nodeID, id, params)
	}
}

func (l inputBodyLimiter) SteerSession(w http.ResponseWriter, r *http.Request, nodeID api.NodeId, id api.SessionId, params api.SteerSessionParams) {
	if l.limit(w, r) {
		l.ServerInterface.SteerSession(w, r, nodeID, id, params)
	}
}

func (l inputBodyLimiter) UpdateQueuedMessage(w http.ResponseWriter, r *http.Request, nodeID api.NodeId, id api.SessionId, msgID api.MessageId) {
	if l.limit(w, r) {
		l.ServerInterface.UpdateQueuedMessage(w, r, nodeID, id, msgID)
	}
}

func (l inputBodyLimiter) UpdateQueuedMessageVersion(w http.ResponseWriter, r *http.Request, nodeID api.NodeId, id api.SessionId, msgID api.MessageId, version api.MessageVersion) {
	if l.limit(w, r) {
		l.ServerInterface.UpdateQueuedMessageVersion(w, r, nodeID, id, msgID, version)
	}
}

type limitedInputBody struct{ io.ReadCloser }

func (l inputBodyLimiter) limit(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength > l.maxBytes {
		convert.WriteError(w, inputBodyError(&http.MaxBytesError{Limit: l.maxBytes}))
		return false
	}
	if r.Body != nil {
		r.Body = limitedInputBody{http.MaxBytesReader(w, r.Body, l.maxBytes)}
	}
	return true
}

func finishInputBody(next api.StrictHandlerFunc, _ string) api.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		// The decoder may stop at the first JSON value. Check the rest of the
		// limited body before applying the command, including for chunked input.
		if body, ok := r.Body.(limitedInputBody); ok {
			if _, err := io.Copy(io.Discard, body); err != nil {
				return nil, inputBodyError(err)
			}
		}
		return next(ctx, w, r, request)
	}
}

func inputBodyError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return fmt.Errorf("%w: input JSON body exceeds %d bytes", domain.ErrPayloadTooLarge, tooLarge.Limit)
	}
	return fmt.Errorf("%w: %w", domain.ErrBadRequest, err)
}

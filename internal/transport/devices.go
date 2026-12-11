package transport

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func mountDevices(r chi.Router, hub *peer.Hub) {
	const path = "/api/auth/devices/{nodeId}"
	handler := func(w http.ResponseWriter, r *http.Request) {
		// The custom header requires a preflight cross-origin. The CLI has no Origin.
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		origin := r.Header.Get("Origin")
		if r.Header.Get("X-Zavod-Devices") != "1" || (origin != "" && !strings.EqualFold(origin, scheme+"://"+r.Host)) {
			convert.WriteError(w, domain.ErrForbidden)
			return
		}
		req := peer.DeviceRequest{Action: "list"}
		switch r.Method {
		case http.MethodPost:
			var input struct {
				Label string `json:"label"`
			}
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			dec.DisallowUnknownFields()
			if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF {
				convert.WriteError(w, domain.ErrBadRequest)
				return
			}
			req = peer.DeviceRequest{Action: "create", Label: input.Label}
		case http.MethodDelete:
			req = peer.DeviceRequest{Action: "revoke", ID: chi.URLParam(r, "id")}
		}
		out, err := hub.Devices(r.Context(), chi.URLParam(r, "nodeId"), req)
		if err != nil {
			convert.WriteError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			if out.Link == nil {
				convert.WriteError(w, domain.ErrNodeOffline)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(out.Link)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			if out.List == nil {
				convert.WriteError(w, domain.ErrNodeOffline)
				return
			}
			_ = json.NewEncoder(w).Encode(out.List)
		}
	}
	r.Get(path, handler)
	r.Post(path, handler)
	r.Delete(path+"/{id}", handler)
}

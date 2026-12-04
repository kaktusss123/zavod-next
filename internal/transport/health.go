package transport

import (
	"encoding/json"
	"net/http"

	"github.com/kaktusss123/zavod-next/internal/buildinfo"
	"github.com/kaktusss123/zavod-next/internal/domain"
)

type healthResponse struct {
	OK bool `json:"ok"`
	buildinfo.Info
	NodeID         string `json:"nodeId"`
	Name           string `json:"name"`
	ActiveSessions int    `json:"activeSessions"`
}

func healthHandler(engine domain.EngineService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		activity, err := engine.NodeActivity(r.Context())
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("{\"ok\":false}\n"))
			return
		}
		_ = json.NewEncoder(w).Encode(healthResponse{
			OK:             true,
			Info:           buildinfo.Current(),
			NodeID:         activity.NodeID,
			Name:           activity.Name,
			ActiveSessions: activity.ActiveSessions,
		})
	}
}

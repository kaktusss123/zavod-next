package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

type peerLocalNodeView struct {
	NodeID string          `json:"nodeId"`
	Name   string          `json:"name"`
	Role   domain.NodeRole `json:"role"`
}

type inboundPeerView struct {
	BindingID  string     `json:"bindingId,omitempty"`
	PeerID     string     `json:"peerId"`
	Name       string     `json:"name"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"lastSeenAt,omitempty"`
}

// DirectPeerEndpoint describes the optional node-only TLS listener.
type DirectPeerEndpoint struct {
	URL string `json:"url"`
	Pin string `json:"pin"`
}

type listPeersResponse struct {
	Direct    *DirectPeerEndpoint       `json:"direct,omitempty"`
	PublicURL string                    `json:"publicUrl,omitempty"`
	LocalNode peerLocalNodeView         `json:"localNode"`
	Inbound   []inboundPeerView         `json:"inbound"`
	Outbound  []peer.OutboundPeerStatus `json:"outbound"`
}

type peerHandlers struct {
	direct       *DirectPeerEndpoint
	publicURL    string
	engine       domain.EngineService
	authSvc      *auth.Service
	hasAuthStore bool
	intake       domain.PeerIntakeStore
	hub          *peer.Hub
	outbound     atomic.Pointer[peer.OutboundManager]
}

func newPeerHandlers(engine domain.EngineService, authSvc *auth.Service, hasAuthStore bool, hub *peer.Hub, outbound *peer.OutboundManager) *peerHandlers {
	h := &peerHandlers{
		engine:       engine,
		authSvc:      authSvc,
		hasAuthStore: hasAuthStore,
		hub:          hub,
	}
	if outbound != nil {
		h.outbound.Store(outbound)
	}
	return h
}

func (h *peerHandlers) setOutboundManager(mgr *peer.OutboundManager) {
	h.outbound.Store(mgr)
}

func (h *peerHandlers) HandleListPeers(w http.ResponseWriter, r *http.Request) {
	var (
		localInfo domain.NodeInfo
		err       error
	)
	if identityProvider, ok := h.engine.(interface {
		NodeIdentity(context.Context) (domain.NodeInfo, error)
	}); ok {
		localInfo, err = identityProvider.NodeIdentity(r.Context())
	} else {
		localInfo, err = h.engine.NodeInfo(r.Context())
	}
	if err != nil {
		convert.WriteError(w, err)
		return
	}

	onlineMap := make(map[string]domain.NodeInfo)
	if h.hub != nil {
		for _, n := range h.hub.OnlineNodeIDs() {
			onlineMap[n.NodeID] = n
		}
	}

	inbound := []inboundPeerView{}
	if h.authSvc != nil {
		stored, err := h.authSvc.ListPeers(r.Context())
		if err != nil {
			convert.WriteError(w, err)
			return
		}
		for _, p := range stored {
			if p.RevokedAt != nil {
				continue
			}
			live, online := onlineMap[p.PeerID]
			name := p.Name
			if name == "" && online {
				name = live.Name
			}
			if name == "" {
				name = p.PeerID
			}
			lastSeen := p.LastSeenAt
			if online && live.LastSeenAt != nil {
				t := *live.LastSeenAt
				lastSeen = &t
			}
			inbound = append(inbound, inboundPeerView{
				BindingID:  domain.PeerBindingID(p.CredentialHash),
				PeerID:     p.PeerID,
				Name:       name,
				Online:     online,
				LastSeenAt: lastSeen,
			})
		}
	}

	outbound := []peer.OutboundPeerStatus{}
	if mgr := h.outbound.Load(); mgr != nil {
		outbound = mgr.List()
	}

	writeTransportJSON(w, http.StatusOK, listPeersResponse{
		Direct:    h.direct,
		PublicURL: h.publicURL,
		LocalNode: peerLocalNodeView{
			NodeID: localInfo.NodeID,
			Name:   localInfo.Name,
			Role:   localInfo.Role,
		},
		Inbound:  inbound,
		Outbound: outbound,
	})
}

func (h *peerHandlers) HandleConnectPeer(w http.ResponseWriter, r *http.Request) {
	mgr := h.outbound.Load()
	if mgr == nil {
		convert.WriteError(w, fmt.Errorf("%w: outbound peer manager is not configured", domain.ErrUnsupportedCapability))
		return
	}

	const maxConnectBodyBytes = 4 << 10
	if r.ContentLength > maxConnectBodyBytes {
		convert.WriteError(w, domain.ErrPayloadTooLarge)
		return
	}
	var req peer.ConnectRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConnectBodyBytes))
	if err := dec.Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			convert.WriteError(w, domain.ErrPayloadTooLarge)
			return
		}
		convert.WriteError(w, fmt.Errorf("%w: invalid JSON body", domain.ErrBadRequest))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			convert.WriteError(w, domain.ErrPayloadTooLarge)
			return
		}
		convert.WriteError(w, fmt.Errorf("%w: invalid JSON body", domain.ErrBadRequest))
		return
	}

	status, err := mgr.ConnectCommand(r.Context(), req, "")
	if err != nil {
		convert.WriteError(w, err)
		return
	}

	writeTransportJSON(w, http.StatusCreated, status)
}

func (h *peerHandlers) HandleDeletePeer(w http.ResponseWriter, r *http.Request) {
	peerID := strings.TrimSpace(chi.URLParam(r, "peerId"))
	if peerID == "" {
		convert.WriteError(w, fmt.Errorf("%w: peerId is required", domain.ErrBadRequest))
		return
	}

	direction := strings.TrimSpace(r.URL.Query().Get("direction"))
	mgr := h.outbound.Load()

	switch direction {
	case "outbound":
		if mgr == nil {
			convert.WriteError(w, fmt.Errorf("%w: outbound peer manager is not configured", domain.ErrUnsupportedCapability))
			return
		}
		if err := mgr.Disconnect(r.Context(), peerID); err != nil {
			convert.WriteError(w, err)
			return
		}
		writeTransportJSON(w, http.StatusOK, map[string]bool{"ok": true})

	case "inbound":
		if err := h.authSvc.RevokePeer(r.Context(), peerID); err != nil {
			convert.WriteError(w, err)
			return
		}
		writeTransportJSON(w, http.StatusOK, map[string]bool{"ok": true})

	case "":
		var outDisconnected bool
		if mgr != nil {
			outErr := mgr.Disconnect(r.Context(), peerID)
			if outErr == nil {
				outDisconnected = true
			} else if !errors.Is(outErr, domain.ErrNotFound) {
				convert.WriteError(w, outErr)
				return
			}
		}

		if h.hasAuthStore || !outDisconnected {
			inErr := h.authSvc.RevokePeer(r.Context(), peerID)
			if inErr != nil {
				if outDisconnected && errors.Is(inErr, domain.ErrNotFound) {
					writeTransportJSON(w, http.StatusOK, map[string]bool{"ok": true})
					return
				}
				convert.WriteError(w, inErr)
				return
			}
		}

		writeTransportJSON(w, http.StatusOK, map[string]bool{"ok": true})

	default:
		convert.WriteError(w, fmt.Errorf("%w: invalid direction %q (expected inbound or outbound)", domain.ErrBadRequest, direction))
	}
}

func writeTransportJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

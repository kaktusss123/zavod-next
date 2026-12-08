package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

// HubInfo describes the local hub node identity for peer join responses.
type HubInfo struct {
	NodeID string
	Name   string
}

// HubInfoProvider supplies the local hub node identity and display name for peer join responses.
type HubInfoProvider func(ctx context.Context) (HubInfo, error)

// Handlers exposes HTTP endpoints for operator auth cookie redemption and peer pairing.
type Handlers struct {
	svc       *Service
	hubInfoFn HubInfoProvider
}

// NewHandlers constructs HTTP handlers backed by Service.
func NewHandlers(svc *Service, hubInfoFn HubInfoProvider) *Handlers {
	return &Handlers{svc: svc, hubInfoFn: hubInfoFn}
}

type redeemRequest struct {
	Token string `json:"token"`
}

type redeemResponse struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"sessionId"`
	Label     string `json:"label,omitempty"`
}

// HandleRedeem validates an operator session token and sets the long-lived HttpOnly cookie.
// Supports POST JSON {"token":"..."} and legacy GET /api/auth/redeem?token=... links.
func (h *Handlers) HandleRedeem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	var rawToken string
	switch r.Method {
	case http.MethodGet:
		rawToken = strings.TrimSpace(r.URL.Query().Get("token"))
	case http.MethodPost:
		var req redeemRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			convert.WriteError(w, fmt.Errorf("%w: invalid JSON body", domain.ErrBadRequest))
			return
		}
		rawToken = strings.TrimSpace(req.Token)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if rawToken == "" {
		convert.WriteError(w, fmt.Errorf("%w: token is required", domain.ErrUnauthorized))
		return
	}

	sess, err := h.svc.VerifyAuthToken(r.Context(), rawToken)
	if err != nil {
		convert.WriteError(w, err)
		return
	}

	h.svc.SetSessionCookie(w, r, rawToken)

	if r.Method == http.MethodGet {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	writeJSON(w, http.StatusOK, redeemResponse{
		OK:        true,
		SessionID: sess.ID,
		Label:     sess.Label,
	})
}

// HandleLogout clears the operator auth cookie.
func (h *Handlers) HandleLogout(w http.ResponseWriter, r *http.Request) {
	h.svc.ClearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// HandleStatus reports the caller's authentication state without returning 401.
func (h *Handlers) HandleStatus(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.svc.authenticateRequest(w, r)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
			"mode":          "required",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"mode":          principal.Mode,
		"sessionId":     principal.SessionID,
		"label":         principal.Label,
	})
}

// PeerJoinRequest is the JSON body for POST /api/peer/join.
type PeerJoinRequest struct {
	Token  string `json:"token"`
	NodeID string `json:"nodeId,omitempty"`
	Name   string `json:"name,omitempty"`
}

// PeerJoinResponse is the JSON response for POST /api/peer/join.
type PeerJoinResponse struct {
	PeerID     string `json:"peerId"`
	Name       string `json:"name"`
	Credential string `json:"credential"`
	HubNodeID  string `json:"hubNodeId,omitempty"`
	HubName    string `json:"hubName,omitempty"`
}

// HandlePeerJoin atomically consumes a one-time peer invite and returns a revocable peer credential.
func (h *Handlers) HandlePeerJoin(w http.ResponseWriter, r *http.Request) {
	var req PeerJoinRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		convert.WriteError(w, fmt.Errorf("%w: invalid JSON body", domain.ErrBadRequest))
		return
	}

	var hubInfo HubInfo
	if h.hubInfoFn != nil {
		if info, err := h.hubInfoFn(r.Context()); err == nil {
			hubInfo = info
		}
	}
	hubNodeID := strings.TrimSpace(hubInfo.NodeID)
	hubName := strings.TrimSpace(hubInfo.Name)

	peer, rawCred, err := h.svc.JoinPeerForHub(r.Context(), req.Token, req.NodeID, req.Name, hubNodeID)
	if err != nil {
		convert.WriteError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, PeerJoinResponse{
		PeerID:     peer.PeerID,
		Name:       peer.Name,
		Credential: rawCred,
		HubNodeID:  hubNodeID,
		HubName:    hubName,
	})
}

// CreatePeerInviteRequest is the JSON body for POST /api/peer/invites.
type CreatePeerInviteRequest struct {
	Name       string `json:"name"`
	TTLSeconds int64  `json:"ttlSeconds,omitempty"`
}

// CreatePeerInviteResponse is the JSON response for POST /api/peer/invites.
type CreatePeerInviteResponse struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// HandleCreatePeerInvite creates a one-time peer invite (operator-authenticated).
func (h *Handlers) HandleCreatePeerInvite(w http.ResponseWriter, r *http.Request) {
	var req CreatePeerInviteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		convert.WriteError(w, fmt.Errorf("%w: invalid JSON body", domain.ErrBadRequest))
		return
	}
	var ttl time.Duration
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}
	inv, rawToken, err := h.svc.CreatePeerInvite(r.Context(), req.Name, ttl)
	if err != nil {
		convert.WriteError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, CreatePeerInviteResponse{
		ID:        inv.ID,
		Name:      inv.Name,
		Token:     rawToken,
		ExpiresAt: inv.ExpiresAt,
	})
}

// HandleRevokePeer revokes a paired peer and drops its active tunnel (operator-authenticated).
func (h *Handlers) HandleRevokePeer(w http.ResponseWriter, r *http.Request) {
	peerID := chi.URLParam(r, "peerId")
	if err := h.svc.RevokePeer(r.Context(), peerID); err != nil {
		convert.WriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

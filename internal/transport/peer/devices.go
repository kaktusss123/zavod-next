package peer

import (
	"context"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

const methodDevices = "auth.devices"

type DeviceRequest struct {
	Action string `json:"action"`
	Label  string `json:"label,omitempty"`
	ID     string `json:"id,omitempty"`
}

type Device struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	CreatedAt time.Time `json:"createdAt"`
	Pending   bool      `json:"pending"`
	Current   bool      `json:"current"`
}

type DeviceList struct {
	PublicURL string   `json:"publicUrl"`
	Devices   []Device `json:"devices"`
}

type DeviceLink struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type DeviceResponse struct {
	List *DeviceList `json:"list,omitempty"`
	Link *DeviceLink `json:"link,omitempty"`
}

// Devices routes once. A paired node can manage local browser sessions, but
// the responder never forwards a request to another peer.
func (h *Hub) Devices(ctx context.Context, nodeID string, req DeviceRequest) (DeviceResponse, error) {
	local, err := h.localNodeIDFn(ctx)
	if err != nil {
		return DeviceResponse{}, err
	}
	if nodeID == local {
		out, err := h.localDevices(ctx, req)
		if p, ok := auth.PrincipalFromContext(ctx); ok && out.List != nil {
			for i, d := range out.List.Devices {
				out.List.Devices[i].Current = d.ID == p.SessionID
			}
		}
		return out, err
	}
	var out DeviceResponse
	err = h.callRPC(ctx, nodeID, methodDevices, req, &out)
	return out, err
}

func (h *Hub) localDevices(ctx context.Context, req DeviceRequest) (DeviceResponse, error) {
	var out DeviceResponse
	if h.auth == nil {
		return out, domain.ErrForbidden
	}
	switch req.Action {
	case "list":
		sessions, err := h.auth.ListAuthSessions(ctx)
		if err != nil {
			return out, err
		}
		list := &DeviceList{PublicURL: h.publicURL, Devices: make([]Device, 0, len(sessions))}
		for _, s := range sessions {
			list.Devices = append(list.Devices, Device{ID: s.ID, Label: s.Label, CreatedAt: s.CreatedAt, Pending: s.ExchangeExpiresAt != nil})
		}
		out.List = list
	case "create":
		label := strings.TrimSpace(req.Label)
		if label == "" || utf8.RuneCountInString(label) > 100 || strings.ContainsAny(label, "\r\n\x00") {
			return out, domain.ErrBadRequest
		}
		u, err := url.Parse(h.publicURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return out, domain.ErrConflict
		}
		s, code, err := h.auth.CreateAuthLink(ctx, label, auth.DefaultAuthLinkTTL)
		if err != nil {
			return out, err
		}
		u.Path = "/"
		u.Fragment = "/auth/redeem?" + url.Values{"id": {s.ID}, "code": {code}}.Encode()
		out.Link = &DeviceLink{ID: s.ID, URL: u.String(), ExpiresAt: *s.ExchangeExpiresAt}
	case "revoke":
		if strings.TrimSpace(req.ID) == "" {
			return out, domain.ErrBadRequest
		}
		return out, h.auth.RevokeAuthSession(ctx, req.ID)
	default:
		return out, domain.ErrBadRequest
	}
	return out, nil
}

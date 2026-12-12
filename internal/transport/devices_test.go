package transport_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func TestDevicePairingAcrossDirectTunnel(t *testing.T) {
	host := newTestNode(t, "home", "Home", domain.NodeRoleLocal)
	const origin = "https://home.example.test"
	server, err := transport.NewServer(transport.Config{Engine: host.engine, AuthStore: host.store, PublicURL: origin})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	home := httptest.NewServer(server)
	defer home.Close()
	_, mac, mgr := startPeerHTTPNode(t, "mac", "Work", domain.NodeRoleLocal, true)
	_, invite, err := server.Auth.CreatePeerInvite(t.Context(), "mac", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = mgr.Connect(t.Context(), home.URL, invite, "Work"); err != nil {
		t.Fatal(err)
	}

	endpoint := mac.URL + "/api/auth/devices/home"
	headers := map[string]string{"X-Zavod-Devices": "1", "Origin": mac.URL}
	label := map[string]string{"label": "phone"}
	if status, _ := httpJSON(t, "POST", endpoint, nil, label); status != 403 {
		t.Fatalf("missing header: %d", status)
	}
	if status, _ := httpJSON(t, "POST", endpoint, map[string]string{"X-Zavod-Devices": "1", "Origin": "https://other.example.test"}, label); status != 403 {
		t.Fatalf("foreign origin: %d", status)
	}
	if status, _ := httpJSON(t, "POST", mac.URL+"/api/auth/devices/mac", headers, label); status != 409 {
		t.Fatalf("unconfigured HTTPS: %d", status)
	}
	if status, _ := httpJSON(t, "POST", endpoint, headers, map[string]string{"label": "phone", "url": "https://other.example.test"}); status != 400 {
		t.Fatalf("client-supplied url: %d", status)
	}
	status, raw := httpJSON(t, "POST", endpoint, headers, label)
	var link peer.DeviceLink
	if status != 201 || json.Unmarshal(raw, &link) != nil || link.ID == "" || time.Until(link.ExpiresAt) <= 0 || time.Until(link.ExpiresAt) > 5*time.Minute {
		t.Fatalf("create failed: %d", status)
	}
	fragment, ok := strings.CutPrefix(link.URL, origin+"/#/auth/redeem?")
	q, err := url.ParseQuery(fragment)
	if !ok || err != nil || q.Get("id") != link.ID || q.Get("code") == "" {
		t.Fatal("invalid QR link")
	}
	checkList := func(pending bool) {
		t.Helper()
		status, raw := httpJSON(t, "GET", endpoint, headers, nil)
		var list peer.DeviceList
		if status != 200 || json.Unmarshal(raw, &list) != nil || list.PublicURL != origin || len(list.Devices) != 1 || list.Devices[0].ID != link.ID || list.Devices[0].Pending != pending || bytes.Contains(raw, []byte(q.Get("code"))) || bytes.Contains(raw, []byte("tokenHash")) {
			t.Fatalf("unexpected device list, status %d", status)
		}
	}
	checkList(true)
	exchange := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", origin+"/api/auth/exchange", strings.NewReader(`{"id":"`+link.ID+`","code":"`+q.Get("code")+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}
	result := exchange().Result()
	defer func() { _ = result.Body.Close() }()
	if result.StatusCode != 200 || len(result.Cookies()) != 1 || !result.Cookies()[0].Secure || !result.Cookies()[0].HttpOnly || exchange().Code != 401 {
		t.Fatal("one-time exchange failed")
	}
	checkList(false)
	phone := func(cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", origin+"/api/auth/devices/home", nil)
		req.Header.Set("X-Zavod-Devices", "1")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}
	if phone(nil).Code != 401 {
		t.Fatal("anonymous access")
	}
	if rec := phone(result.Cookies()[0]); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"current":true`) {
		t.Fatal("missing current device")
	}
	for range 2 {
		if status, _ := httpJSON(t, "DELETE", endpoint+"/"+link.ID, headers, nil); status != 204 {
			t.Fatalf("revoke: %d", status)
		}
	}
	if phone(result.Cookies()[0]).Code != 401 {
		t.Fatal("revoked browser still has access")
	}
}

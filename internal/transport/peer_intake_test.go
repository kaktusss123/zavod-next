package transport_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peertls"
)

func TestPeerIntakeInvitationAndBinding(t *testing.T) {
	_, hub, _ := startPeerHTTPNode(t, "peer-order-hub", "Hub", domain.NodeRoleHub, true)
	_, owner, manager := startPeerHTTPNode(t, "peer-order-owner", "Owner", domain.NodeRoleLocal, true)

	create := map[string]any{"operation": "create_peer_invite", "body": map[string]any{"name": "Test invitation"}}
	inviteAddress := peerCommandAddress(t, hub.URL)
	invite := readIntakeResponse(t, inviteAddress, create)
	if invite.PeerInvite == nil || invite.ResultId == nil || invite.PeerInvite.Id != *invite.ResultId {
		t.Fatalf("initial response did not issue an invitation: state=%s", invite.State)
	}
	for _, replay := range []api.CommandIntakeReceipt{
		readIntakeResponse(t, inviteAddress, create),
		readIntakeResponse(t, inviteAddress, nil),
	} {
		if !replay.Replayed || replay.PeerInvite != nil || replay.ResultId == nil || *replay.ResultId != *invite.ResultId {
			t.Fatalf("unexpected invitation replay: state=%s secret present=%v", replay.State, replay.PeerInvite != nil)
		}
	}

	revoke := map[string]any{"operation": "revoke_peer_invite", "body": map[string]any{"inviteId": *invite.ResultId}}
	revokeAddress := peerCommandAddress(t, hub.URL)
	readIntakeResponse(t, revokeAddress, revoke)
	if replay := readIntakeResponse(t, revokeAddress, revoke); !replay.Replayed {
		t.Fatalf("invitation revoke was repeated: state=%s", replay.State)
	}
	if status, _ := httpJSON(t, http.MethodPost, hub.URL+"/api/peer/join", nil, auth.PeerJoinRequest{
		Token: invite.PeerInvite.Token, NodeID: "peer-order-owner",
	}); status != http.StatusUnauthorized {
		t.Fatalf("revoked invite redeemed with status %d", status)
	}

	connect := func() api.CommandIntakeReceipt {
		t.Helper()
		access := readIntakeResponse(t, peerCommandAddress(t, hub.URL), create)
		addr := peerCommandAddress(t, owner.URL)
		body := map[string]any{"operation": "connect_peer", "body": map[string]any{
			"hubUrl": hub.URL, "token": access.PeerInvite.Token,
		}}
		result := waitPeerIntake(t, addr, body, "applied")
		if replay := readIntakeResponse(t, addr, body); !replay.Replayed || *replay.ResultId != *result.ResultId {
			t.Fatalf("peer connection did not replay: state=%s", replay.State)
		}
		return result
	}

	original := connect()
	inbound := func() string {
		t.Helper()
		status, raw := httpJSON(t, http.MethodGet, hub.URL+"/api/peers", nil, nil)
		var result struct{ Inbound []struct{ BindingID string } }
		if status != http.StatusOK || json.Unmarshal(raw, &result) != nil || len(result.Inbound) != 1 || result.Inbound[0].BindingID == "" {
			t.Fatalf("expected one active inbound binding: %d %s", status, raw)
		}
		return result.Inbound[0].BindingID
	}
	binding := inbound()
	oldDisconnect := map[string]any{"operation": "disconnect_peer", "body": map[string]any{
		"peerId": "peer-order-owner", "bindingId": binding, "direction": "inbound",
	}}
	inboundAddress := peerCommandAddress(t, hub.URL)
	readIntakeResponse(t, inboundAddress, oldDisconnect)

	replacement := connect()
	replacementBinding := inbound()
	if replacementBinding == binding || *replacement.ResultId == *original.ResultId {
		t.Fatal("replacement reused the retired binding identity")
	}
	if replay := readIntakeResponse(t, inboundAddress, oldDisconnect); !replay.Replayed {
		t.Fatalf("old inbound disconnect was repeated: state=%s", replay.State)
	}
	if current := inbound(); current != replacementBinding {
		t.Fatal("old inbound disconnect affected a replacement")
	}
	current := manager.List()
	if len(current) != 1 || current[0].ID != *replacement.ResultId {
		t.Fatalf("unexpected outbound bindings: %d", len(current))
	}
	outboundAddress := peerCommandAddress(t, owner.URL)
	outbound := map[string]any{"operation": "disconnect_peer", "body": map[string]any{
		"peerId": current[0].ID, "bindingId": current[0].BindingID, "direction": "outbound",
	}}
	waitPeerIntake(t, outboundAddress, outbound, "applied")
	if len(manager.List()) != 0 {
		t.Fatal("outbound disconnect left its binding active")
	}
	// Local disconnect does not revoke the separately managed remote grant.
	currentInbound := map[string]any{"operation": "disconnect_peer", "body": map[string]any{
		"peerId": "peer-order-owner", "bindingId": replacementBinding, "direction": "inbound",
	}}
	readIntakeResponse(t, peerCommandAddress(t, hub.URL), currentInbound)
	latest := connect()
	if replay := readIntakeResponse(t, outboundAddress, outbound); !replay.Replayed {
		t.Fatalf("old outbound disconnect was repeated: state=%s", replay.State)
	}
	if live := manager.List(); len(live) != 1 || live[0].ID != *latest.ResultId {
		t.Fatal("old outbound disconnect affected a replacement")
	}
}

func TestPeerIntakeLostJoinResponseIsUncertain(t *testing.T) {
	_, hub, _ := startPeerHTTPNode(t, "join-loss-hub", "Hub", domain.NodeRoleHub, true)
	_, owner, manager := startPeerHTTPNode(t, "join-loss-owner", "Owner", domain.NodeRoleLocal, true)
	issued := readIntakeResponse(t, peerCommandAddress(t, hub.URL), map[string]any{
		"operation": "create_peer_invite", "body": map[string]any{"name": "Lost join"},
	})
	remote, err := url.Parse(hub.URL)
	if err != nil {
		t.Fatal(err)
	}
	committed := make(chan struct{}, 2)
	proxy := httputil.NewSingleHostReverseProxy(remote)
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.URL.Path == "/api/peer/join" && response.StatusCode == http.StatusCreated {
			committed <- struct{}{}
			return errors.New("drop the committed join response")
		}
		return nil
	}
	loss := httptest.NewServer(proxy)
	defer loss.Close()
	address := peerCommandAddress(t, owner.URL)
	command := map[string]any{"operation": "connect_peer", "body": map[string]any{
		"hubUrl": loss.URL, "token": issued.PeerInvite.Token,
	}}
	receipt := waitPeerIntake(t, address, command, "uncertain")
	if receipt.Reason == nil || *receipt.Reason != "remote_connection_may_exist" {
		t.Fatalf("lost join lacked an uncertainty reason: %+v", receipt)
	}
	if repeat := readIntakeResponse(t, address, command); !repeat.Replayed || repeat.State != "uncertain" {
		t.Fatalf("ambiguous join was retried: %+v", repeat)
	}
	if len(committed) != 1 || len(manager.List()) != 0 {
		t.Fatalf("expected exactly one remote join and no local binding: %d, %d", len(committed), len(manager.List()))
	}
	if status, _ := httpJSON(t, http.MethodPost, hub.URL+"/api/peer/join", nil, auth.PeerJoinRequest{
		Token: issued.PeerInvite.Token, NodeID: "join-loss-owner",
	}); status != http.StatusUnauthorized {
		t.Fatalf("lost join did not consume the remote invitation: %d", status)
	}
}

func peerCommandAddress(t *testing.T, serverURL string) string {
	t.Helper()
	status, raw := httpJSON(t, http.MethodGet, serverURL+"/api/nodes", nil, nil)
	var nodes api.ListNodesResponse
	if status != http.StatusOK || json.Unmarshal(raw, &nodes) != nil {
		t.Fatalf("read nodes: %d %s", status, raw)
	}
	for _, node := range nodes.Nodes {
		if node.NodeId == nodes.LocalNodeId && node.NodeEpoch != nil {
			return serverURL + "/api/nodes/" + node.NodeId + "/commands/" + *node.NodeEpoch + "/" + uuid.NewString()
		}
	}
	t.Fatal("could not resolve the local owner generation")
	return ""
}

func waitPeerIntake(t *testing.T, address string, command any, state api.CommandIntakeReceiptState) api.CommandIntakeReceipt {
	t.Helper()
	receipt := readIntakeResponse(t, address, command)
	for deadline := time.Now().Add(3 * time.Second); receipt.State == "accepted" && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		receipt = readIntakeResponse(t, address, nil)
	}
	if receipt.State != state {
		t.Fatalf("peer command state: got %+v, want %s", receipt, state)
	}
	return receipt
}

func TestDirectPeerPairing(t *testing.T) {
	hub, local, _ := startPeerHTTPNode(t, "direct-hub", "Hub", domain.NodeRoleHub, false)
	_, owner, mgr := startPeerHTTPNode(t, "direct-client", "Client", domain.NodeRoleLocal, true)
	dir := t.TempDir()
	config, pin, err := peertls.Server(dir)
	if err != nil {
		t.Fatal(err)
	}
	direct := httptest.NewUnstartedServer(hub.PeerOnly)
	direct.TLS = config
	direct.StartTLS()
	defer direct.Close()
	issued := readIntakeResponse(t, peerCommandAddress(t, local.URL), map[string]any{
		"operation": "create_peer_invite", "body": map[string]any{"name": "Direct"},
	})
	connect := func(key string, want api.CommandIntakeReceiptState) api.CommandIntakeReceipt {
		t.Helper()
		return waitPeerIntake(t, peerCommandAddress(t, owner.URL), map[string]any{
			"operation": "connect_peer", "body": map[string]any{"hubUrl": direct.URL, "pin": key, "token": issued.PeerInvite.Token},
		}, want)
	}
	// The synchronous endpoint must also report an invalid destination as a
	// client error without consuming the one-time invitation.
	for _, destination := range []struct{ url, pin string }{
		{direct.URL, strings.Repeat("0", 64)},
		{"https://127.0.0.1:0", ""},
	} {
		body := map[string]any{"hubUrl": destination.url, "token": issued.PeerInvite.Token}
		if destination.pin != "" {
			body["pin"] = destination.pin
		}
		status, _ := httpJSON(t, http.MethodPost, owner.URL+"/api/peers/connect", nil, body)
		if status != http.StatusBadRequest {
			t.Errorf("synchronous connection to %s returned %d, want 400", destination.url, status)
		}
	}
	failed := connect(strings.Repeat("0", 64), "failed")
	if failed.Reason == nil || *failed.Reason != "peer_key_mismatch" {
		t.Fatalf("wrong reason: %v", failed.Reason)
	}
	connect(pin, "applied")
	if list := mgr.List(); len(list) != 1 || !list[0].Online {
		t.Fatalf("direct peer not connected: %+v", list)
	}
	_, same, err := peertls.Server(dir)
	if err != nil || same != pin {
		t.Fatalf("server key changed: %v", err)
	}
	client, err := peertls.Client(t.TempDir(), direct.URL, pin)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/api/peers", "/api/auth/status"} {
		resp, err := client.Get(direct.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("direct %s: %d", path, resp.StatusCode)
		}
	}
	peers, err := hub.Auth.ListPeers(t.Context())
	if err != nil || len(peers) != 1 {
		t.Fatalf("peers: %v", err)
	}
	readIntakeResponse(t, peerCommandAddress(t, local.URL), map[string]any{
		"operation": "disconnect_peer", "body": map[string]any{"peerId": "direct-client", "direction": "inbound", "bindingId": domain.PeerBindingID(peers[0].CredentialHash)},
	})
	if len(hub.PeerHub.OnlineNodeIDs()) != 0 {
		t.Fatal("direct peer still online after revoke")
	}
}

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type stubHTTPUpdater struct {
	getStatus        domain.NodeUpdateStatus
	checkStatus      domain.NodeUpdateStatus
	setChannelStatus domain.NodeUpdateStatus
	applyStatus      domain.NodeUpdateStatus
	applyErr         error
	lastChannel      domain.UpdateChannel
	lastApplyOpts    domain.ApplyUpdateOptions
}

func (u *stubHTTPUpdater) GetUpdateStatus(context.Context) (domain.NodeUpdateStatus, error) {
	return u.getStatus, nil
}
func (u *stubHTTPUpdater) CheckForUpdates(context.Context) (domain.NodeUpdateStatus, error) {
	return u.checkStatus, nil
}
func (u *stubHTTPUpdater) SetUpdateChannel(_ context.Context, ch domain.UpdateChannel) (domain.NodeUpdateStatus, error) {
	u.lastChannel = ch
	return u.setChannelStatus, nil
}
func (u *stubHTTPUpdater) ApplyUpdate(_ context.Context, opts domain.ApplyUpdateOptions) (domain.NodeUpdateStatus, error) {
	u.lastApplyOpts = opts
	return u.applyStatus, u.applyErr
}
func (u *stubHTTPUpdater) SubscribeUpdates(context.Context) (domain.UpdateSubscription, error) {
	return nil, domain.ErrUnsupportedCapability
}

type stubUpdatePeerRouter struct {
	PeerRouter
	nodes            []domain.NodeInfo
	getStatus        domain.NodeUpdateStatus
	checkStatus      domain.NodeUpdateStatus
	setChannelStatus domain.NodeUpdateStatus
	applyStatus      domain.NodeUpdateStatus
	getErr           error
	applyErr         error
	lastChannel      domain.UpdateChannel
	lastApplyOpts    domain.ApplyUpdateOptions
}

func (p *stubUpdatePeerRouter) ListPeerCatalogs(context.Context) ([]domain.NodeInfo, error) {
	return p.nodes, nil
}
func (p *stubUpdatePeerRouter) GetUpdateStatus(_ context.Context, nodeID string) (domain.NodeUpdateStatus, error) {
	if nodeID == "offline-node" {
		return domain.NodeUpdateStatus{}, domain.ErrNodeOffline
	}
	return p.getStatus, p.getErr
}
func (p *stubUpdatePeerRouter) CheckForUpdates(context.Context, string) (domain.NodeUpdateStatus, error) {
	return p.checkStatus, nil
}
func (p *stubUpdatePeerRouter) SetUpdateChannel(_ context.Context, _ string, ch domain.UpdateChannel) (domain.NodeUpdateStatus, error) {
	p.lastChannel = ch
	return p.setChannelStatus, nil
}
func (p *stubUpdatePeerRouter) ApplyUpdate(_ context.Context, _ string, opts domain.ApplyUpdateOptions) (domain.NodeUpdateStatus, error) {
	p.lastApplyOpts = opts
	return p.applyStatus, p.applyErr
}

func TestHTTPNodeUpdateEndpointsLocalAndRemote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := store.OpenSeeded(ctx, filepath.Join(t.TempDir(), "http-updates.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	localUpd := &stubHTTPUpdater{
		getStatus: domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelEdge,
			State:         domain.UpdateStateIdle,
			CanSelfUpdate: true,
			Current:       domain.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", OS: "linux", Arch: "amd64"},
		},
		checkStatus: domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelEdge,
			State:         domain.UpdateStateAvailable,
			CanSelfUpdate: true,
			Current:       domain.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", OS: "linux", Arch: "amd64"},
			Available:     &domain.UpdateRelease{Tag: "edge", Version: "edge", Commit: "2222222222222222222222222222222222222222"},
		},
		setChannelStatus: domain.NodeUpdateStatus{
			Channel:          domain.UpdateChannelStable,
			State:            domain.UpdateStateIdle,
			CanSelfUpdate:    true,
			NoStableReleases: true,
			Current:          domain.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", OS: "linux", Arch: "amd64"},
		},
		applyStatus: domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelEdge,
			State:         domain.UpdateStateDownloading,
			CanSelfUpdate: true,
			Current:       domain.UpdateBuildInfo{Version: "edge", Commit: "1111111111111111111111111111111111111111", OS: "linux", Arch: "amd64"},
		},
	}

	eng, err := engine.New(engine.Config{
		Store:    st,
		NodeName: "local-hub",
		Updater:  localUpd,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })

	peers := &stubUpdatePeerRouter{
		nodes: []domain.NodeInfo{
			{NodeID: "remote-mac", Name: "Remote Mac", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, SupportsUpdates: true},
		},
		getStatus: domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelStable,
			State:         domain.UpdateStateAvailable,
			CanSelfUpdate: true,
			Current:       domain.UpdateBuildInfo{Version: "v1.0.0", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", OS: "darwin", Arch: "arm64"},
			Available:     &domain.UpdateRelease{Tag: "v1.1.0", Version: "v1.1.0", Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		},
		checkStatus: domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelStable,
			State:         domain.UpdateStateAvailable,
			CanSelfUpdate: true,
			Current:       domain.UpdateBuildInfo{Version: "v1.0.0", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", OS: "darwin", Arch: "arm64"},
		},
		setChannelStatus: domain.NodeUpdateStatus{
			Channel:       domain.UpdateChannelEdge,
			State:         domain.UpdateStateAvailable,
			CanSelfUpdate: true,
			Current:       domain.UpdateBuildInfo{Version: "v1.0.0", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", OS: "darwin", Arch: "arm64"},
		},
		applyErr: domain.ErrConflict,
	}

	srv, err := NewServer(ServerConfig{Engine: eng, Peers: peers})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	MountOpenAPI(router, srv)

	doReq := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, nil)
		router.ServeHTTP(rec, req)
		return rec
	}

	// /api/nodes advertises supportsUpdates on local and remote nodes.
	nodesRec := doReq(http.MethodGet, "/api/nodes")
	if nodesRec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes status=%d body=%s", nodesRec.Code, nodesRec.Body.String())
	}
	var nodesResp api.ListNodesResponse
	if err := json.Unmarshal(nodesRec.Body.Bytes(), &nodesResp); err != nil {
		t.Fatal(err)
	}
	if len(nodesResp.Nodes) != 2 || nodesResp.Nodes[0].SupportsUpdates == nil || !*nodesResp.Nodes[0].SupportsUpdates {
		t.Fatalf("nodes = %+v, want supportsUpdates=true", nodesResp.Nodes)
	}

	// Local GET / POST check / POST apply.
	for _, tc := range []struct {
		method string
		path   string
		want   api.UpdateState
	}{
		{http.MethodGet, "/api/nodes/local/update", api.UpdateStateIdle},
		{http.MethodPost, "/api/nodes/local/update/check", api.UpdateStateAvailable},
		{http.MethodPost, "/api/nodes/local/update/apply", api.UpdateStateDownloading},
	} {
		rec := doReq(tc.method, tc.path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s status=%d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		var out api.NodeUpdateStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.State != tc.want {
			t.Fatalf("%s %s state=%q, want %q", tc.method, tc.path, out.State, tc.want)
		}
	}

	// Remote GET returns peer status; remote conflict maps to 409; offline peer maps to 503.
	remRec := doReq(http.MethodGet, "/api/nodes/remote-mac/update")
	if remRec.Code != http.StatusOK {
		t.Fatalf("remote GET status=%d body=%s", remRec.Code, remRec.Body.String())
	}
	var remStatus api.NodeUpdateStatus
	if err := json.Unmarshal(remRec.Body.Bytes(), &remStatus); err != nil {
		t.Fatal(err)
	}
	if remStatus.Channel != api.UpdateChannelStable || remStatus.Available == nil || remStatus.Available.Tag != "v1.1.0" {
		t.Fatalf("remote status = %+v", remStatus)
	}

	conflictRec := doReq(http.MethodPost, "/api/nodes/remote-mac/update/apply")
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("remote apply conflict status=%d, want 409", conflictRec.Code)
	}

	offlineRec := doReq(http.MethodGet, "/api/nodes/offline-node/update")
	if offlineRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline GET status=%d, want 503", offlineRec.Code)
	}

	// Local & remote PUT /update/channel + POST /update/apply with allowDowngrade.
	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	chLocal := doJSON(http.MethodPut, "/api/nodes/local/update/channel", `{"channel":"stable"}`)
	if chLocal.Code != http.StatusOK || localUpd.lastChannel != domain.UpdateChannelStable {
		t.Fatalf("local PUT channel status=%d lastChannel=%q body=%s", chLocal.Code, localUpd.lastChannel, chLocal.Body.String())
	}
	var chLocalResp api.NodeUpdateStatus
	if err := json.Unmarshal(chLocal.Body.Bytes(), &chLocalResp); err != nil || chLocalResp.NoStableReleases == nil || !*chLocalResp.NoStableReleases {
		t.Fatalf("local channel response = (%+v, %v), want noStableReleases=true", chLocalResp, err)
	}

	chRem := doJSON(http.MethodPut, "/api/nodes/remote-mac/update/channel", `{"channel":"edge"}`)
	if chRem.Code != http.StatusOK || peers.lastChannel != domain.UpdateChannelEdge {
		t.Fatalf("remote PUT channel status=%d lastChannel=%q body=%s", chRem.Code, peers.lastChannel, chRem.Body.String())
	}

	applyDown := doJSON(http.MethodPost, "/api/nodes/local/update/apply", `{"allowDowngrade":true}`)
	if applyDown.Code != http.StatusOK || !localUpd.lastApplyOpts.AllowDowngrade {
		t.Fatalf("local POST apply allowDowngrade status=%d opts=%+v", applyDown.Code, localUpd.lastApplyOpts)
	}
}

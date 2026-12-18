package ws_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/transport/ws"
)

type wsMockCloneSub struct {
	initial []domain.ProjectCloneJob
	ch      chan []domain.ProjectCloneJob
	once    sync.Once
}

func (s *wsMockCloneSub) Initial() []domain.ProjectCloneJob       { return s.initial }
func (s *wsMockCloneSub) Events() <-chan []domain.ProjectCloneJob { return s.ch }
func (s *wsMockCloneSub) Close()                                  { s.once.Do(func() { close(s.ch) }) }

type wsMockCloneEngine struct {
	domain.EngineService
	nodeID string
	sub    *wsMockCloneSub
}

func (e *wsMockCloneEngine) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return domain.NodeMeta{NodeID: e.nodeID, NodeEpoch: "local-ep"}, nil
}

func (e *wsMockCloneEngine) SubscribeShell(context.Context) (domain.ShellSubscription, error) {
	return &wsMockShellSub{
		snap: domain.ShellSnapshot{NodeID: e.nodeID, NodeEpoch: "local-ep", Seq: 1, Items: []domain.SessionSummary{}},
		ch:   make(chan domain.ShellDelta),
	}, nil
}

func (e *wsMockCloneEngine) StartProjectClone(context.Context, domain.CloneProjectRequest) (domain.ProjectCloneJob, error) {
	return domain.ProjectCloneJob{}, nil
}

func (e *wsMockCloneEngine) ListProjectClones(context.Context) ([]domain.ProjectCloneJob, error) {
	return e.sub.initial, nil
}

func (e *wsMockCloneEngine) CancelProjectClone(context.Context, string) (domain.ProjectCloneJob, error) {
	return domain.ProjectCloneJob{}, nil
}

func (e *wsMockCloneEngine) SubscribeProjectClones(context.Context) (domain.ProjectCloneSubscription, error) {
	return e.sub, nil
}

type mockPeerCloneRouter struct {
	*mockPeerRouter
	peerJobs map[string][]domain.ProjectCloneJob
	onList   func(ctx context.Context, nodeID string) ([]domain.ProjectCloneJob, error)
}

func (m *mockPeerCloneRouter) ListProjectClones(ctx context.Context, nodeID string) ([]domain.ProjectCloneJob, error) {
	if m.onList != nil {
		return m.onList(ctx, nodeID)
	}
	if jobs, ok := m.peerJobs[nodeID]; ok {
		return jobs, nil
	}
	return nil, domain.ErrUnsupportedCapability
}

func TestWSNodeProjectClonesFramesLocalAndPeers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	now := time.Now().UTC()
	pct := 42
	localSub := &wsMockCloneSub{
		initial: []domain.ProjectCloneJob{},
		ch:      make(chan []domain.ProjectCloneJob, 4),
	}
	eng := &wsMockCloneEngine{nodeID: "hub-local", sub: localSub}

	basePeers := &mockPeerRouter{
		nodes: []domain.NodeInfo{
			{NodeID: "peer-new", Name: "Peer New", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "p1", SupportsProjectCloneJobs: true},
			{NodeID: "peer-old", Name: "Peer Old", Role: domain.NodeRoleNode, State: domain.NodeStateOnline, NodeEpoch: "p2", SupportsProjectCloneJobs: false},
		},
		onFetch: func(_ context.Context, nodeID string, _ func(peer.HubEvent)) (domain.ShellSnapshot, error) {
			return domain.ShellSnapshot{NodeID: nodeID, NodeEpoch: "p1", Seq: 1, Items: []domain.SessionSummary{}}, nil
		},
	}
	peers := &mockPeerCloneRouter{
		mockPeerRouter: basePeers,
		peerJobs: map[string][]domain.ProjectCloneJob{
			"peer-new": {
				{
					ID:             "peer-job-1",
					URL:            "git@github.com:stablyai/orca.git",
					Destination:    "/srv/workspace/repos/orca",
					FolderName:     "orca",
					State:          domain.ProjectCloneStateRunning,
					Progress:       &domain.ProjectCloneProgress{Phase: domain.ProjectClonePhaseReceiving, Percent: &pct},
					StartedAt:      now,
					UpdatedAt:      now,
					LastActivityAt: now,
				},
			},
		},
	}

	h := ws.NewHandler(ws.Config{Engine: eng, Peers: peers})
	defer func() { _ = h.Close() }()
	srv := httptest.NewServer(h)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	subReq, _ := json.Marshal(api.SubscribeShellFrame{
		Type:    api.SubscribeShellFrameTypeSubscribeShell,
		Cursors: map[string]api.NodeCursor{},
	})
	if err := conn.Write(ctx, websocket.MessageText, subReq); err != nil {
		t.Fatalf("write subscribe.shell: %v", err)
	}

	gotFrames := make(chan api.NodeProjectClonesFrame, 16)
	go func() {
		for {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				return
			}
			var frame api.WSServerFrame
			if json.Unmarshal(raw, &frame) != nil {
				continue
			}
			if disc, _ := frame.Discriminator(); disc == string(api.NodeProjectClonesFrameTypeNodeProjectClones) {
				if nf, err := frame.AsNodeProjectClonesFrame(); err == nil {
					gotFrames <- nf
				}
			}
		}
	}()

	seen := map[string][]api.ProjectCloneJob{}
	waitFor := func(nodeID string, pred func([]api.ProjectCloneJob) bool) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			if jobs, ok := seen[nodeID]; ok && pred(jobs) {
				return
			}
			select {
			case nf := <-gotFrames:
				seen[nf.NodeId] = nf.Jobs
			case <-deadline:
				t.Fatalf("timed out waiting for node.project_clones node=%s (seen=%+v)", nodeID, seen)
			}
		}
	}

	// 1. Initial local empty + initial peer-new active clone arrive after subscribe.shell.
	waitFor("hub-local", func(jobs []api.ProjectCloneJob) bool { return len(jobs) == 0 })
	waitFor("peer-new", func(jobs []api.ProjectCloneJob) bool {
		return len(jobs) == 1 && jobs[0].Id == "peer-job-1" && jobs[0].Progress != nil && jobs[0].Progress.Percent != nil && *jobs[0].Progress.Percent == 42
	})

	// 2. Local live push delivers updated jobs.
	localSub.ch <- []domain.ProjectCloneJob{
		{
			ID:             "local-job-1",
			URL:            "https://github.com/org/demo.git",
			Destination:    "/repos/demo",
			FolderName:     "demo",
			State:          domain.ProjectCloneStateRunning,
			Progress:       &domain.ProjectCloneProgress{Phase: domain.ProjectClonePhaseConnecting},
			StartedAt:      now,
			UpdatedAt:      now,
			LastActivityAt: now,
		},
	}
	waitFor("hub-local", func(jobs []api.ProjectCloneJob) bool {
		return len(jobs) == 1 && jobs[0].Id == "local-job-1"
	})

	// 3. Peer live HubEventNodeProjectClones pushes completion.
	peers.emit(peer.HubEvent{
		Type:          peer.HubEventNodeProjectClones,
		NodeID:        "peer-new",
		ProjectClones: []domain.ProjectCloneJob{},
	})
	waitFor("peer-new", func(jobs []api.ProjectCloneJob) bool { return len(jobs) == 0 })

	if _, gotOld := seen["peer-old"]; gotOld {
		t.Fatalf("legacy peer-old without SupportsProjectCloneJobs must not emit node.project_clones")
	}
}

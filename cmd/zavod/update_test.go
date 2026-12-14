package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestServeExposesNodeUpdateEndpointAndSupportsUpdates(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	dataDir := t.TempDir()
	ready := make(chan string, 1)
	done := make(chan error, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		done <- serve(ctx, serveOptions{
			listen:     "127.0.0.1:0",
			dataDir:    dataDir,
			name:       "cli-update-node",
			role:       domain.NodeRoleLocal,
			codexBin:   "codex",
			agyBin:     "agy",
			piBin:      "pi",
			updateRepo: "example/zavod-next",
		}, &stdout, &stderr, func(addr string) {
			ready <- addr
		})
	}()

	var addr string
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("serve exited before ready: %v (stderr=%s)", err, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for serve ready")
	}

	resp, err := http.Get("http://" + addr + "/api/nodes/local/update")
	if err != nil {
		t.Fatalf("GET /api/nodes/local/update: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/nodes/local/update status = %d", resp.StatusCode)
	}
	var status api.NodeUpdateStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode update status: %v", err)
	}
	if status.Channel != api.UpdateChannelDev || status.CanSelfUpdate || status.DisabledReason == nil || *status.DisabledReason != "dev_build" {
		t.Fatalf("unexpected dev build update status: %+v", status)
	}

	nodesResp, err := http.Get("http://" + addr + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer func() { _ = nodesResp.Body.Close() }()
	var nodes api.ListNodesResponse
	if err := json.NewDecoder(nodesResp.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode /api/nodes: %v", err)
	}
	if len(nodes.Nodes) != 1 || nodes.Nodes[0].SupportsUpdates == nil || !*nodes.Nodes[0].SupportsUpdates {
		t.Fatalf("/api/nodes = %+v, want SupportsUpdates=true", nodes.Nodes)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve shutdown error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for serve shutdown")
	}
}

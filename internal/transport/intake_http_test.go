package transport_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
)

func TestCommandIntakeReceiptsOnOwnerAndThroughHub(t *testing.T) {
	hub := newWorkspaceTestNode(t, "intake-hub", "Hub", domain.NodeRoleHub)
	owner := newWorkspaceTestNode(t, "intake-owner", "Owner", domain.NodeRoleNode)
	service, err := transport.NewServer(transport.Config{Engine: hub.engine, AuthStore: hub.store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	server := httptest.NewServer(service)
	t.Cleanup(server.Close)
	client, err := peer.NewClient(peer.ClientConfig{
		HubURL: server.URL, Credential: pairNodeViaHTTP(t, server.URL, owner.nodeID, "Owner"), Engine: owner.engine,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(ctx) }()
	defer func() { cancel(); <-done }()
	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	waitHubPeerOnline(t, service.PeerHub, owner.nodeID)

	for _, node := range []*testNode{hub, owner} {
		t.Run(node.nodeID, func(t *testing.T) {
			meta, err := node.store.NodeMeta(ctx)
			if err != nil {
				t.Fatal(err)
			}
			root := server.URL + "/api/nodes/" + meta.NodeID + "/commands/"
			key := uuid.NewString()
			address := root + meta.NodeEpoch + "/" + key
			if status, hdr, _ := httpGetWithHeaders(t, address); status != http.StatusNotFound || hdr.Get("Cache-Control") != "no-store" {
				t.Fatalf("missing command: %d, %v", status, hdr)
			}
			if status, hdr, _ := httpGetWithHeaders(t, root+"old-epoch/"+key); status != http.StatusConflict || hdr.Get("Cache-Control") != "no-store" {
				t.Fatalf("stale generation: %d, %v", status, hdr)
			}
			create := map[string]any{"operation": "create_session", "body": map[string]any{"harness": "codex", "title": "Original"}}
			result := readIntakeResponse(t, address, create)
			if result.SessionId == nil || result.ResultId == nil || *result.SessionId != *result.ResultId || result.Replayed || result.State != "applied" {
				t.Fatalf("creation receipt: %+v", result)
			}
			sessionID := *result.SessionId
			replay := readIntakeResponse(t, address, create)
			if !replay.Replayed || replay.SessionId == nil || *replay.SessionId != sessionID {
				t.Fatalf("creation replay: %+v", replay)
			}
			changed := map[string]any{"operation": "patch_session", "sessionId": sessionID, "body": map[string]any{"title": "Changed"}}
			if status, raw := httpJSON(t, http.MethodPost, address, nil, changed); status != http.StatusConflict {
				t.Fatalf("changed operation reused a key: %d %s", status, raw)
			}
			legacy := server.URL + "/api/nodes/" + meta.NodeID + "/sessions"
			if status, raw := httpJSON(t, http.MethodPost, legacy, map[string]string{"Idempotency-Key": key}, create["body"]); status != http.StatusConflict {
				t.Fatalf("legacy write reused a new key: %d %s", status, raw)
			}
			patchAddress := root + meta.NodeEpoch + "/" + uuid.NewString()
			if success := readIntakeResponse(t, patchAddress, changed); success.State != "applied" || success.Seq == nil || *success.Seq <= *result.Seq {
				t.Fatalf("patch receipt: %+v", success)
			}
			// The decoder and the command fingerprint must use the same interpretation.
			mixedCaseAddress := root + meta.NodeEpoch + "/" + uuid.NewString()
			mixedCase := json.RawMessage(`{"operation":"patch_session","sessionId":"` + sessionID + `","body":{"title":"canonical","Title":"alias"}}`)
			first := readIntakeResponse(t, mixedCaseAddress, mixedCase)
			permuted := json.RawMessage(`{"body":{"Title":"alias","title":"canonical"},"sessionId":"` + sessionID + `","operation":"patch_session"}`)
			second := readIntakeResponse(t, mixedCaseAddress, permuted)
			session, err := node.store.GetSession(ctx, sessionID)
			if err != nil || session.Title != "canonical" || !second.Replayed || *second.Seq != *first.Seq {
				t.Fatalf("command interpretation changed with key order: session=%+v receipt=%+v err=%v", session, second, err)
			}
			sendAddress := root + meta.NodeEpoch + "/" + uuid.NewString()
			send := map[string]any{"operation": "submit_input", "sessionId": sessionID, "body": map[string]any{"mode": "send", "text": "one input"}}
			input := readIntakeResponse(t, sendAddress, send)
			if input.DeliveryAttemptId == nil || input.Replayed {
				t.Fatalf("input acceptance: %+v", input)
			}
			deadline := time.Now().Add(time.Second)
			for input.State == "accepted" && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
				input = readIntakeResponse(t, sendAddress, nil)
			}
			if input.State != "applied" || input.DeliveryState == nil || *input.DeliveryState != "delivered" {
				t.Fatalf("input outcome: %+v", input)
			}
			if replay := readIntakeResponse(t, sendAddress, send); !replay.Replayed || *replay.DeliveryAttemptId != *input.DeliveryAttemptId {
				t.Fatalf("input replay: %+v", replay)
			}
			stopAddress := root + meta.NodeEpoch + "/" + uuid.NewString()
			stop := map[string]any{"operation": "stop_session", "sessionId": sessionID}
			stopped := readIntakeResponse(t, stopAddress, stop)
			if replay := readIntakeResponse(t, stopAddress, stop); !replay.Replayed || *replay.Seq != *stopped.Seq {
				t.Fatalf("stop replay: %+v", replay)
			}
			projectBody := map[string]any{"operation": "attach_project", "sessionId": sessionID, "body": map[string]any{"path": t.TempDir()}}
			project := readIntakeResponse(t, root+meta.NodeEpoch+"/"+uuid.NewString(), projectBody)
			if project.ResultId == nil {
				t.Fatalf("missing project binding: %+v", project)
			}
			detachAddress := root + meta.NodeEpoch + "/" + uuid.NewString()
			detach := map[string]any{"operation": "detach_project", "sessionId": sessionID, "body": map[string]any{"bindingId": *project.ResultId}}
			readIntakeResponse(t, detachAddress, detach)
			attachedAgain := readIntakeResponse(t, root+meta.NodeEpoch+"/"+uuid.NewString(), projectBody)
			if replay := readIntakeResponse(t, detachAddress, detach); !replay.Replayed || *attachedAgain.ResultId == *project.ResultId {
				t.Fatalf("detachment failed to retain its original binding: old=%+v new=%+v replay=%+v", project, attachedAgain, replay)
			}
			projects, err := node.store.ListProjects(ctx, sessionID)
			if err != nil || len(projects) != 1 || projects[0].BindingID != *attachedAgain.ResultId {
				t.Fatalf("the new binding was lost: %+v, %v", projects, err)
			}
			fileID := uuid.NewString()
			fileAddress := root + meta.NodeEpoch + "/" + uuid.NewString()
			put := fileAddress + "/uploads/" + sessionID + "/" + fileID
			if status, raw := doMultipartRequest(t, http.MethodPut, put, "notes.txt", []byte("upload content")); status != http.StatusOK {
				t.Fatalf("upload failed: %d %s", status, raw)
			}
			deadline = time.Now().Add(time.Second)
			file := readIntakeResponse(t, fileAddress, nil)
			for file.State == "accepted" && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
				file = readIntakeResponse(t, fileAddress, nil)
			}
			if file.State != "applied" || file.ResultId == nil || *file.ResultId != fileID {
				t.Fatalf("upload outcome: %+v", file)
			}
			if status, raw := doMultipartRequest(t, http.MethodPut, put, "notes.txt", []byte("modified content")); status != http.StatusConflict {
				t.Fatalf("changed upload reused its command key: %d %s", status, raw)
			}
			deleteAddress := root + meta.NodeEpoch + "/" + uuid.NewString()
			if success := readIntakeResponse(t, deleteAddress, map[string]any{"operation": "delete_session", "sessionId": sessionID}); success.TargetDeleted == nil || !*success.TargetDeleted {
				t.Fatalf("deletion receipt: %+v", success)
			}
			read := readIntakeResponse(t, address, nil)
			if !read.Replayed || read.TargetDeleted == nil || !*read.TargetDeleted || read.SessionId == nil || *read.SessionId != sessionID {
				t.Fatalf("creation receipt did not survive deletion: %+v", read)
			}
			if status, raw := httpJSON(t, http.MethodPost, legacy, map[string]string{"Idempotency-Key": key}, create["body"]); status != http.StatusConflict {
				t.Fatalf("legacy write reused a deleted new key: %d %s", status, raw)
			}
		})
	}
}

func readIntakeResponse(t *testing.T, address string, body any) api.CommandIntakeReceipt {
	t.Helper()
	var status int
	var raw []byte
	if body == nil {
		status, _, raw = httpGetWithHeaders(t, address)
	} else {
		status, raw = httpJSON(t, http.MethodPost, address, nil, body)
	}
	var result api.CommandIntakeReceipt
	if status != http.StatusOK || json.Unmarshal(raw, &result) != nil {
		t.Fatalf("receipt: %d %s", status, raw)
	}
	return result
}

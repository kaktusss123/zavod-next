package transport_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func connectedWorkspaceNodes(t *testing.T) (*httptest.Server, []*testNode) {
	t.Helper()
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
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitCtx, stopWaiting := context.WithTimeout(ctx, 5*time.Second)
	defer stopWaiting()
	if err := client.WaitConnected(waitCtx); err != nil {
		t.Fatal(err)
	}
	waitHubPeerOnline(t, service.PeerHub, owner.nodeID)
	return server, []*testNode{hub, owner}
}

func TestCommandIntakeReceiptsOnOwnerAndThroughHub(t *testing.T) {
	server, nodes := connectedWorkspaceNodes(t)
	ctx := t.Context()
	for _, node := range nodes {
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
				t.Fatalf("missing old-epoch command: %d, %v", status, hdr)
			}
			create := map[string]any{"operation": "create_session", "body": map[string]any{"harness": "codex", "title": "Original"}}
			if status, raw := httpJSON(t, http.MethodPost, root+"old-epoch/"+key, nil, create); status != http.StatusConflict {
				t.Fatalf("stale generation POST: %d %s", status, raw)
			}
			result := readIntakeResponse(t, address, create)
			if result.SessionId == nil || result.ResultId == nil || *result.SessionId != *result.ResultId || result.Replayed || result.State != "applied" {
				t.Fatalf("creation receipt: %+v", result)
			}
			sessionID := *result.SessionId
			replay := readIntakeResponse(t, address, create)
			if !replay.Replayed || replay.SessionId == nil || *replay.SessionId != sessionID {
				t.Fatalf("creation replay: %+v", replay)
			}
			for _, defaults := range []map[string]any{
				{"syncRepos": false},
				{"baseByProject": map[string]string{}},
				{"syncRepos": false, "baseByProject": map[string]string{}},
			} {
				defaults["harness"], defaults["title"] = "codex", "Original"
				again := readIntakeResponse(t, address, map[string]any{"operation": "create_session", "body": defaults})
				if !again.Replayed || again.SessionId == nil || *again.SessionId != sessionID {
					t.Fatalf("default Git options changed create identity: %+v", again)
				}
			}
			for _, options := range []map[string]any{
				{"syncRepos": true},
				{"baseByProject": map[string]string{"/repo": "refs/heads/main"}},
				{"SyncRepos": true, "syncRepos": false},
			} {
				options["harness"], options["title"] = "codex", "Original"
				other := map[string]any{"operation": "create_session", "body": options}
				if status, raw := httpJSON(t, http.MethodPost, address, nil, other); status != http.StatusConflict {
					t.Fatalf("changed or ambiguous Git options reused a key: %d %s", status, raw)
				}
			}
			// A later canonical false must not expose an earlier alias set to
			// true. Enabling sync here would require at least one project.
			aliasAddress := root + meta.NodeEpoch + "/" + uuid.NewString()
			alias := json.RawMessage(`{"operation":"create_session","body":{"harness":"codex","SyncRepos":true,"syncRepos":false}}`)
			aliased := readIntakeResponse(t, aliasAddress, alias)
			if aliased.SessionId == nil || aliased.Replayed {
				t.Fatalf("ambiguous create changed meaning: %+v", aliased)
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

func TestCommandIntakeReceiptLookupSurvivesEpochChangeOnOwnerAndHub(t *testing.T) {
	ctx := context.Background()
	openNode := func(dir, nodeID, name string, role domain.NodeRole) (*store.Store, *engine.Engine) {
		st, err := store.OpenSeeded(ctx, filepath.Join(dir, nodeID+".db"), store.WithNodeID(nodeID))
		if err != nil {
			t.Fatal(err)
		}
		eng, err := engine.New(engine.Config{
			Store: st, Workspace: workspace.New(dir), NodeName: name, NodeRole: role,
			Drivers: map[string]domain.HarnessDriver{"codex": &fakeDriver{name: "codex"}},
		})
		if err != nil {
			_ = st.Close()
			t.Fatal(err)
		}
		if err := eng.Start(ctx); err != nil {
			_ = st.Close()
			t.Fatal(err)
		}
		return st, eng
	}
	rotateEpoch := func(dir, nodeID string) string {
		rawDB, err := sql.Open("sqlite", filepath.Join(dir, nodeID+".db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rawDB.Close() }()
		nextEpoch := uuid.NewString()
		if _, err := rawDB.ExecContext(ctx, `UPDATE node_meta SET node_epoch = ? WHERE id = 1`, nextEpoch); err != nil {
			t.Fatal(err)
		}
		return nextEpoch
	}

	// 1. Local owner epoch change.
	t.Run("local_owner", func(t *testing.T) {
		dir := t.TempDir()
		st, eng := openNode(dir, "epoch-local", "Local", domain.NodeRoleHub)
		meta, err := st.NodeMeta(ctx)
		if err != nil {
			t.Fatal(err)
		}
		key := uuid.NewString()
		oldAddr := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: key}
		createRaw, _ := json.Marshal(map[string]any{"operation": "create_session", "body": map[string]any{"harness": "codex", "title": "Before Epoch"}})
		created, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{Address: oldAddr, Request: createRaw})
		if err != nil {
			t.Fatal(err)
		}
		_ = eng.Shutdown(ctx)
		_ = st.Close()

		nextEpoch := rotateEpoch(dir, "epoch-local")
		st2, eng2 := openNode(dir, "epoch-local", "Local", domain.NodeRoleHub)
		defer func() { _ = eng2.Shutdown(ctx); _ = st2.Close() }()
		service, err := transport.NewServer(transport.Config{Engine: eng2, AuthStore: st2})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		server := httptest.NewServer(service)
		t.Cleanup(server.Close)

		root := server.URL + "/api/nodes/" + meta.NodeID + "/commands/"
		url := root + meta.NodeEpoch + "/" + key
		status, hdr, raw := httpGetWithHeaders(t, url)
		var replayed api.CommandIntakeReceipt
		if status != http.StatusOK || hdr.Get("Cache-Control") != "no-store" || json.Unmarshal(raw, &replayed) != nil ||
			!replayed.Replayed || replayed.NodeEpoch != meta.NodeEpoch || replayed.SessionId == nil || *replayed.SessionId != created.SessionID {
			t.Fatalf("old-epoch GET receipt on owner: status=%d cache=%q receipt=%+v raw=%s", status, hdr.Get("Cache-Control"), replayed, raw)
		}
		create := map[string]any{"operation": "create_session", "body": map[string]any{"harness": "codex", "title": "Before Epoch"}}
		if status, raw := httpJSON(t, http.MethodPost, url, nil, create); status != http.StatusConflict {
			t.Fatalf("old-epoch POST on owner should fail with 409: %d %s", status, raw)
		}
		missingOldURL := root + meta.NodeEpoch + "/" + uuid.NewString()
		if status, hdr, _ := httpGetWithHeaders(t, missingOldURL); status != http.StatusConflict || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("missing old-epoch GET on owner should return 409: %d %v", status, hdr)
		}
		fantasyURL := root + "fantasy-epoch/" + key
		if status, hdr, _ := httpGetWithHeaders(t, fantasyURL); status != http.StatusConflict || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("fantasy-epoch GET on owner should return 409: %d %v", status, hdr)
		}
		missingCurrentURL := root + nextEpoch + "/" + key
		if status, hdr, _ := httpGetWithHeaders(t, missingCurrentURL); status != http.StatusNotFound || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("missing current-epoch GET on owner should return 404: %d %v", status, hdr)
		}
	})

	// 2. Remote owner behind Hub after epoch change.
	t.Run("through_hub", func(t *testing.T) {
		hub := newWorkspaceTestNode(t, "epoch-hub", "Hub", domain.NodeRoleHub)
		service, err := transport.NewServer(transport.Config{Engine: hub.engine, AuthStore: hub.store})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		server := httptest.NewServer(service)
		t.Cleanup(server.Close)

		ownerDir := t.TempDir()
		st, eng := openNode(ownerDir, "epoch-owner", "Owner", domain.NodeRoleNode)
		meta, err := st.NodeMeta(ctx)
		if err != nil {
			t.Fatal(err)
		}
		key := uuid.NewString()
		oldAddr := domain.IntakeAddress{NodeID: meta.NodeID, NodeEpoch: meta.NodeEpoch, CommandID: key}
		createRaw, _ := json.Marshal(map[string]any{"operation": "create_session", "body": map[string]any{"harness": "codex", "title": "Remote Before Epoch"}})
		created, err := eng.AcceptCommand(ctx, domain.IntakeSubmission{Address: oldAddr, Request: createRaw})
		if err != nil {
			t.Fatal(err)
		}
		_ = eng.Shutdown(ctx)
		_ = st.Close()

		nextEpoch := rotateEpoch(ownerDir, "epoch-owner")
		st2, eng2 := openNode(ownerDir, "epoch-owner", "Owner", domain.NodeRoleNode)
		defer func() { _ = eng2.Shutdown(ctx); _ = st2.Close() }()

		cred := pairNodeViaHTTP(t, server.URL, "epoch-owner", "Owner")
		client, err := peer.NewClient(peer.ClientConfig{HubURL: server.URL, Credential: cred, Engine: eng2})
		if err != nil {
			t.Fatal(err)
		}
		runCtx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = client.Run(runCtx) }()
		defer func() { cancel(); <-done }()
		waitCtx, waitCancel := context.WithTimeout(runCtx, 5*time.Second)
		defer waitCancel()
		if err := client.WaitConnected(waitCtx); err != nil {
			t.Fatal(err)
		}
		waitHubPeerOnline(t, service.PeerHub, "epoch-owner")

		root := server.URL + "/api/nodes/" + meta.NodeID + "/commands/"
		url := root + meta.NodeEpoch + "/" + key
		status, hdr, raw := httpGetWithHeaders(t, url)
		var replayed api.CommandIntakeReceipt
		if status != http.StatusOK || hdr.Get("Cache-Control") != "no-store" || json.Unmarshal(raw, &replayed) != nil ||
			!replayed.Replayed || replayed.NodeEpoch != meta.NodeEpoch || replayed.SessionId == nil || *replayed.SessionId != created.SessionID {
			t.Fatalf("old-epoch GET receipt through Hub: status=%d cache=%q receipt=%+v raw=%s", status, hdr.Get("Cache-Control"), replayed, raw)
		}
		create := map[string]any{"operation": "create_session", "body": map[string]any{"harness": "codex", "title": "Remote Before Epoch"}}
		if status, raw := httpJSON(t, http.MethodPost, url, nil, create); status != http.StatusConflict {
			t.Fatalf("old-epoch POST through Hub should fail with 409: %d %s", status, raw)
		}
		missingOldURL := root + meta.NodeEpoch + "/" + uuid.NewString()
		if status, hdr, _ := httpGetWithHeaders(t, missingOldURL); status != http.StatusConflict || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("missing old-epoch GET through Hub should return 409: %d %v", status, hdr)
		}
		fantasyURL := root + "fantasy-epoch/" + key
		if status, hdr, _ := httpGetWithHeaders(t, fantasyURL); status != http.StatusConflict || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("fantasy-epoch GET through Hub should return 409: %d %v", status, hdr)
		}
		missingCurrentURL := root + nextEpoch + "/" + key
		if status, hdr, _ := httpGetWithHeaders(t, missingCurrentURL); status != http.StatusNotFound || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("missing current-epoch GET through Hub should return 404: %d %v", status, hdr)
		}
	})
}

type slowCapDriver struct {
	domain.HarnessDriver
	unblock <-chan struct{}
}

func (d *slowCapDriver) Capabilities(ctx context.Context) (domain.Capabilities, error) {
	select {
	case <-d.unblock:
		return d.HarnessDriver.Capabilities(ctx)
	case <-ctx.Done():
		return domain.Capabilities{}, ctx.Err()
	}
}

func TestStopAndReceiptLookupDoNotProbeDriverCapabilities(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	dir := t.TempDir()
	st, err := store.OpenSeeded(ctx, filepath.Join(dir, "node.db"), store.WithNodeID("fast-node"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })

	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: workspace.New(dir),
		Drivers:   map[string]domain.HarnessDriver{"codex": &slowCapDriver{HarnessDriver: &fakeDriver{name: "codex"}, unblock: unblock}},
		NodeName:  "Fast Node",
		NodeRole:  domain.NodeRoleHub,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Stop Target"})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}

	service, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	server := httptest.NewServer(service)
	t.Cleanup(server.Close)

	cmdID := uuid.NewString()
	cmdURL := server.URL + "/api/nodes/" + meta.NodeID + "/commands/" + meta.NodeEpoch + "/" + cmdID
	status, raw := httpJSON(t, http.MethodPost, cmdURL, nil, map[string]any{
		"operation": "stop_session",
		"sessionId": created.Session.ID,
	})
	if status != http.StatusOK {
		t.Fatalf("addressed stop_session with blocked Capabilities = %d %s, want 200", status, raw)
	}

	status, _, raw = httpGetWithHeaders(t, cmdURL)
	if status != http.StatusOK {
		t.Fatalf("GET receipt with blocked Capabilities = %d %s, want 200", status, raw)
	}

	legacyStopURL := server.URL + "/api/nodes/" + meta.NodeID + "/sessions/" + created.Session.ID + "/stop"
	status, raw = httpJSON(t, http.MethodPost, legacyStopURL, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("legacy stop_session with blocked Capabilities = %d %s, want 200", status, raw)
	}
}

func TestServiceTierIntakeAndHTTPRoundtrip(t *testing.T) {
	server, nodes := connectedWorkspaceNodes(t)
	ctx := t.Context()

	for _, node := range nodes {
		t.Run(node.nodeID, func(t *testing.T) {
			meta, err := node.store.NodeMeta(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cmdRoot := server.URL + "/api/nodes/" + meta.NodeID + "/commands/" + meta.NodeEpoch + "/"

			// 1. Create via intake with serviceTier.
			createReceipt := readIntakeResponse(t, cmdRoot+uuid.NewString(), map[string]any{
				"operation": "create_session",
				"body": map[string]any{
					"harness":     "codex",
					"title":       "Speed Tier Session",
					"modelId":     "gpt-6.2-sol",
					"serviceTier": "ultrafast",
				},
			})
			if createReceipt.SessionId == nil || createReceipt.State != "applied" {
				t.Fatalf("unexpected create receipt: %+v", createReceipt)
			}
			sessID := *createReceipt.SessionId

			sess, err := node.store.GetSession(ctx, sessID)
			if err != nil {
				t.Fatalf("GetSession: %v", err)
			}
			if sess.ServiceTier != "ultrafast" {
				t.Fatalf("stored ServiceTier = %q, want %q", sess.ServiceTier, "ultrafast")
			}

			// 2. Patch via intake to explicit "default".
			patchReceipt := readIntakeResponse(t, cmdRoot+uuid.NewString(), map[string]any{
				"operation": "patch_session",
				"sessionId": sessID,
				"body":      map[string]any{"serviceTier": "default"},
			})
			if patchReceipt.State != "applied" {
				t.Fatalf("unexpected patch receipt: %+v", patchReceipt)
			}
			sess, err = node.store.GetSession(ctx, sessID)
			if err != nil {
				t.Fatalf("GetSession after intake patch: %v", err)
			}
			if sess.ServiceTier != "default" {
				t.Fatalf("patched ServiceTier = %q, want %q", sess.ServiceTier, "default")
			}

			// 3. Direct HTTP PATCH to "priority" returns serviceTier in api.Session.
			patchURL := server.URL + "/api/nodes/" + meta.NodeID + "/sessions/" + sessID
			status, raw := httpJSON(t, http.MethodPatch, patchURL, nil, map[string]any{
				"serviceTier": "priority",
			})
			if status != http.StatusOK {
				t.Fatalf("PATCH session = %d %s, want 200", status, raw)
			}
			var apiSess api.Session
			if err := json.Unmarshal(raw, &apiSess); err != nil {
				t.Fatalf("unmarshal patched api.Session: %v", err)
			}
			if apiSess.ServiceTier == nil || *apiSess.ServiceTier != "priority" {
				t.Fatalf("PATCH response serviceTier = %v, want priority", apiSess.ServiceTier)
			}
		})
	}
}

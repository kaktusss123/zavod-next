package peer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestPeerSessionReadAPIAndLegacyRejection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	t.Run("proxies list, detail, and messages over peer tunnel with secret redaction", func(t *testing.T) {
		nodeA := newBidirTestNode(t, "node-a", "Node A", domain.NodeRoleHub)
		nodeB := newBidirTestNode(t, "node-b", "Node B", domain.NodeRoleNode)

		_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Node B", 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "node-b", "Node B")
		if err != nil {
			t.Fatal(err)
		}

		clientCtx, cancelClient := context.WithCancel(ctx)
		client, err := NewClient(ClientConfig{
			HubURL: nodeA.server.URL, Credential: cred, Engine: nodeB.engine, Hub: nodeB.hub,
			BaseBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); _ = client.Run(clientCtx) }()
		t.Cleanup(func() { cancelClient(); <-done })

		if err := client.WaitConnected(ctx); err != nil {
			t.Fatal(err)
		}
		waitForPeerState(t, nodeA.hub, "node-b", true)

		peers, err := nodeA.hub.ListPeerNodes(ctx)
		if err != nil || len(peers) != 1 || !peers[0].SupportsSessionReadAPI {
			t.Fatalf("ListPeerNodes = %+v (%v), want SupportsSessionReadAPI=true", peers, err)
		}

		created, err := nodeA.hub.CreateSession(ctx, "node-b", domain.CreateSessionCmd{
			Title:   "Remote Read Session",
			Harness: "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}

		const secretVal = "PEER_SECRET_REDACTION_9911"
		userMsg, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "user", Text: "Hello remote",
		})
		delta1, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "Remote ",
		})
		delta2, _ := json.Marshal(domain.MessageEventPayload{
			Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "reply",
		})
		secretTool, _ := json.Marshal(domain.ToolCallEventPayload{
			Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-sec", Name: "bash",
			Status: domain.ToolCallStatusCompleted, Output: secretVal,
		})
		if _, err := nodeB.store.AppendEvents(ctx, created.Session.ID, []domain.NewStreamEvent{
			{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: userMsg},
			{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: delta1},
			{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: delta2},
			{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: secretTool, SecretToolCallID: "tc-sec"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := nodeB.store.OpenDialog(ctx, domain.Dialog{
			RequestID:   "dlg-sec",
			SessionID:   created.Session.ID,
			Kind:        "confirm",
			SchemaJSON:  json.RawMessage(`{}`),
			PayloadJSON: json.RawMessage(`{"title":"` + secretVal + `","isSecret":true}`),
		}); err != nil {
			t.Fatal(err)
		}

		list, err := nodeA.hub.ListSessions(ctx, "node-b", domain.SessionListFilter{Query: "Remote Read"})
		if err != nil || len(list) != 1 || list[0].ID != created.Session.ID || list[0].NodeID != "node-b" {
			t.Fatalf("ListSessions(node-b) = %+v (%v)", list, err)
		}

		detail, err := nodeA.hub.GetSessionDetail(ctx, "node-b", created.Session.ID)
		if err != nil || detail.NodeID != "node-b" || detail.Session.ID != created.Session.ID || len(detail.PendingDialogs) != 1 {
			t.Fatalf("GetSessionDetail(node-b) = %+v (%v)", detail, err)
		}
		rawDetail, _ := json.Marshal(detail)
		if strings.Contains(string(rawDetail), secretVal) {
			t.Fatalf("GetSessionDetail(node-b) leaked secret: %s", string(rawDetail))
		}

		msgs, err := nodeA.hub.ReadSessionMessages(ctx, "node-b", created.Session.ID, domain.ReadSessionMessagesOpts{
			Tail: 10, IncludeTools: true,
		})
		if err != nil || len(msgs.Messages) != 3 {
			t.Fatalf("ReadSessionMessages(node-b) = %+v (%v)", msgs, err)
		}
		rawMsgs, _ := json.Marshal(msgs)
		if strings.Contains(string(rawMsgs), secretVal) {
			t.Fatalf("ReadSessionMessages(node-b) leaked secret: %s", string(rawMsgs))
		}
		if msgs.Messages[0].Text != "Hello remote" || msgs.Messages[1].Text != "Remote reply" ||
			msgs.Messages[2].ToolCall == nil || !msgs.Messages[2].ToolCall.Redacted {
			t.Fatalf("unexpected remote messages: %+v", msgs.Messages)
		}

		// Explicit afterSeq=0 preserves forward-cursor mode across Peer RPC JSON round-trip.
		longSess, err := nodeA.hub.CreateSession(ctx, "node-b", domain.CreateSessionCmd{
			Title:   "Remote Long Session",
			Harness: "codex",
		})
		if err != nil {
			t.Fatalf("CreateSession(long): %v", err)
		}
		batch := make([]domain.NewStreamEvent, 0, 105)
		for i := 1; i <= 105; i++ {
			raw, _ := json.Marshal(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage, Role: "user", Text: fmt.Sprintf("remote-msg-%03d", i),
			})
			batch = append(batch, domain.NewStreamEvent{
				StreamID: "root", TurnID: fmt.Sprintf("rt-%03d", i), Kind: domain.StreamEventKindMessage, PayloadJSON: raw,
			})
		}
		if _, err := nodeB.store.AppendEvents(ctx, longSess.Session.ID, batch); err != nil {
			t.Fatal(err)
		}
		fromStart, err := nodeA.hub.ReadSessionMessages(ctx, "node-b", longSess.Session.ID, domain.ReadSessionMessagesOpts{
			AfterSeq: new(int64(0)),
			Limit:    50,
		})
		if err != nil {
			t.Fatalf("ReadSessionMessages(afterSeq=0): %v", err)
		}
		if len(fromStart.Messages) != 50 || !fromStart.HasMore || fromStart.Messages[0].Seq <= 0 || fromStart.Messages[0].Text != "remote-msg-001" || fromStart.Messages[49].Text != "remote-msg-050" {
			t.Fatalf("afterSeq=0 over peer = len %d hasMore=%v first=%+v", len(fromStart.Messages), fromStart.HasMore, fromStart.Messages[0])
		}
		if _, err := nodeA.hub.ReadSessionMessages(ctx, "node-b", longSess.Session.ID, domain.ReadSessionMessagesOpts{
			AfterSeq: new(int64(0)),
			Tail:     5,
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("afterSeq=0&tail=5 over peer err = %v, want ErrBadRequest", err)
		}
	})

	t.Run("updateNodeInfo propagates SupportsSessionReadAPI", func(t *testing.T) {
		pc := newPeerConn(nil, "peer-cap", "cred", nil, domain.NodeInfo{
			NodeID:                 "peer-cap",
			SupportsSessionReadAPI: false,
		})
		updated := pc.updateNodeInfo(domain.NodeInfo{
			NodeID:                 "peer-cap",
			SupportsSessionReadAPI: true,
		})
		if !updated.SupportsSessionReadAPI || !pc.nodeInfoSnapshot().SupportsSessionReadAPI {
			t.Fatalf("updateNodeInfo did not propagate SupportsSessionReadAPI: %+v", updated)
		}
	})

	t.Run("rejects session read RPCs on legacy peer without SupportsSessionReadAPI", func(t *testing.T) {
		hub, _ := dialRawPeerWithOpts(t, ctx, "legacy-read-peer", rawPeerOpts{
			nodeInfo: domain.NodeInfo{
				SupportsFirstSendRecovery: true,
				SupportsSessionReadAPI:    false,
			},
		})
		if _, err := hub.ListSessions(ctx, "legacy-read-peer", domain.SessionListFilter{}); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("ListSessions(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.GetSessionDetail(ctx, "legacy-read-peer", "s-1"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("GetSessionDetail(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
		if _, err := hub.ReadSessionMessages(ctx, "legacy-read-peer", "s-1", domain.ReadSessionMessagesOpts{}); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("ReadSessionMessages(legacy) err = %v, want ErrUnsupportedCapability", err)
		}
	})

	t.Run("maps unknown peer method on GetToolCallDetails to ErrUnsupportedCapability", func(t *testing.T) {
		hub, rawConn := dialRawPeerWithOpts(t, ctx, "legacy-tool-peer", rawPeerOpts{
			nodeInfo: domain.NodeInfo{SupportsSessionReadAPI: true},
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			env := readTextEnvelope(t, ctx, rawConn)
			writeTextEnvelope(t, ctx, rawConn, Envelope{
				Type:  FrameRPCResponse,
				ID:    env.ID,
				Error: encodeRPCError(fmt.Errorf("%w: unknown peer method %q", domain.ErrBadRequest, env.Method)),
			}, nil)
		}()
		if _, err := hub.GetToolCallDetails(ctx, "legacy-tool-peer", "s-1", "s-1:root", "t1", "tc-1"); !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("GetToolCallDetails(legacy unknown method) err = %v, want ErrUnsupportedCapability", err)
		}
		<-done
	})
}

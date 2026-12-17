package peer

import (
	"context"
	"encoding/json"
	"errors"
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
}

package transport_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
)

type recordingForge struct {
	domain.ForgeClient
	mu      sync.Mutex
	lookups map[int]bool
}

func (f *recordingForge) KnownHosts() (map[string]struct{}, map[string]struct{}) { return nil, nil }
func (f *recordingForge) ProbeStatus(context.Context, map[domain.ForgeProvider][]string, bool) (domain.NodeForgeStatus, error) {
	return domain.NodeForgeStatus{}, nil
}
func (f *recordingForge) IsTrustedHost(_ domain.ForgeProvider, host string) bool {
	return host == "github.com"
}
func (f *recordingForge) QueryByNumber(_ context.Context, _ domain.ForgeProvider, _, _ string, n int, _ bool) (*domain.ChangeRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups[n] = true
	item := fixturePR(n)
	item.State = domain.ChangeRequestStateOpen
	item.Authoritative = true
	return &item, nil
}

func fixturePR(n int) domain.ChangeRequest {
	return domain.ChangeRequest{Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/widget", Number: n, URL: fmt.Sprintf("https://github.com/acme/widget/pull/%d", n), Source: domain.ChangeRequestSourceEvent}
}

func TestSessionCRQReconciliationAndUnlink(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "links.db")
	forge := &recordingForge{lookups: make(map[int]bool)}
	st, err := store.OpenSeeded(ctx, path, store.WithNodeID("local"), store.WithNodeEpoch("one"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sess, err := st.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "create", Harness: "codex", Title: "Reconciliation"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.Session.ID
	add := func(kind domain.StreamEventKind, p any) {
		t.Helper()
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.AppendEvents(ctx, id, []domain.NewStreamEvent{{Kind: kind, StreamID: id + ":root", TurnID: "turn", PayloadJSON: data}})
		if err != nil {
			t.Fatal(err)
		}
	}
	list := fixturePR(11).URL + "\n" + fixturePR(12).URL + "\n" + fixturePR(13).URL
	add(domain.StreamEventKindToolCall, domain.ToolCallEventPayload{ToolCallID: "list", Name: "bash", Summary: "gh pr list", Output: list, Status: domain.ToolCallStatusCompleted})
	add(domain.StreamEventKindMessage, domain.MessageEventPayload{Role: "user", Text: "Review " + fixturePR(12).URL})
	add(domain.StreamEventKindToolCall, domain.ToolCallEventPayload{ToolCallID: "create", Name: "run_command", Summary: "gh pr create", Output: fixturePR(13).URL, Status: domain.ToolCallStatusCompleted})
	add(domain.StreamEventKindMessage, domain.MessageEventPayload{Role: "assistant", Text: "Example " + fixturePR(11).URL})
	// Simulate a previous release that persisted every URL from a listing.
	if _, _, err := st.UpsertSessionChangeRequests(ctx, id, []domain.ChangeRequest{fixturePR(11), fixturePR(12), fixturePR(13)}); err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(engine.Config{Store: st, Forge: forge})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })
	check := func(want map[int]domain.ChangeRequestSource) {
		t.Helper()
		items, err := eng.RefreshSessionChangeRequests(ctx, id)
		if err != nil || len(items) != len(want) {
			t.Fatalf("refresh returned %d links (want %d), err=%v", len(items), len(want), err)
		}
		for _, item := range items {
			if want[item.Number] != item.Source || item.State != domain.ChangeRequestStateOpen {
				t.Fatalf("unexpected link #%d source=%s state=%s", item.Number, item.Source, item.State)
			}
		}
		shell, err := st.ListShellSnapshot(ctx)
		if err != nil || len(shell.Items) != 1 || len(shell.Items[0].ChangeRequests) != len(want) {
			t.Fatalf("shell out of sync: %v", err)
		}
	}
	check(map[int]domain.ChangeRequestSource{12: domain.ChangeRequestSourceMessage, 13: domain.ChangeRequestSourceAction})
	if _, err := eng.SetSessionChangeRequestLink(ctx, id, fixturePR(12).URL+"/files", false); err != nil {
		t.Fatal(err)
	}
	check(map[int]domain.ChangeRequestSource{13: domain.ChangeRequestSourceAction})
	if _, err := eng.SetSessionChangeRequestLink(ctx, id, fixturePR(12).URL+"#discussion", true); err != nil {
		t.Fatal(err)
	}
	check(map[int]domain.ChangeRequestSource{12: domain.ChangeRequestSourceManual, 13: domain.ChangeRequestSourceAction})
	forge.mu.Lock()
	defer forge.mu.Unlock()
	if forge.lookups[11] || !forge.lookups[12] || !forge.lookups[13] {
		t.Fatalf("unexpected forge lookups: %v", forge.lookups)
	}
}

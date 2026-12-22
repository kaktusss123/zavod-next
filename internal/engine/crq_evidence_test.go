package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func linkEvent(t *testing.T, kind domain.StreamEventKind, payload any) domain.StreamEvent {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return domain.StreamEvent{SessionID: "session", StreamID: "root", Kind: kind, PayloadJSON: b}
}

func examplePR(n int) string {
	return fmt.Sprintf("https://github.com/acme/widget/pull/%d", n)
}

func TestOnlyActionResultBindsPR(t *testing.T) {
	old, target := examplePR(57), examplePR(62)
	for _, tt := range []struct {
		name, cmd, out string
		want           int
	}{
		{"list in compound command", "gh repo view; gh pr list --state merged --limit 3 --json url", old, 0},
		{"search through bash", "rg -n deriveTitle web/src", old, 0},
		{"test output with real repo", "npm test", old, 0},
		{"example command", "echo 'gh pr create'", old, 0},
		{"create with quoted body", "gh pr create --body '" + old + "'", target + "\nhint: see " + old, 62},
		{"merge uses target", "gh pr merge " + target + " --squash", old, 62},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := domain.ToolCallEventPayload{Name: "bash", Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted, Summary: tt.cmd, Output: tt.out}
			got := extractCRQRefsFromEvents([]domain.StreamEvent{linkEvent(t, domain.StreamEventKindToolCall, p)}, nil, nil)
			if (tt.want == 0 && len(got) > 0) || (tt.want > 0 && (len(got) != 1 || got[0].Number != tt.want)) {
				t.Fatalf("expected only #%d, got %d links", tt.want, len(got))
			}
		})
	}
}

func TestDelegatedReviewWithoutCheckout(t *testing.T) {
	target := examplePR(41)
	for _, tc := range []struct {
		role, stream, text string
		want               int
	}{
		{"user", "root", "Review [this](" + target + "/files)", 1},
		{"user", "root", "Compare " + target + " and " + examplePR(42), 2},
		{"user", "root", "Example: `" + target + "`", 0},
		{"user", "root", "## Logs\n```\n" + target + "\n```", 0},
		{"user", "root", "> see " + target, 0},
		{"assistant", "root", "I found " + target, 0},
		{"user", "child", target, 0},
		{"user", "root", target + "bad", 0},
		{"user", "root", "See https://example.org/?next=" + target, 0},
		{"user", "root", "See <" + target + "#discussion>.", 1},
		{"user", "root", "Review [request](" + target + "?diff=split).", 1},
	} {
		ev := linkEvent(t, domain.StreamEventKindMessage, domain.MessageEventPayload{Role: tc.role, Text: tc.text})
		ev.StreamID = tc.stream
		if refs := extractCRQRefsFromEvents([]domain.StreamEvent{ev}, nil, nil); len(refs) != tc.want {
			t.Errorf("role=%s stream=%s want %d refs, got %d", tc.role, tc.stream, tc.want, len(refs))
		}
	}
}

func TestCompletedActionsOnly(t *testing.T) {
	gitlab := "https://gitlab.com/acme/group/service/-/merge_requests/23"
	target := examplePR(62)
	failure := 1
	test := func(name string, p domain.ToolCallEventPayload, want int) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			ev := linkEvent(t, domain.StreamEventKindToolCall, p)
			got := extractCRQRefsFromEvents([]domain.StreamEvent{ev}, nil, nil)
			if (want == 0 && len(got) != 0) || (want != 0 && (len(got) != 1 || got[0].Number != want)) {
				t.Fatalf("expected %d, got %d links", want, len(got))
			}
		})
	}
	run := func(name, cmd, out string) domain.ToolCallEventPayload {
		return domain.ToolCallEventPayload{Name: name, Status: domain.ToolCallStatusCompleted, Summary: cmd, Output: out}
	}
	test("wrapped heredoc", run("bash", "/bin/zsh -lc 'gh pr create --body-file - <<EOF\n"+examplePR(12)+"\nEOF\necho \"exit=$?\"'", target+"\nhint: "+examplePR(15)+"\nexit=0"), 62)
	test("ambiguous results", run("bash", "gh pr create", target+"\n"+examplePR(55)), 0)
	test("wrong provider", run("bash", "gh pr create", gitlab), 0)
	test("review", run("bash", "gh pr review 62 -R acme/widget --approve", examplePR(44)), 62)
	test("explicit host override", run("bash", "GH_HOST=forge.example.invalid gh pr review 62 -R acme/widget --approve", ""), 0)
	test("explicit result despite override", run("bash", "GH_HOST=github.com gh pr create", target), 62)
	test("wrapped host override", run("bash", "GITLAB_HOST=forge.example.invalid sh -c 'glab mr approve 23 --repo acme/service'", ""), 0)
	test("repeated repo", run("bash", "gh pr review 62 -R acme/widget --approve --repo=other/project", ""), 0)
	test("combined repo", run("bash", "gh pr review 62 --repo acme/widget -Rother/project --approve", ""), 0)
	test("quoted flag in body", run("bash", "gh pr comment 62 --body '--repo=other/project' --repo=acme/widget", ""), 62)
	test("unrelated environment", run("bash", "CI=true gh pr review 62 -R acme/widget --approve", ""), 62)
	test("quoted command", run("bash", "cat <<EOF\ngh pr create\nEOF", target), 0)
	test("failed compound", run("bash", "gh pr create || echo "+target, target), 0)
	test("list followed by create", run("bash", "gh pr list; gh pr create", target), 0)
	test("help after repo", run("bash", "gh pr review 62 -R acme/widget --help", "Usage"), 0)
	test("syntax check", run("bash", "bash -n -c 'gh pr review 62 -R acme/widget --approve'", ""), 0)
	test("short noexec", run("bash", "sh -nc 'gh pr review 62 -R acme/widget --approve'", ""), 0)
	test("preview", run("bash", "gh pr create --dry-run --body '"+target+"'", target), 0)
	test("help equals", run("bash", "gh pr merge "+target+" --help=true", ""), 0)
	test("view", run("bash", "gh pr view "+target, target), 0)
	test("search tool", run("read", "gh pr create", target), 0)
	test("gitlab note", run("exec_command", "glab mr note "+gitlab+" -m '"+target+"'", target), 23)
	test("gitlab review", run("shell", "glab mr approve 23 --repo acme/group/service", target), 23)
	test("gitlab list", run("run_command", "glab mr list", gitlab), 0)
	pi := run("bash", "", fmt.Sprintf(`{"content":[{"type":"text","text":"%s\n"}],"details":{"note":%q}}`, target, examplePR(33)))
	pi.RawArguments = `{"command":"gh pr create"}`
	test("Pi create", pi, 62)
	pi.RawArguments = `{"command":"gh pr list"}`
	test("Pi list", pi, 0)
	agy := run("run_command", "", "Working...\r\n"+gitlab+"\r\n")
	agy.RawArguments = `{"CommandLine":"glab mr create --yes"}`
	test("agy create", agy, 23)
	agy.Status = domain.ToolCallStatusRunning
	test("pending", agy, 0)
	agy.Status = domain.ToolCallStatusFailed
	test("failed", agy, 0)
	agy.Status = domain.ToolCallStatusCompleted
	agy.ExitCode = &failure
	test("nonzero", agy, 0)
	agy.ExitCode = nil
	agy.OutputTruncated = true
	test("partial", agy, 0)
	mcp := run("codex_apps/github.create_pull_request", "", fmt.Sprintf(`{"structuredContent":{"url":%q,"body":%q}}`, target, examplePR(45)))
	test("MCP result", mcp, 62)
	mcp.Name = "codex_apps/github.get_pr_info"
	test("MCP lookup", mcp, 0)
	mcp.Name = "codex_apps/github.merge_pull_request"
	mcp.RawArguments = `{"repository_full_name":"acme/widget","pr_number":64}`
	test("MCP merge", mcp, 64)
}

func TestChangeRequestTargetValidation(t *testing.T) {
	for _, raw := range []string{examplePR(99) + "bad", examplePR(99) + " " + examplePR(45), "link " + examplePR(99), "https://github.com/acme/widget/pull/0", "https://a.example/?next=" + examplePR(99)} {
		if _, ok := (crqHosts{}).link(raw); ok {
			t.Error("accepted non-target URL")
		}
	}
}

type historyPages struct {
	domain.Store
	events  []domain.StreamEvent
	partial bool
}

func (st historyPages) ReadEventsAfter(_ context.Context, _ string, after int64, limit int) ([]domain.StreamEvent, bool, error) {
	rest := st.events[after:]
	if len(rest) > limit {
		return rest[:limit], true, nil
	}
	return rest, st.partial, nil
}

func TestCRQHistoryPrunesOnlyExactUnsupportedLinks(t *testing.T) {
	st := historyPages{events: make([]domain.StreamEvent, 10204)}
	for i := range st.events {
		st.events[i].Seq = int64(i + 1)
	}
	record := func(i int, kind domain.StreamEventKind, p any) {
		ev := linkEvent(t, kind, p)
		ev.Seq = int64(i + 1)
		st.events[i] = ev
	}
	record(5, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{Name: "bash", Summary: "gh pr list", Status: domain.ToolCallStatusCompleted, Output: examplePR(142) + "\n" + examplePR(30)})
	record(10203, domain.StreamEventKindMessage, domain.MessageEventPayload{Role: "user", Text: "Review " + examplePR(30)})
	var existing []domain.ChangeRequest
	for _, n := range []int{1, 142, 30} {
		existing = append(existing, domain.ChangeRequest{Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/widget", Number: n, URL: examplePR(n), Source: domain.ChangeRequestSourceEvent})
	}
	eng := &Engine{store: st}
	found, discard, err := eng.scanCRQHistory(context.Background(), "session", crqHosts{}, existing)
	if err != nil || len(found) != 1 || found[0].Number != 30 || len(discard) != 1 || discard[0].Number != 142 {
		t.Fatalf("full replay: found=%d discard=%d err=%v", len(found), len(discard), err)
	}
	st.partial = true
	eng.store = st
	_, discard, err = eng.scanCRQHistory(context.Background(), "session", crqHosts{}, existing)
	if err != nil || len(discard) != 0 {
		t.Fatalf("incomplete replay removed %d links, err=%v", len(discard), err)
	}
}

type branchStore struct{ stubSinkCRQStore }

func (s *branchStore) ListProjects(context.Context, string) ([]domain.ProjectRef, error) {
	return []domain.ProjectRef{{Name: "widget", CanonicalPath: "/tmp/widget", Kind: domain.ProjectKindRepo}}, nil
}
func (s *branchStore) ReadEventsAfter(context.Context, string, int64, int) ([]domain.StreamEvent, bool, error) {
	return nil, false, nil
}

type branchWorkspace struct{ stubRemoteWorkspace }

func (w branchWorkspace) InspectWorkspace(_ context.Context, projects []domain.ProjectRef) (domain.WorkspaceView, error) {
	return domain.WorkspaceView{Projects: []domain.WorkspaceProjectStatus{{Project: projects[0], Branch: "feat/widget"}}}, nil
}

func TestAssistantReportRefreshesVerifiedBranchOnly(t *testing.T) {
	st := &branchStore{}
	ws := branchWorkspace{stubRemoteWorkspace{remotes: []domain.GitRemoteRef{{Host: "github.com", RepoPath: "acme/widget"}}}}
	good := domain.ChangeRequest{Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "acme/widget", Number: 62, URL: examplePR(62), Branch: "feat/widget", Source: domain.ChangeRequestSourceBranch}
	fc := &stubForgeClient{byBranch: map[string][]domain.ChangeRequest{"feat/widget": {good}}}
	eng, err := New(Config{DataDir: t.TempDir(), Store: st, Workspace: ws, Forge: fc})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	defer func() { _ = eng.Shutdown(ctx) }()
	ev := linkEvent(t, domain.StreamEventKindMessage, domain.MessageEventPayload{Role: "assistant", Text: "Opened " + examplePR(62) + " after reading " + examplePR(57)})
	eng.scheduleEventChangeRequestScan([]domain.StreamEvent{ev})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := st.ListSessionChangeRequests(ctx, "session")
		if len(got) > 0 {
			if len(got) != 1 || got[0].Number != 62 || got[0].Source != domain.ChangeRequestSourceBranch {
				t.Fatal("report bypassed branch verification")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("assistant report did not trigger a branch refresh")
}

func TestCRQScannerIgnoresDeliveryReceiptTurnEvents(t *testing.T) {
	t.Parallel()

	part1 := linkEvent(t, domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind:  domain.StreamEventKindMessage,
		Role:  "user",
		Text:  "Please review https://github.com/acme/widget/",
		Delta: true,
	})
	part1.TurnID = "turn-crq-steer"

	failedReceipt := linkEvent(t, domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind:              domain.StreamEventKindTurn,
		Status:            domain.TurnStatusFailed,
		DeliveryAttemptID: "att-steer-fail",
		DeliveryState:     domain.DeliveryStateNotSent,
	})
	failedReceipt.TurnID = "turn-crq-steer"

	part2 := linkEvent(t, domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind:  domain.StreamEventKindMessage,
		Role:  "user",
		Text:  "pull/77 now",
		Delta: true,
	})
	part2.TurnID = "turn-crq-steer"

	completed := linkEvent(t, domain.StreamEventKindTurn, domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	completed.TurnID = "turn-crq-steer"

	got := extractCRQRefsFromEvents([]domain.StreamEvent{part1, failedReceipt, part2, completed}, nil, nil)
	if len(got) != 1 || got[0].Number != 77 {
		t.Fatalf("expected PR #77 after ignoring failed steer delivery receipt, got %+v", got)
	}
}

type compactedCRQHistoryStore struct {
	domain.Store
	pages       [][]domain.StreamEvent
	sawNonDefer bool
}

func (s *compactedCRQHistoryStore) ReadEventsAfter(_ context.Context, _ string, afterSeq int64, limit int) ([]domain.StreamEvent, bool, error) {
	if limit > 0 && afterSeq > 0 {
		return nil, true, nil
	}
	return nil, false, nil
}

func (s *compactedCRQHistoryStore) ReadSessionHistory(_ context.Context, _, _ string, _ int64, opts domain.SessionHistoryOpts, send func(domain.SessionHistoryPage) error) error {
	s.sawNonDefer = !opts.DeferToolBodies
	for _, events := range s.pages {
		if err := send(domain.SessionHistoryPage{Events: events}); err != nil {
			return err
		}
	}
	return nil
}

func TestScanCRQHistoryStreamsOverCompactedSessionBeyondBatchLimit(t *testing.T) {
	ctx := context.Background()
	page1 := make([]domain.StreamEvent, 0, 600)
	for i := 1; i <= 600; i++ {
		ev := linkEvent(t, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
			Name: "bash", Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
			Summary: "echo ok", Output: "ok",
		})
		ev.Seq = int64(i)
		page1 = append(page1, ev)
	}
	prEvent := linkEvent(t, domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Name: "bash", Category: domain.ToolCallCategoryBash, Status: domain.ToolCallStatusCompleted,
		Summary: "gh pr create", Output: examplePR(808),
	})
	prEvent.Seq = 620

	st := &compactedCRQHistoryStore{pages: [][]domain.StreamEvent{page1, {prEvent}}}
	eng := &Engine{store: st}
	found, _, err := eng.scanCRQHistory(ctx, "session", crqHosts{}, nil)
	if err != nil {
		t.Fatalf("scanCRQHistory: %v", err)
	}
	if !st.sawNonDefer {
		t.Fatal("scanCRQHistory did not request hydrated tool bodies (DeferToolBodies=false)")
	}
	if len(found) != 1 || found[0].Number != 808 {
		t.Fatalf("scanCRQHistory found %+v, want PR #808 beyond 500-event batch boundary", found)
	}
}

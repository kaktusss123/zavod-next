package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type stubForgeClient struct {
	status      domain.NodeForgeStatus
	byBranch    map[string][]domain.ChangeRequest
	byBranchErr error
	byNumber    map[int]*domain.ChangeRequest
	byNumberErr map[int]error
	numberCalls []int
	knownGH     map[string]struct{}
	knownGL     map[string]struct{}
	loginCalls  []domain.ForgeAuthLoginCmd
}

func (s *stubForgeClient) ProbeStatus(_ context.Context, _ map[domain.ForgeProvider][]string, _ bool) (domain.NodeForgeStatus, error) {
	return s.status, nil
}

func (s *stubForgeClient) CachedStatus() (domain.NodeForgeStatus, bool) {
	if len(s.status.Providers) == 0 {
		return domain.NodeForgeStatus{}, false
	}
	return s.status, true
}

func (s *stubForgeClient) LoginWithToken(_ context.Context, cmd domain.ForgeAuthLoginCmd, _ map[domain.ForgeProvider][]string) (domain.NodeForgeStatus, error) {
	s.loginCalls = append(s.loginCalls, cmd)
	return s.status, nil
}

func (s *stubForgeClient) LogoutHost(_ context.Context, _ domain.ForgeAuthLogoutCmd, _ map[domain.ForgeProvider][]string) (domain.NodeForgeStatus, error) {
	return s.status, nil
}

func (s *stubForgeClient) GetConfig() domain.NodeForgeConfig {
	return domain.NodeForgeConfig{}
}

func (s *stubForgeClient) SetConfig(_ context.Context, _ domain.NodeForgeConfig, _ map[domain.ForgeProvider][]string) (domain.NodeForgeStatus, error) {
	return s.status, nil
}

func (s *stubForgeClient) QueryByBranch(_ context.Context, _ domain.ForgeProvider, _, _, branch string, _ bool) ([]domain.ChangeRequest, error) {
	if s.byBranchErr != nil {
		return nil, s.byBranchErr
	}
	return s.byBranch[branch], nil
}

func (s *stubForgeClient) QueryByNumber(_ context.Context, _ domain.ForgeProvider, _, _ string, number int, _ bool) (*domain.ChangeRequest, error) {
	s.numberCalls = append(s.numberCalls, number)
	if err := s.byNumberErr[number]; err != nil {
		return nil, err
	}
	return s.byNumber[number], nil
}

func (s *stubForgeClient) KnownHosts() (map[string]struct{}, map[string]struct{}) {
	return s.knownGH, s.knownGL
}

func (s *stubForgeClient) IsTrustedHost(provider domain.ForgeProvider, host string) bool {
	if provider == domain.ForgeProviderGitHub {
		_, ok := s.knownGH[host]
		return ok || host == "github.com"
	}
	_, ok := s.knownGL[host]
	return ok || host == "gitlab.com"
}

func TestExtractCRQRefsFromEvents(t *testing.T) {
	events := []domain.StreamEvent{
		{
			Kind:        domain.StreamEventKindToolCall,
			PayloadJSON: []byte(`{"toolCallId":"tc-1","name":"bash","status":"completed","summary":"gh pr create","output":"https://github.com/kaktusss123/zavod-next/pull/47\n"}`),
		},
		{
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: []byte(`{"messageId":"m-1","role":"user","text":"Review MR https://gitlab.example.com/org/demo-kit/-/merge_requests/93"}`),
		},
	}
	refs := extractCRQRefsFromEvents(events, map[string]struct{}{"github.com": {}}, map[string]struct{}{"gitlab.example.com": {}})
	if len(refs) != 2 {
		t.Fatalf("got %d refs, want 2: %+v", len(refs), refs)
	}
	if refs[0].Provider != domain.ForgeProviderGitHub || refs[0].Number != 47 {
		t.Errorf("unexpected ref[0]: %+v", refs[0])
	}
	if refs[1].Provider != domain.ForgeProviderGitLab || refs[1].Number != 93 || refs[1].Host != "gitlab.example.com" {
		t.Errorf("unexpected ref[1]: %+v", refs[1])
	}
}

func TestComputeWorkspaceForgeIssuesFlagsUnauthenticatedRepoHost(t *testing.T) {
	fc := &stubForgeClient{
		knownGH: map[string]struct{}{"github.com": {}},
		knownGL: map[string]struct{}{"gitlab.example.com": {}},
		status: domain.NodeForgeStatus{
			CheckedAt: time.Now().UTC(),
			Providers: []domain.ForgeProviderStatus{
				{
					Provider:  domain.ForgeProviderGitHub,
					Binary:    "gh",
					Installed: true,
					Hosts: []domain.ForgeHostStatus{
						{
							Host:    "github.com",
							Status:  domain.ForgeHostStatusNetworkError,
							Message: "proxyconnect tcp: lookup http: no such host",
						},
					},
				},
			},
		},
	}

	eng := &Engine{
		forge: fc,
		workspace: stubRemoteWorkspace{
			remotes: []domain.GitRemoteRef{
				{RemoteName: "origin", Host: "github.com", RepoPath: "kaktusss123/zavod-next"},
			},
		},
	}

	issues := eng.computeWorkspaceForgeIssues(context.Background(), []domain.ProjectRef{
		{Name: "zavod-next", CanonicalPath: "/tmp/zavod-next", Kind: domain.ProjectKindRepo},
	}, fc.status)

	if len(issues) != 1 {
		t.Fatalf("got %d issues, want 1: %+v", len(issues), issues)
	}
	if issues[0].Provider != domain.ForgeProviderGitHub || issues[0].Host != "github.com" || issues[0].Status != domain.ForgeHostStatusNetworkError {
		t.Fatalf("unexpected issue: %+v", issues[0])
	}
}

type stubRemoteWorkspace struct {
	domain.WorkspaceInspector
	remotes []domain.GitRemoteRef
	view    domain.WorkspaceView
}

func (s stubRemoteWorkspace) ListGitRemotes(_ context.Context, _ domain.ProjectRef) ([]domain.GitRemoteRef, error) {
	return s.remotes, nil
}

func (s stubRemoteWorkspace) InspectWorkspace(_ context.Context, _ []domain.ProjectRef) (domain.WorkspaceView, error) {
	return s.view, nil
}

type stubSinkCRQStore struct {
	domain.Store
	mu       sync.Mutex
	seq      int64
	projects []domain.ProjectRef
	upserted []domain.ChangeRequest
}

func (s *stubSinkCRQStore) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return domain.NodeMeta{NodeID: "node-1", NodeEpoch: "ep-1"}, nil
}

func (s *stubSinkCRQStore) GetSession(_ context.Context, id string) (domain.Session, error) {
	return domain.Session{ID: id, Harness: "codex", Status: domain.SessionStatusRunning}, nil
}

func (s *stubSinkCRQStore) ListProjects(context.Context, string) ([]domain.ProjectRef, error) {
	return append([]domain.ProjectRef(nil), s.projects...), nil
}

func (s *stubSinkCRQStore) ReadEventsAfter(context.Context, string, int64, int) ([]domain.StreamEvent, bool, error) {
	return nil, false, nil
}

func (s *stubSinkCRQStore) AppendEvents(_ context.Context, sessionID string, events []domain.NewStreamEvent) ([]domain.StreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.StreamEvent, 0, len(events))
	for _, ev := range events {
		s.seq++
		out = append(out, domain.StreamEvent{
			Seq:         s.seq,
			SessionID:   sessionID,
			StreamID:    ev.StreamID,
			TurnID:      ev.TurnID,
			Kind:        ev.Kind,
			PayloadJSON: ev.PayloadJSON,
		})
	}
	return out, nil
}

func (s *stubSinkCRQStore) UpsertSessionChangeRequests(_ context.Context, _ string, items []domain.ChangeRequest) (int64, bool, error) {
	s.mu.Lock()
	s.seq++
	for _, item := range items {
		k := domain.ChangeRequestKey(item.Provider, item.Host, item.RepoPath, item.Number)
		replaced := false
		for i := range s.upserted {
			if domain.ChangeRequestKey(s.upserted[i].Provider, s.upserted[i].Host, s.upserted[i].RepoPath, s.upserted[i].Number) == k {
				s.upserted[i] = item
				replaced = true
				break
			}
		}
		if !replaced {
			s.upserted = append(s.upserted, item)
		}
	}
	seq := s.seq
	s.mu.Unlock()
	return seq, true, nil
}

func (s *stubSinkCRQStore) ListSessionChangeRequests(_ context.Context, _ string) ([]domain.ChangeRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.ChangeRequest(nil), s.upserted...), nil
}

func TestDriverSinkOnEventAutoDetectsCRQLinks(t *testing.T) {
	ctx := context.Background()
	st := &stubSinkCRQStore{}
	fc := &stubForgeClient{
		knownGH: map[string]struct{}{"github.com": {}},
		byNumber: map[int]*domain.ChangeRequest{
			40: {
				Provider:      domain.ForgeProviderGitHub,
				Host:          "github.com",
				RepoPath:      "kaktusss123/zavod-next",
				Number:        40,
				Title:         "Daily driver backlog",
				URL:           "https://github.com/kaktusss123/zavod-next/pull/40",
				State:         domain.ChangeRequestStateOpen,
				CIState:       domain.ChangeRequestCIStatePassed,
				Source:        domain.ChangeRequestSourceEvent,
				Authoritative: true,
			},
		},
	}
	eng, err := New(Config{
		DataDir:   t.TempDir(),
		Store:     st,
		Workspace: stubRemoteWorkspace{},
		Forge:     fc,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	sid := "sess-sink-crq"
	rt := eng.getOrCreateRuntime(sid)
	rt.mu.Lock()
	rt.activeLaunchID = 1
	rt.mu.Unlock()
	sink := newDriverSink(eng, rt, 1)

	payload, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "user",
		Text: "Review PR https://github.com/kaktusss123/zavod-next/pull/40 for review.",
	})
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:    "root",
		TurnID:      "turn-1",
		Kind:        domain.StreamEventKindMessage,
		PayloadJSON: payload,
	}); err != nil {
		t.Fatalf("driverSink.OnEvent: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := st.ListSessionChangeRequests(ctx, sid)
		if len(got) > 0 && got[0].Number == 40 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	got, _ := st.ListSessionChangeRequests(ctx, sid)
	t.Fatalf("expected driverSink.OnEvent to auto-detect PR #40, got %+v", got)
}

func TestStreamingDeltaCRQReassemblyAvoidsTruncatedPRNumber(t *testing.T) {
	ctx := context.Background()
	st := &stubSinkCRQStore{}
	fc := &stubForgeClient{
		knownGH: map[string]struct{}{"github.com": {}},
		byNumber: map[int]*domain.ChangeRequest{
			40: {
				Provider:      domain.ForgeProviderGitHub,
				Host:          "github.com",
				RepoPath:      "kaktusss123/zavod-next",
				Number:        40,
				Title:         "PR 40",
				URL:           "https://github.com/kaktusss123/zavod-next/pull/40",
				State:         domain.ChangeRequestStateOpen,
				CIState:       domain.ChangeRequestCIStatePassed,
				Source:        domain.ChangeRequestSourceEvent,
				Authoritative: true,
			},
			4: {
				Provider:      domain.ForgeProviderGitHub,
				Host:          "github.com",
				RepoPath:      "kaktusss123/zavod-next",
				Number:        4,
				Title:         "Wrong PR 4",
				URL:           "https://github.com/kaktusss123/zavod-next/pull/4",
				State:         domain.ChangeRequestStateClosed,
				CIState:       domain.ChangeRequestCIStateFailed,
				Source:        domain.ChangeRequestSourceEvent,
				Authoritative: true,
			},
		},
	}
	eng, err := New(Config{
		DataDir:   t.TempDir(),
		Store:     st,
		Workspace: stubRemoteWorkspace{},
		Forge:     fc,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	sid := "sess-delta-crq"
	rt := eng.getOrCreateRuntime(sid)
	rt.mu.Lock()
	rt.activeLaunchID = 1
	rt.mu.Unlock()
	sink := newDriverSink(eng, rt, 1)

	chunk1, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Delta: true,
		Text: "Review https://github.com/kaktusss123/zavod-next/pull/4",
	})
	chunk2, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Delta: true,
		Text: "0 for review",
	})
	turnDone, _ := json.Marshal(domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
	})

	for _, ev := range []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "turn-d1", Kind: domain.StreamEventKindMessage, PayloadJSON: chunk1},
		{StreamID: "root", TurnID: "turn-d1", Kind: domain.StreamEventKindMessage, PayloadJSON: chunk2},
		{StreamID: "root", TurnID: "turn-d1", Kind: domain.StreamEventKindTurn, PayloadJSON: turnDone},
	} {
		if err := sink.OnEvent(ctx, ev); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := st.ListSessionChangeRequests(ctx, sid)
		if len(got) > 0 {
			for _, item := range got {
				if item.Number == 4 {
					t.Fatalf("must not bind truncated PR #4 from split delta, got %+v", got)
				}
			}
			if got[0].Number == 40 {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	got, _ := st.ListSessionChangeRequests(ctx, sid)
	if len(got) == 0 || got[0].Number != 40 {
		t.Fatalf("expected PR #40 from reassembled deltas, got %+v", got)
	}

	// History rescan helper must also reassemble split deltas without emitting PR #4.
	historyRefs := extractCRQRefsFromEvents([]domain.StreamEvent{
		{StreamID: "root", TurnID: "turn-d1", Kind: domain.StreamEventKindMessage, PayloadJSON: chunk1},
		{StreamID: "root", TurnID: "turn-d1", Kind: domain.StreamEventKindMessage, PayloadJSON: chunk2},
	}, map[string]struct{}{"github.com": {}}, nil)
	if len(historyRefs) != 1 || historyRefs[0].Number != 40 {
		t.Fatalf("expected history scan to extract only PR #40, got %+v", historyRefs)
	}
}

func TestStreamingDeltaCRQInterleavedSubagentAndBufferBoundary(t *testing.T) {
	ctx := context.Background()
	st := &stubSinkCRQStore{}
	fc := &stubForgeClient{
		knownGH: map[string]struct{}{"github.com": {}},
		byNumber: map[int]*domain.ChangeRequest{
			40: {
				Provider:      domain.ForgeProviderGitHub,
				Host:          "github.com",
				RepoPath:      "kaktusss123/zavod-next",
				Number:        40,
				Title:         "PR 40",
				URL:           "https://github.com/kaktusss123/zavod-next/pull/40",
				State:         domain.ChangeRequestStateOpen,
				CIState:       domain.ChangeRequestCIStatePassed,
				Source:        domain.ChangeRequestSourceEvent,
				Authoritative: true,
			},
			4: {
				Provider:      domain.ForgeProviderGitHub,
				Host:          "github.com",
				RepoPath:      "kaktusss123/zavod-next",
				Number:        4,
				Title:         "Wrong PR 4",
				URL:           "https://github.com/kaktusss123/zavod-next/pull/4",
				State:         domain.ChangeRequestStateClosed,
				CIState:       domain.ChangeRequestCIStateFailed,
				Source:        domain.ChangeRequestSourceEvent,
				Authoritative: true,
			},
		},
	}
	eng, err := New(Config{
		DataDir:   t.TempDir(),
		Store:     st,
		Workspace: stubRemoteWorkspace{},
		Forge:     fc,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	const sid = "sess-delta-interleave"
	rt := eng.getOrCreateRuntime(sid)
	rt.mu.Lock()
	rt.activeLaunchID = 1
	rt.mu.Unlock()
	sink := newDriverSink(eng, rt, 1)

	// 1. Interleaved subagent delta between root's ".../pull/4" and "0" must NOT flush root early.
	rootChunk1, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: "Review https://github.com/kaktusss123/zavod-next/pull/4", Delta: true,
	})
	subChunk, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: "Проверяю тесты", Delta: true,
	})
	rootChunk2, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: "0 ready", Delta: true,
	})
	turnDone, _ := json.Marshal(domain.TurnEventPayload{
		Kind: domain.StreamEventKindTurn, Status: domain.TurnStatusCompleted,
	})

	if err := sink.OnEvent(ctx, domain.NewStreamEvent{StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindMessage, PayloadJSON: rootChunk1}); err != nil {
		t.Fatal(err)
	}
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{StreamID: "sub-1", TurnID: "sub-turn-1", Kind: domain.StreamEventKindMessage, PayloadJSON: subChunk}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if items, _ := st.ListSessionChangeRequests(ctx, sid); len(items) != 0 {
		t.Fatalf("interleaved subagent event flushed root delta early and bound wrong PR: %+v", items)
	}

	if err := sink.OnEvent(ctx, domain.NewStreamEvent{StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindMessage, PayloadJSON: rootChunk2}); err != nil {
		t.Fatal(err)
	}
	if err := sink.OnEvent(ctx, domain.NewStreamEvent{StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindTurn, PayloadJSON: turnDone}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		items, _ := st.ListSessionChangeRequests(ctx, sid)
		if len(items) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	got, _ := st.ListSessionChangeRequests(ctx, sid)
	if len(got) == 0 {
		t.Fatalf("expected PR #40 after interleaved subagent delta, got none")
	}
	for _, item := range got {
		if item.Number != 40 {
			t.Fatalf("expected only PR #40 after interleaved subagent delta, got %+v", got)
		}
	}

	// 2. Truncation at the 256 KiB delta buffer boundary must drop an incomplete trailing URL
	//    rather than extracting a truncated PR number, while preserving earlier complete URLs.
	prefixURL := "See https://github.com/kaktusss123/zavod-next/pull/12 "
	cutPrefix := "https://github.com/kaktusss123/zavod-next/pull/4"
	padLen := maxCRQDeltaBufferBytes - len(prefixURL) - len(cutPrefix)
	pad := strings.Repeat("a", padLen-1) + " "
	exactBoundaryChunk, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: prefixURL + pad + cutPrefix, Delta: true,
	})
	overflowDigit, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: "0 done", Delta: true,
	})
	midBoundaryChunk, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: prefixURL + pad + cutPrefix + "0 done", Delta: true,
	})

	knownGH := map[string]struct{}{"github.com": {}}
	exactRefs := extractCRQRefsFromEvents([]domain.StreamEvent{
		{StreamID: "root", TurnID: "turn-b1", Kind: domain.StreamEventKindMessage, PayloadJSON: exactBoundaryChunk},
		{StreamID: "root", TurnID: "turn-b1", Kind: domain.StreamEventKindMessage, PayloadJSON: overflowDigit},
	}, knownGH, nil)
	if len(exactRefs) != 1 || exactRefs[0].Number != 12 {
		t.Fatalf("exact-boundary overflow must keep #12 and drop cut #4, got %+v", exactRefs)
	}

	midRefs := extractCRQRefsFromEvents([]domain.StreamEvent{
		{StreamID: "root", TurnID: "turn-b2", Kind: domain.StreamEventKindMessage, PayloadJSON: midBoundaryChunk},
	}, knownGH, nil)
	if len(midRefs) != 1 || midRefs[0].Number != 12 {
		t.Fatalf("mid-chunk overflow must keep #12 and drop cut #4, got %+v", midRefs)
	}
}

func extractCRQRefsFromEvents(events []domain.StreamEvent, github, gitlab map[string]struct{}) []domain.ChangeRequestRef {
	scanner := crqScanner{rt: &sessionRuntime{}, hosts: crqHosts{github, gitlab}}
	for _, ev := range events {
		scanner.scan(ev)
	}
	for _, ev := range events {
		for _, text := range scanner.rt.flushCRQDelta(ev.StreamID, ev.TurnID) {
			scanner.message(text)
		}
	}
	var out []domain.ChangeRequestRef
	for _, r := range scanner.found {
		out = append(out, r.ChangeRequestRef)
	}
	return out
}

func TestRefreshSessionChangeRequestsPartialItemFallsThroughAndSurfacesError(t *testing.T) {
	ctx := t.Context()
	proj := domain.ProjectRef{Name: "demo-kit", CanonicalPath: "/repos/demo-kit", Kind: domain.ProjectKindRepo}
	st := &stubSinkCRQStore{projects: []domain.ProjectRef{proj}}
	ws := stubRemoteWorkspace{
		remotes: []domain.GitRemoteRef{
			{RemoteName: "origin", Host: "gitlab.example.com", RepoPath: "org/demo-kit"},
		},
		view: domain.WorkspaceView{
			Projects: []domain.WorkspaceProjectStatus{
				{Project: proj, Branch: "feat/ci"},
			},
		},
	}
	fc := &stubForgeClient{
		knownGL: map[string]struct{}{"gitlab.example.com": {}},
		byBranch: map[string][]domain.ChangeRequest{
			"feat/ci": {
				{
					Provider:      domain.ForgeProviderGitLab,
					Host:          "gitlab.example.com",
					RepoPath:      "org/demo-kit",
					Number:        93,
					Branch:        "feat/ci",
					Title:         "Updated MR title",
					State:         domain.ChangeRequestStateOpen,
					CIState:       domain.ChangeRequestCIStateUnknown,
					Authoritative: false,
				},
				{
					Provider:      domain.ForgeProviderGitLab,
					Host:          "gitlab.example.com",
					RepoPath:      "org/demo-kit",
					Number:        94,
					Branch:        "feat/ci",
					Title:         "Authoritative MR",
					State:         domain.ChangeRequestStateOpen,
					CIState:       domain.ChangeRequestCIStatePassed,
					Authoritative: true,
				},
			},
		},
		byNumberErr: map[int]error{
			93: errors.New("glab api mr view: 500 Internal Server Error"),
		},
	}

	eng, err := New(Config{
		DataDir:   t.TempDir(),
		Store:     st,
		Workspace: ws,
		Forge:     fc,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	// Manual refresh must commit partial title update, retry #93 via QueryByNumber (not #94),
	// and return an error instead of reporting silent success.
	_, err = eng.RefreshSessionChangeRequests(ctx, "sess-refresh-partial")
	if err == nil || !strings.Contains(err.Error(), "500 Internal Server Error") {
		t.Fatalf("RefreshSessionChangeRequests err = %v, want detail failure error", err)
	}
	if len(fc.numberCalls) != 1 || fc.numberCalls[0] != 93 {
		t.Fatalf("QueryByNumber calls = %v, want [93] only (authoritative #94 skipped)", fc.numberCalls)
	}
	stored, _ := st.ListSessionChangeRequests(ctx, "sess-refresh-partial")
	foundPartial := false
	for _, item := range stored {
		if item.Number == 93 && item.Title == "Updated MR title" {
			foundPartial = true
		}
	}
	if !foundPartial {
		t.Fatalf("partial MR title update was not persisted before returning error: %+v", stored)
	}

	// Once QueryByNumber recovers, manual refresh succeeds cleanly.
	fc.numberCalls = nil
	fc.byNumberErr = nil
	fc.byNumber = map[int]*domain.ChangeRequest{
		93: {
			Provider:      domain.ForgeProviderGitLab,
			Host:          "gitlab.example.com",
			RepoPath:      "org/demo-kit",
			Number:        93,
			Branch:        "feat/ci",
			Title:         "Updated MR title",
			State:         domain.ChangeRequestStateOpen,
			CIState:       domain.ChangeRequestCIStatePassed,
			Authoritative: true,
		},
	}
	items, err := eng.RefreshSessionChangeRequests(ctx, "sess-refresh-partial")
	if err != nil {
		t.Fatalf("recovered RefreshSessionChangeRequests err = %v", err)
	}
	if len(items) == 0 || len(fc.numberCalls) != 1 || fc.numberCalls[0] != 93 {
		t.Fatalf("recovered refresh items=%d calls=%v", len(items), fc.numberCalls)
	}
}

func TestRefreshSessionChangeRequestsSurfacesBranchErrorOnlyWhenForced(t *testing.T) {
	ctx := t.Context()
	proj := domain.ProjectRef{Name: "zavod-next", CanonicalPath: "/repos/zavod-next", Kind: domain.ProjectKindRepo}
	st := &stubSinkCRQStore{projects: []domain.ProjectRef{proj}}
	ws := stubRemoteWorkspace{
		remotes: []domain.GitRemoteRef{
			{RemoteName: "origin", Host: "github.com", RepoPath: "org/zavod-next"},
		},
		view: domain.WorkspaceView{
			Projects: []domain.WorkspaceProjectStatus{
				{Project: proj, Branch: "feat/branch-err"},
			},
		},
	}
	fc := &stubForgeClient{
		knownGH:     map[string]struct{}{"github.com": {}},
		byBranchErr: errors.New("gh pr list: network timeout"),
	}

	eng, err := New(Config{
		DataDir:   t.TempDir(),
		Store:     st,
		Workspace: ws,
		Forge:     fc,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	// Background refresh (force=false) tolerates transient forge query failures silently.
	if err := eng.syncSessionChangeRequests(ctx, "sess-branch-err", false); err != nil {
		t.Fatalf("background syncSessionChangeRequests err = %v, want nil", err)
	}

	// Manual refresh (force=true) surfaces the query failure to the caller.
	if _, err := eng.RefreshSessionChangeRequests(ctx, "sess-branch-err"); err == nil || !strings.Contains(err.Error(), "network timeout") {
		t.Fatalf("manual RefreshSessionChangeRequests err = %v, want network timeout error", err)
	}
}

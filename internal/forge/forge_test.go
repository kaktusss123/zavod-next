package forge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type fakeRunner struct {
	mu      sync.Mutex
	bins    map[string]string
	calls   []ExecRequest
	handler func(req ExecRequest) ExecResult
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	if p, ok := f.bins[file]; ok {
		return p, nil
	}
	return "", errors.New("not found")
}

func (f *fakeRunner) Run(_ context.Context, req ExecRequest) ExecResult {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	if f.handler != nil {
		return f.handler(req)
	}
	return ExecResult{}
}

func TestProbeStatusMultiHostAndProxyClassification(t *testing.T) {
	home := t.TempDir()
	glabDir := filepath.Join(home, ".config", "glab-cli")
	if err := os.MkdirAll(glabDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(glabDir, "config.yml"), []byte(`
hosts:
    gitlab.com:
        api_protocol: https
    git.sbercloud.tech:
        api_protocol: https
`), 0o600); err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{
		bins: map[string]string{
			"gh":   "/opt/homebrew/bin/gh",
			"glab": "/opt/homebrew/bin/glab",
		},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			switch {
			case strings.HasSuffix(req.Binary, "/gh") && args == "--version":
				return ExecResult{Stdout: []byte("gh version 2.67.0 (2026-01-01)\n")}
			case strings.HasSuffix(req.Binary, "/gh") && strings.Contains(args, "auth status"):
				return ExecResult{
					ExitCode: 1,
					Err:      errors.New("exit status 1"),
					Stderr:   []byte(`github.com\n  X Failed to log in to github.com account kaktusss123\n  - Error: Get "https://api.github.com/": proxyconnect tcp: dial tcp: lookup http: no such host`),
				}
			case strings.HasSuffix(req.Binary, "/glab") && args == "--version":
				return ExecResult{Stdout: []byte("glab version 1.53.0\n")}
			case strings.HasSuffix(req.Binary, "/glab") && strings.Contains(args, "--hostname git.sbercloud.tech"):
				return ExecResult{
					Stdout: []byte("git.sbercloud.tech\n  ✓ Logged in to git.sbercloud.tech as vekomarnitskiy\n  ✓ Git operations for git.sbercloud.tech configured to use ssh protocol.\n"),
				}
			case strings.HasSuffix(req.Binary, "/glab") && strings.Contains(args, "--hostname gitlab.com"):
				return ExecResult{
					ExitCode: 1,
					Err:      errors.New("exit status 1"),
					Stderr:   []byte("gitlab.com\n  ! No token found (checked config file, keyring, and environment variables).\n"),
				}
			default:
				return ExecResult{}
			}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return home, nil }))
	if err != nil {
		t.Fatal(err)
	}

	status, err := client.ProbeStatus(context.Background(), map[domain.ForgeProvider][]string{
		domain.ForgeProviderGitLab: {"git.sbercloud.tech"},
	}, true)
	if err != nil {
		t.Fatalf("ProbeStatus: %v", err)
	}
	if len(status.Providers) != 2 {
		t.Fatalf("expected 2 providers, got %d", len(status.Providers))
	}

	gh := status.Providers[0]
	if !gh.Installed || len(gh.Hosts) != 1 || gh.Hosts[0].Status != domain.ForgeHostStatusNetworkError {
		t.Fatalf("unexpected gh status: %+v", gh)
	}

	gl := status.Providers[1]
	if !gl.Installed || len(gl.Hosts) != 2 {
		t.Fatalf("unexpected glab status: %+v", gl)
	}
	// Repo-detected host sorts first and is authenticated independently of gitlab.com.
	if gl.Hosts[0].Host != "git.sbercloud.tech" || gl.Hosts[0].Status != domain.ForgeHostStatusAuthenticated || gl.Hosts[0].Username != "vekomarnitskiy" || !gl.Hosts[0].DetectedFromRepos {
		t.Fatalf("unexpected primary glab host: %+v", gl.Hosts[0])
	}
	if gl.Hosts[1].Host != "gitlab.com" || gl.Hosts[1].Status != domain.ForgeHostStatusUnauthenticated {
		t.Fatalf("unexpected secondary glab host: %+v", gl.Hosts[1])
	}
}

func TestLoginWithTokenPassesTokenOnlyViaStdin(t *testing.T) {
	runner := &fakeRunner{
		bins: map[string]string{"gh": "/usr/local/bin/gh"},
		handler: func(req ExecRequest) ExecResult {
			if len(req.Args) > 0 && req.Args[0] == "auth" && req.Args[1] == "login" {
				for _, a := range req.Args {
					if strings.Contains(a, "ghp_secret_token_123") {
						t.Errorf("secret leaked into argv: %v", req.Args)
					}
				}
				if strings.TrimSpace(req.Stdin) != "ghp_secret_token_123" {
					t.Errorf("expected token on stdin, got %q", req.Stdin)
				}
				return ExecResult{}
			}
			if len(req.Args) > 0 && req.Args[0] == "auth" && req.Args[1] == "status" {
				return ExecResult{Stdout: []byte("Logged in to github.com account octocat\n")}
			}
			return ExecResult{Stdout: []byte("gh version 2.67.0\n")}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	st, err := client.LoginWithToken(context.Background(), domain.ForgeAuthLoginCmd{
		Provider: domain.ForgeProviderGitHub,
		Host:     "github.com",
		Token:    "ghp_secret_token_123",
	}, nil)
	if err != nil {
		t.Fatalf("LoginWithToken: %v", err)
	}
	if st.Providers[0].Hosts[0].Status != domain.ForgeHostStatusAuthenticated || st.Providers[0].Hosts[0].Username != "octocat" {
		t.Fatalf("expected authenticated octocat, got %+v", st.Providers[0].Hosts[0])
	}
}

func TestGitHubChecksPriorityAndExactFailingURL(t *testing.T) {
	items := []ghCheckItemEntry{
		{Typename: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS", DetailsURL: "https://github.com/org/repo/actions/runs/1001"},
		{Typename: "CheckRun", Status: "IN_PROGRESS", DetailsURL: "https://github.com/org/repo/actions/runs/1002"},
		{Typename: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/org/repo/actions/runs/9241/job/1"},
	}
	st, u, id := summarizeGitHubChecks(items)
	if st != domain.ChangeRequestCIStateFailed || u != "https://github.com/org/repo/actions/runs/9241/job/1" || id != "9241" {
		t.Fatalf("got (%s, %q, %q)", st, u, id)
	}

	allGreen := []ghCheckItemEntry{
		{Typename: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS", DetailsURL: "https://github.com/org/repo/actions/runs/4718"},
		{Typename: "CheckRun", Status: "COMPLETED", Conclusion: "SKIPPED"},
	}
	st2, u2, id2 := summarizeGitHubChecks(allGreen)
	if st2 != domain.ChangeRequestCIStatePassed || u2 != "https://github.com/org/repo/actions/runs/4718" || id2 != "4718" {
		t.Fatalf("allGreen got (%s, %q, %q)", st2, u2, id2)
	}

	if stNone, uNone, idNone := summarizeGitHubChecks(nil); stNone != domain.ChangeRequestCIStateNone || uNone != "" || idNone != "" {
		t.Fatalf("empty checks got (%s, %q, %q), want none", stNone, uNone, idNone)
	}

	unrecognized := []ghCheckItemEntry{{Typename: "CheckRun", Status: "MYSTERY"}}
	if stUnk, _, _ := summarizeGitHubChecks(unrecognized); stUnk != domain.ChangeRequestCIStateUnknown {
		t.Fatalf("unrecognized check got %s, want unknown", stUnk)
	}
}

func TestGitLabNoPipelineDetailVsUnfetchedList(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	runner := &fakeRunner{
		bins: map[string]string{"glab": "/opt/homebrew/bin/glab"},
		handler: func(req ExecRequest) ExecResult {
			joined := strings.Join(req.Args, " ")
			if strings.Contains(joined, "source_branch=") {
				return ExecResult{Stdout: []byte(`[
					{"iid":10,"title":"Latest without CI","state":"merged","web_url":"https://git.example/org/repo/-/merge_requests/10","source_branch":"feat/x"},
					{"iid":9,"title":"Older merged","state":"merged","web_url":"https://git.example/org/repo/-/merge_requests/9","source_branch":"feat/x"}
				]`)}
			}
			if strings.Contains(joined, "merge_requests/10") {
				return ExecResult{Stdout: []byte(`{"iid":10,"title":"Latest without CI","state":"merged","web_url":"https://git.example/org/repo/-/merge_requests/10","source_branch":"feat/x","head_pipeline":null}`)}
			}
			return ExecResult{}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithClock(func() time.Time { return now }), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	client.knownGitLab["git.example"] = struct{}{}

	items, err := client.QueryByBranch(context.Background(), domain.ForgeProviderGitLab, "git.example", "org/repo", "feat/x", false)
	if err != nil {
		t.Fatalf("QueryByBranch: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}
	if items[0].CIState != domain.ChangeRequestCIStateNone || !items[0].Authoritative {
		t.Fatalf("detailed MR without head_pipeline = (%s, authoritative=%v), want (none, true)", items[0].CIState, items[0].Authoritative)
	}
	if items[1].CIState != domain.ChangeRequestCIStateUnknown || items[1].Authoritative {
		t.Fatalf("unfetched list MR = (%s, authoritative=%v), want (unknown, false)", items[1].CIState, items[1].Authoritative)
	}
}

func TestGitLabNestedSubgroupQueryAndCache(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	apiCalls := 0
	runner := &fakeRunner{
		bins: map[string]string{"glab": "/opt/homebrew/bin/glab"},
		handler: func(req ExecRequest) ExecResult {
			apiCalls++
			joined := strings.Join(req.Args, " ")
			if strings.Contains(joined, "source_branch=") {
				return ExecResult{Stdout: []byte(`[{"iid":93,"title":"Draft: Fix recovery","state":"opened","draft":true,"web_url":"https://git.sbercloud.tech/dp/platform/agent-kit/-/merge_requests/93","source_branch":"feat/recovery"}]`)}
			}
			if strings.Contains(joined, "merge_requests/93") {
				return ExecResult{Stdout: []byte(`{"iid":93,"title":"Draft: Fix recovery","state":"opened","draft":true,"web_url":"https://git.sbercloud.tech/dp/platform/agent-kit/-/merge_requests/93","source_branch":"feat/recovery","head_pipeline":{"id":9307,"status":"failed","web_url":"https://git.sbercloud.tech/dp/platform/agent-kit/-/pipelines/9307"}}`)}
			}
			return ExecResult{}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithClock(func() time.Time { return now }), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	client.knownGitLab["git.sbercloud.tech"] = struct{}{}

	items, err := client.QueryByBranch(context.Background(), domain.ForgeProviderGitLab, "git.sbercloud.tech", "dp/platform/agent-kit", "feat/recovery", false)
	if err != nil {
		t.Fatalf("QueryByBranch: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	got := items[0]
	if got.State != domain.ChangeRequestStateDraft || got.CIState != domain.ChangeRequestCIStateFailed || got.CIRunID != "9307" || got.CIURL != "https://git.sbercloud.tech/dp/platform/agent-kit/-/pipelines/9307" {
		t.Fatalf("unexpected GitLab MR: %+v", got)
	}

	// Second call within TTL hits cache (no extra CLI invocations).
	before := apiCalls
	_, err = client.QueryByBranch(context.Background(), domain.ForgeProviderGitLab, "git.sbercloud.tech", "dp/platform/agent-kit", "feat/recovery", false)
	if err != nil {
		t.Fatalf("cached QueryByBranch: %v", err)
	}
	if apiCalls != before {
		t.Fatalf("expected cache hit, got %d -> %d CLI calls", before, apiCalls)
	}
}

func TestUntrustedHostRefusesAuthenticatedCLIQuery(t *testing.T) {
	called := 0
	runner := &fakeRunner{
		bins: map[string]string{"gh": "/opt/homebrew/bin/gh"},
		handler: func(_ ExecRequest) ExecResult {
			called++
			return ExecResult{Stdout: []byte(`{"number":1,"state":"OPEN"}`)}
		},
	}
	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	item, err := client.QueryByNumber(context.Background(), domain.ForgeProviderGitHub, "evil.example.com", "org/repo", 1, true)
	if err != nil || item != nil {
		t.Fatalf("expected nil result for untrusted host, got (%+v, %v)", item, err)
	}
	if called != 0 {
		t.Fatalf("expected 0 CLI calls for untrusted host, got %d", called)
	}
}

func TestQueryByNumberSingleflightClonesPerCaller(t *testing.T) {
	gate := make(chan struct{})
	runner := &fakeRunner{
		bins: map[string]string{"gh": "/opt/homebrew/bin/gh"},
		handler: func(_ ExecRequest) ExecResult {
			<-gate
			return ExecResult{Stdout: []byte(`{"number":26,"title":"Shared PR","state":"OPEN","url":"https://github.com/org/repo/pull/26"}`)}
		},
	}
	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make([]*domain.ChangeRequest, 2)
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func(idx int) {
			defer wg.Done()
			got, qErr := client.QueryByNumber(context.Background(), domain.ForgeProviderGitHub, "github.com", "org/repo", 26, true)
			if qErr != nil {
				t.Errorf("caller %d error: %v", idx, qErr)
				return
			}
			got.ProjectName = "proj-" + string(rune('A'+idx))
			results[idx] = got
		}(i)
	}
	close(gate)
	wg.Wait()

	if results[0] == nil || results[1] == nil || results[0] == results[1] {
		t.Fatalf("expected distinct cloned structs for concurrent callers: %p vs %p", results[0], results[1])
	}
	if results[0].ProjectName == results[1].ProjectName {
		t.Fatalf("caller mutation leaked across singleflight: %q vs %q", results[0].ProjectName, results[1].ProjectName)
	}
}

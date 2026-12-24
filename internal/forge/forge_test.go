package forge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
    gitlab.example.com:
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
					Stderr: []byte(strings.Join([]string{
						"github.com",
						"  X Failed to log in to github.com account kaktusss123 (keyring)",
						"  - Active account: true",
						"  - The token in keyring is invalid.",
						"  - To re-authenticate, run: gh auth refresh -h github.com",
						`  - Error: Get "https://api.github.com/": proxyconnect tcp: dial tcp: lookup http: no such host`,
					}, "\n")),
				}
			case strings.HasSuffix(req.Binary, "/glab") && args == "--version":
				return ExecResult{Stdout: []byte("glab version 1.53.0\n")}
			case strings.HasSuffix(req.Binary, "/glab") && strings.Contains(args, "--hostname gitlab.example.com"):
				return ExecResult{
					Stdout: []byte("gitlab.example.com\n  ✓ Logged in to gitlab.example.com as devuser\n  ✓ Git operations for gitlab.example.com configured to use ssh protocol.\n"),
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
		domain.ForgeProviderGitLab: {"gitlab.example.com"},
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
	if !strings.Contains(gh.Hosts[0].Message, "proxyconnect tcp: dial tcp: lookup http: no such host") ||
		strings.Contains(gh.Hosts[0].Message, "Failed to log in") {
		t.Fatalf("expected root-cause error line in gh message, got %q", gh.Hosts[0].Message)
	}

	gl := status.Providers[1]
	if !gl.Installed || len(gl.Hosts) != 2 {
		t.Fatalf("unexpected glab status: %+v", gl)
	}
	// Repo-detected host sorts first and is authenticated independently of gitlab.com.
	if gl.Hosts[0].Host != "gitlab.example.com" || gl.Hosts[0].Status != domain.ForgeHostStatusAuthenticated || gl.Hosts[0].Username != "devuser" || !gl.Hosts[0].DetectedFromRepos {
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
				return ExecResult{Stdout: []byte(`[{"iid":93,"title":"Draft: Fix recovery","state":"opened","draft":true,"web_url":"https://gitlab.example.com/org/platform/demo-kit/-/merge_requests/93","source_branch":"feat/recovery"}]`)}
			}
			if strings.Contains(joined, "merge_requests/93") {
				return ExecResult{Stdout: []byte(`{"iid":93,"title":"Draft: Fix recovery","state":"opened","draft":true,"web_url":"https://gitlab.example.com/org/platform/demo-kit/-/merge_requests/93","source_branch":"feat/recovery","head_pipeline":{"id":9307,"status":"failed","web_url":"https://gitlab.example.com/org/platform/demo-kit/-/pipelines/9307"}}`)}
			}
			return ExecResult{}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithClock(func() time.Time { return now }), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	client.knownGitLab["gitlab.example.com"] = struct{}{}

	items, err := client.QueryByBranch(context.Background(), domain.ForgeProviderGitLab, "gitlab.example.com", "org/platform/demo-kit", "feat/recovery", false)
	if err != nil {
		t.Fatalf("QueryByBranch: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	got := items[0]
	if got.State != domain.ChangeRequestStateDraft || got.CIState != domain.ChangeRequestCIStateFailed || got.CIRunID != "9307" || got.CIURL != "https://gitlab.example.com/org/platform/demo-kit/-/pipelines/9307" {
		t.Fatalf("unexpected GitLab MR: %+v", got)
	}

	// Second call within TTL hits cache (no extra CLI invocations).
	before := apiCalls
	_, err = client.QueryByBranch(context.Background(), domain.ForgeProviderGitLab, "gitlab.example.com", "org/platform/demo-kit", "feat/recovery", false)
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

func TestProbeStatusIsolatesInFlightProbeAcrossSetConfigAndDisable(t *testing.T) {
	oldGHStarted := make(chan struct{})
	releaseOldGH := make(chan struct{})
	oldGLStarted := make(chan struct{})
	releaseOldGL := make(chan struct{})
	updatedGHStarted := make(chan struct{})
	releaseUpdatedGH := make(chan struct{})
	var freezeUpdatedGH atomic.Bool

	runner := &fakeRunner{
		bins: map[string]string{
			"gh":           "/bin/gh",
			"glab":         "/bin/glab",
			"gh-updated":   "/bin/gh-updated",
			"glab-updated": "/bin/glab-updated",
		},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			switch req.Binary {
			case "/bin/gh":
				if strings.Contains(args, "auth status") {
					close(oldGHStarted)
					<-releaseOldGH
					return ExecResult{Stdout: []byte("Logged in to github.com account old-gh-user\n")}
				}
				return ExecResult{Stdout: []byte("gh version 1.0.0\n")}
			case "/bin/glab":
				if strings.Contains(args, "auth status") {
					close(oldGLStarted)
					<-releaseOldGL
					return ExecResult{Stdout: []byte("Logged in to gitlab.com as old-gl-user\n")}
				}
				return ExecResult{Stdout: []byte("glab version 1.0.0\n")}
			case "/bin/gh-updated":
				if strings.Contains(args, "auth status") {
					if freezeUpdatedGH.Swap(false) {
						close(updatedGHStarted)
						<-releaseUpdatedGH
					}
					return ExecResult{Stdout: []byte("Logged in to github.com account new-gh-user\n")}
				}
				return ExecResult{Stdout: []byte("gh version 2.0.0\n")}
			case "/bin/glab-updated":
				if strings.Contains(args, "auth status") {
					return ExecResult{Stdout: []byte("Logged in to gitlab.com as new-gl-user\n")}
				}
				return ExecResult{Stdout: []byte("glab version 2.0.0\n")}
			default:
				return ExecResult{}
			}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}

	extra := map[domain.ForgeProvider][]string{
		domain.ForgeProviderGitHub: {"github.com"},
		domain.ForgeProviderGitLab: {"gitlab.com"},
	}

	oldProbeDone := make(chan error, 1)
	go func() {
		_, pErr := client.ProbeStatus(context.Background(), extra, true)
		oldProbeDone <- pErr
	}()
	<-oldGHStarted
	<-oldGLStarted

	// Update both gh and glab binaries while old probes are frozen on the same hosts.
	updated, err := client.SetConfig(context.Background(), domain.NodeForgeConfig{
		Providers: map[domain.ForgeProvider]domain.ForgeProviderConfig{
			domain.ForgeProviderGitHub: {Binary: "gh-updated"},
			domain.ForgeProviderGitLab: {Binary: "glab-updated"},
		},
	}, extra)
	if err != nil {
		t.Fatalf("SetConfig: %v", err)
	}
	if updated.Providers[0].Binary != "gh-updated" || updated.Providers[0].Hosts[0].Username != "new-gh-user" {
		t.Fatalf("SetConfig returned stale gh status: %+v", updated.Providers[0])
	}
	if updated.Providers[1].Binary != "glab-updated" || updated.Providers[1].Hosts[0].Username != "new-gl-user" {
		t.Fatalf("SetConfig returned stale glab status: %+v", updated.Providers[1])
	}

	// Release old probes last; they must not overwrite cached status for the new config.
	close(releaseOldGH)
	close(releaseOldGL)
	if pErr := <-oldProbeDone; pErr != nil {
		t.Fatalf("old probe error: %v", pErr)
	}

	cached, ok := client.CachedStatus()
	if !ok {
		t.Fatal("expected cached status after SetConfig")
	}
	if cached.Providers[0].Binary != "gh-updated" || cached.Providers[0].Hosts[0].Username != "new-gh-user" {
		t.Fatalf("stale gh probe overwrote cache: %+v", cached.Providers[0])
	}
	if cached.Providers[1].Binary != "glab-updated" || cached.Providers[1].Hosts[0].Username != "new-gl-user" {
		t.Fatalf("stale glab probe overwrote cache: %+v", cached.Providers[1])
	}
	reRead, err := client.ProbeStatus(context.Background(), extra, false)
	if err != nil || reRead.Providers[0].Binary != "gh-updated" || reRead.Providers[1].Binary != "glab-updated" {
		t.Fatalf("subsequent ProbeStatus = %+v, %v", reRead, err)
	}

	// Freeze updated gh probe, switch to an uninstalled binary (disabling integration),
	// and verify releasing the frozen probe does not resurrect the installed status.
	freezeUpdatedGH.Store(true)
	midProbeDone := make(chan error, 1)
	go func() {
		_, pErr := client.ProbeStatus(context.Background(), extra, true)
		midProbeDone <- pErr
	}()
	<-updatedGHStarted

	disabled, err := client.SetConfig(context.Background(), domain.NodeForgeConfig{
		Providers: map[domain.ForgeProvider]domain.ForgeProviderConfig{
			domain.ForgeProviderGitHub: {Binary: "gh-missing"},
			domain.ForgeProviderGitLab: {Binary: "glab-updated"},
		},
	}, extra)
	if err != nil {
		t.Fatalf("SetConfig disable gh: %v", err)
	}
	if disabled.Providers[0].Installed || disabled.Providers[0].Binary != "gh-missing" {
		t.Fatalf("expected disabled gh status, got %+v", disabled.Providers[0])
	}

	close(releaseUpdatedGH)
	if pErr := <-midProbeDone; pErr != nil {
		t.Fatalf("mid probe error: %v", pErr)
	}
	afterDisable, ok := client.CachedStatus()
	if !ok || afterDisable.Providers[0].Installed || afterDisable.Providers[0].Binary != "gh-missing" {
		t.Fatalf("stale probe overwrote disabled gh status: ok=%v status=%+v", ok, afterDisable.Providers)
	}
}

func TestLogoutHostBlocksStaleProbeFromReTrustingOrPollutingCache(t *testing.T) {
	oldProbeStarted := make(chan struct{})
	releaseOldProbe := make(chan struct{})
	var loggedOut atomic.Bool

	runner := &fakeRunner{
		bins: map[string]string{
			"gh":   "/bin/gh",
			"glab": "/bin/glab",
		},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			switch {
			case req.Binary == "/bin/glab" && strings.HasPrefix(args, "auth logout"):
				loggedOut.Store(true)
				return ExecResult{}
			case req.Binary == "/bin/glab" && strings.Contains(args, "auth status --hostname gitlab.example.com"):
				if !loggedOut.Load() {
					close(oldProbeStarted)
					<-releaseOldProbe
					return ExecResult{Stdout: []byte("Logged in to gitlab.example.com as devuser\n")}
				}
				return ExecResult{
					ExitCode: 1,
					Err:      errors.New("exit status 1"),
					Stderr:   []byte("gitlab.example.com\n  ! No token found\n"),
				}
			default:
				return ExecResult{Stdout: []byte("version 1.0.0\n")}
			}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	client.knownGitLab["gitlab.example.com"] = struct{}{}

	extra := map[domain.ForgeProvider][]string{
		domain.ForgeProviderGitLab: {"gitlab.example.com"},
	}

	oldProbeDone := make(chan error, 1)
	go func() {
		_, pErr := client.ProbeStatus(context.Background(), extra, true)
		oldProbeDone <- pErr
	}()
	<-oldProbeStarted

	afterLogout, err := client.LogoutHost(context.Background(), domain.ForgeAuthLogoutCmd{
		Provider: domain.ForgeProviderGitLab,
		Host:     "gitlab.example.com",
	}, extra)
	if err != nil {
		t.Fatalf("LogoutHost: %v", err)
	}
	if afterLogout.Providers[1].Hosts[0].Status != domain.ForgeHostStatusUnauthenticated {
		t.Fatalf("expected unauthenticated status after logout, got %+v", afterLogout.Providers[1].Hosts[0])
	}
	if client.IsTrustedHost(domain.ForgeProviderGitLab, "gitlab.example.com") {
		t.Fatal("logged-out host remained trusted immediately after LogoutHost")
	}

	// Release pre-logout authenticated probe last; it must not re-trust the host or overwrite cache.
	close(releaseOldProbe)
	if pErr := <-oldProbeDone; pErr != nil {
		t.Fatalf("old probe error: %v", pErr)
	}
	if client.IsTrustedHost(domain.ForgeProviderGitLab, "gitlab.example.com") {
		t.Fatal("stale pre-logout probe re-trusted logged-out host")
	}
	cached, ok := client.CachedStatus()
	if !ok || cached.Providers[1].Hosts[0].Status != domain.ForgeHostStatusUnauthenticated {
		t.Fatalf("stale pre-logout probe overwrote cache: ok=%v hosts=%+v", ok, cached.Providers[1].Hosts)
	}
}

func TestConcurrentProbesOnUnchangedConfigStillCoalesce(t *testing.T) {
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var ghStatusCalls atomic.Int32

	runner := &fakeRunner{
		bins: map[string]string{
			"gh":   "/bin/gh",
			"glab": "/bin/glab",
		},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			if req.Binary == "/bin/gh" && strings.Contains(args, "auth status") {
				if ghStatusCalls.Add(1) == 1 {
					close(probeStarted)
				}
				<-releaseProbe
				return ExecResult{Stdout: []byte("Logged in to github.com account octocat\n")}
			}
			return ExecResult{Stdout: []byte("version 2.0.0\n")}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make([]domain.NodeForgeStatus, 2)
	errs := make([]error, 2)

	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0], errs[0] = client.ProbeStatus(context.Background(), nil, true)
	}()
	<-probeStarted

	// Launch second caller while first probe is in flight on unchanged config.
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[1], errs[1] = client.ProbeStatus(context.Background(), nil, true)
	}()

	// Wait until the second caller is registered or blocked on the same singleflight key.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		client.flightMu.Lock()
		n := len(client.inflight)
		client.flightMu.Unlock()
		if n == 1 {
			time.Sleep(15 * time.Millisecond)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(releaseProbe)
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("coalesced probe errors: %v, %v", errs[0], errs[1])
	}
	if got := ghStatusCalls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced gh auth status CLI call, got %d", got)
	}
	if results[0].Providers[0].Hosts[0].Username != "octocat" || results[1].Providers[0].Hosts[0].Username != "octocat" {
		t.Fatalf("unexpected coalesced results: %+v vs %+v", results[0], results[1])
	}
}

func TestQueryByNumberIsolatedAcrossSetConfig(t *testing.T) {
	oldQueryStarted := make(chan struct{})
	releaseOldQuery := make(chan struct{})

	runner := &fakeRunner{
		bins: map[string]string{
			"gh":         "/bin/gh",
			"gh-updated": "/bin/gh-updated",
		},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			if strings.HasPrefix(args, "pr view 26") {
				if req.Binary == "/bin/gh" {
					close(oldQueryStarted)
					<-releaseOldQuery
					return ExecResult{Stdout: []byte(`{"number":26,"title":"Old PR","state":"OPEN","url":"https://github.com/org/repo/pull/26"}`)}
				}
				return ExecResult{Stdout: []byte(`{"number":26,"title":"New PR","state":"OPEN","url":"https://github.com/org/repo/pull/26"}`)}
			}
			return ExecResult{Stdout: []byte("gh version 2.0.0\n")}
		},
	}

	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}

	oldDone := make(chan error, 1)
	go func() {
		_, qErr := client.QueryByNumber(context.Background(), domain.ForgeProviderGitHub, "github.com", "org/repo", 26, true)
		oldDone <- qErr
	}()
	<-oldQueryStarted

	if _, err := client.SetConfig(context.Background(), domain.NodeForgeConfig{
		Providers: map[domain.ForgeProvider]domain.ForgeProviderConfig{
			domain.ForgeProviderGitHub: {Binary: "gh-updated"},
		},
	}, nil); err != nil {
		t.Fatalf("SetConfig: %v", err)
	}

	gotNew, err := client.QueryByNumber(context.Background(), domain.ForgeProviderGitHub, "github.com", "org/repo", 26, false)
	if err != nil || gotNew == nil || gotNew.Title != "New PR" {
		t.Fatalf("new config QueryByNumber = (%+v, %v), want New PR", gotNew, err)
	}

	// Release old query last; it must not overwrite the new generation's query cache.
	close(releaseOldQuery)
	if qErr := <-oldDone; qErr != nil {
		t.Fatalf("old query error: %v", qErr)
	}

	gotCached, err := client.QueryByNumber(context.Background(), domain.ForgeProviderGitHub, "github.com", "org/repo", 26, false)
	if err != nil || gotCached == nil || gotCached.Title != "New PR" {
		t.Fatalf("cached QueryByNumber after stale completion = (%+v, %v), want New PR", gotCached, err)
	}
}

func TestParseHostAuthStatusExtractsRootCauseAndClassifiesTransientErrors(t *testing.T) {
	ghFailure := func(errorLine string) string {
		lines := []string{
			"github.com",
			"  X Failed to log in to github.com account kaktusss123 (keyring)",
			"  - Active account: true",
			"  - The token in keyring is invalid.",
			"  - To re-authenticate, run: gh auth refresh -h github.com",
			"  - To forget about this account, run: gh auth logout -h github.com -u kaktusss123",
		}
		if errorLine != "" {
			lines = append(lines, "  - "+errorLine)
		}
		return strings.Join(lines, "\n")
	}

	cases := []struct {
		name         string
		provider     domain.ForgeProvider
		host         string
		output       string
		wantStatus   domain.ForgeHostStatusKind
		wantContains string
		forbidSubstr string
	}{
		{
			name:         "gh tls handshake timeout",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       ghFailure(`Error: Get "https://api.github.com/": net/http: TLS handshake timeout`),
			wantStatus:   domain.ForgeHostStatusNetworkError,
			wantContains: "TLS handshake timeout",
			forbidSubstr: "Failed to log in",
		},
		{
			name:         "gh eof",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       ghFailure(`Error: Get "https://api.github.com/": EOF`),
			wantStatus:   domain.ForgeHostStatusNetworkError,
			wantContains: `Get "https://api.github.com/": EOF`,
			forbidSubstr: "Failed to log in",
		},
		{
			name:         "gh 502 bad gateway",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       ghFailure(`Error: HTTP 502: Bad Gateway (https://api.github.com/)`),
			wantStatus:   domain.ForgeHostStatusNetworkError,
			wantContains: "HTTP 502: Bad Gateway",
			forbidSubstr: "Failed to log in",
		},
		{
			name:         "gh 503 service unavailable",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       ghFailure(`Error: HTTP 503: Service Unavailable (https://api.github.com/)`),
			wantStatus:   domain.ForgeHostStatusNetworkError,
			wantContains: "HTTP 503: Service Unavailable",
			forbidSubstr: "Failed to log in",
		},
		{
			name:         "gh rate limit 429",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       ghFailure(`Error: HTTP 429: Too Many Requests`),
			wantStatus:   domain.ForgeHostStatusNetworkError,
			wantContains: "HTTP 429: Too Many Requests",
			forbidSubstr: "Failed to log in",
		},
		{
			name:         "gh rate limit 403",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       ghFailure(`Error: HTTP 403: API rate limit exceeded`),
			wantStatus:   domain.ForgeHostStatusNetworkError,
			wantContains: "API rate limit exceeded",
			forbidSubstr: "Failed to log in",
		},
		{
			name:         "gh 401 bad credentials",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       ghFailure(`Error: HTTP 401: Bad credentials (https://api.github.com/)`),
			wantStatus:   domain.ForgeHostStatusTokenInvalid,
			wantContains: "HTTP 401: Bad credentials",
			forbidSubstr: "Failed to log in",
		},
		{
			name:         "gh invalid token without detail line falls back to token message",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       ghFailure(""),
			wantStatus:   domain.ForgeHostStatusTokenInvalid,
			wantContains: "The token in keyring is invalid.",
		},
		{
			name:         "x509 leading x is preserved in multi-line output",
			provider:     domain.ForgeProviderGitHub,
			host:         "github.com",
			output:       "github.com\n  x509: certificate signed by unknown authority\n",
			wantStatus:   domain.ForgeHostStatusNetworkError,
			wantContains: "x509: certificate signed by unknown authority",
			forbidSubstr: "github.com",
		},
		{
			name:         "glab 502 bad gateway",
			provider:     domain.ForgeProviderGitLab,
			host:         "gitlab.example.com",
			output:       "gitlab.example.com\n  x gitlab.example.com: api call failed: GET https://gitlab.example.com/api/v4/user: 502 Bad Gateway\n",
			wantStatus:   domain.ForgeHostStatusNetworkError,
			wantContains: "502 Bad Gateway",
		},
		{
			name:         "glab 401 unauthorized",
			provider:     domain.ForgeProviderGitLab,
			host:         "gitlab.example.com",
			output:       "gitlab.example.com\n  x gitlab.example.com: api call failed: GET https://gitlab.example.com/api/v4/user: 401 {message: 401 Unauthorized}\n",
			wantStatus:   domain.ForgeHostStatusTokenInvalid,
			wantContains: "401 Unauthorized",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseHostAuthStatus(tc.provider, tc.host, tc.output, 1, errors.New("exit status 1"))
			if got.Status != tc.wantStatus {
				t.Fatalf("status = %s, want %s (message=%q)", got.Status, tc.wantStatus, got.Message)
			}
			if !strings.Contains(got.Message, tc.wantContains) {
				t.Fatalf("message = %q, want substring %q", got.Message, tc.wantContains)
			}
			if tc.forbidSubstr != "" && strings.Contains(got.Message, tc.forbidSubstr) {
				t.Fatalf("message = %q, must not contain %q", got.Message, tc.forbidSubstr)
			}
		})
	}
}

func TestProbeStatusUsesLongerTTLWhenHealthyAndShortTTLOnIssues(t *testing.T) {
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	var ghStatusCalls atomic.Int32
	runner := &fakeRunner{
		bins: map[string]string{
			"gh": "/bin/gh",
			// glab intentionally absent (unconfigured default host must not defeat healthy TTL)
		},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			if req.Binary == "/bin/gh" && strings.Contains(args, "auth status") {
				ghStatusCalls.Add(1)
				return ExecResult{Stdout: []byte("github.com\n  ✓ Logged in to github.com account kaktusss123 (keyring)\n")}
			}
			return ExecResult{Stdout: []byte("gh version 2.106.1\n")}
		},
	}

	client, err := NewClient(
		t.TempDir(),
		WithRunner(runner),
		WithHomeDir(func() (string, error) { return t.TempDir(), nil }),
		WithClock(func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	ghExtra := map[domain.ForgeProvider][]string{domain.ForgeProviderGitHub: {"github.com"}}
	if _, err := client.ProbeStatus(context.Background(), ghExtra, false); err != nil {
		t.Fatalf("initial ProbeStatus: %v", err)
	}
	if got := ghStatusCalls.Load(); got != 1 {
		t.Fatalf("initial gh status calls = %d, want 1", got)
	}

	// Still cached well past the old 60s TTL when the active repo host is authenticated.
	advance(5 * time.Minute)
	if _, err := client.ProbeStatus(context.Background(), ghExtra, false); err != nil {
		t.Fatalf("5m ProbeStatus: %v", err)
	}
	if got := ghStatusCalls.Load(); got != 1 {
		t.Fatalf("5m gh status calls = %d, want 1 (cached)", got)
	}

	// Expires after healthyStatusCacheTTL (10m).
	advance(6 * time.Minute)
	if _, err := client.ProbeStatus(context.Background(), ghExtra, false); err != nil {
		t.Fatalf("11m ProbeStatus: %v", err)
	}
	if got := ghStatusCalls.Load(); got != 2 {
		t.Fatalf("11m gh status calls = %d, want 2", got)
	}

	// When another session later queries an unhealthy default host (uninstalled glab) with force=false,
	// it must not be served from the 10m healthy cache past the 60s short TTL.
	bothExtra := map[domain.ForgeProvider][]string{
		domain.ForgeProviderGitHub: {"github.com"},
		domain.ForgeProviderGitLab: {"gitlab.com"},
	}
	advance(65 * time.Second)
	if _, err := client.ProbeStatus(context.Background(), bothExtra, false); err != nil {
		t.Fatalf("bothExtra +65s force=false ProbeStatus: %v", err)
	}
	if got := ghStatusCalls.Load(); got != 3 {
		t.Fatalf("bothExtra +65s force=false gh status calls = %d, want 3 (bypassed 10m healthy cache)", got)
	}
	advance(65 * time.Second)
	if _, err := client.ProbeStatus(context.Background(), bothExtra, false); err != nil {
		t.Fatalf("bothExtra +130s ProbeStatus: %v", err)
	}
	if got := ghStatusCalls.Load(); got != 4 {
		t.Fatalf("bothExtra +130s gh status calls = %d, want 4 (short TTL)", got)
	}
}

func TestProbeStatusSuppressesSingleBackgroundNetworkFlap(t *testing.T) {
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	var modeMu sync.Mutex
	mode := "ok"
	setMode := func(m string) {
		modeMu.Lock()
		mode = m
		modeMu.Unlock()
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	runner := &fakeRunner{
		bins: map[string]string{"gh": "/bin/gh"},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			if req.Binary == "/bin/gh" && strings.Contains(args, "auth status") {
				modeMu.Lock()
				cur := mode
				modeMu.Unlock()
				switch cur {
				case "ok":
					return ExecResult{Stdout: []byte("github.com\n  ✓ Logged in to github.com account kaktusss123 (keyring)\n  - Git operations protocol: ssh\n")}
				case "502":
					return ExecResult{
						ExitCode: 1,
						Err:      errors.New("exit status 1"),
						Stderr: []byte(strings.Join([]string{
							"github.com",
							"  X Failed to log in to github.com account kaktusss123 (keyring)",
							"  - Active account: true",
							"  - The token in keyring is invalid.",
							`  - Error: HTTP 502: Bad Gateway (https://api.github.com/)`,
						}, "\n")),
					}
				case "401":
					return ExecResult{
						ExitCode: 1,
						Err:      errors.New("exit status 1"),
						Stderr: []byte(strings.Join([]string{
							"github.com",
							"  X Failed to log in to github.com account kaktusss123 (keyring)",
							"  - The token in keyring is invalid.",
							`  - Error: HTTP 401: Bad credentials (https://api.github.com/)`,
						}, "\n")),
					}
				}
			}
			return ExecResult{Stdout: []byte("gh version 2.106.1\n")}
		},
	}

	client, err := NewClient(
		t.TempDir(),
		WithRunner(runner),
		WithLogger(logger),
		WithHomeDir(func() (string, error) { return t.TempDir(), nil }),
		WithClock(func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	extra := map[domain.ForgeProvider][]string{domain.ForgeProviderGitHub: {"github.com"}}

	// 1. Initial healthy probe.
	st, err := client.ProbeStatus(context.Background(), extra, false)
	if err != nil || st.Providers[0].Hosts[0].Status != domain.ForgeHostStatusAuthenticated {
		t.Fatalf("initial probe = (%+v, %v), want authenticated", st, err)
	}

	// 2. Single background transient 502 is suppressed, keeps authenticated, logs detail, and uses 60s re-check TTL.
	advance(11 * time.Minute)
	setMode("502")
	st, err = client.ProbeStatus(context.Background(), extra, false)
	if err != nil {
		t.Fatalf("1st transient probe: %v", err)
	}
	if ghHost := st.Providers[0].Hosts[0]; ghHost.Status != domain.ForgeHostStatusAuthenticated || ghHost.Username != "kaktusss123" {
		t.Fatalf("1st transient blip should stay authenticated, got %+v", ghHost)
	}
	if !strings.Contains(logBuf.String(), "suppressed=true") || !strings.Contains(logBuf.String(), "HTTP 502: Bad Gateway") {
		t.Fatalf("expected suppressed warning log with real error, got %q", logBuf.String())
	}

	// 3. Recovery after 65s resets transient failure counter.
	advance(65 * time.Second)
	setMode("ok")
	st, err = client.ProbeStatus(context.Background(), extra, false)
	if err != nil || st.Providers[0].Hosts[0].Status != domain.ForgeHostStatusAuthenticated {
		t.Fatalf("recovery probe = (%+v, %v), want authenticated", st, err)
	}

	// 4. Two consecutive background network errors surface network_error with real error line.
	advance(11 * time.Minute)
	setMode("502")
	st, err = client.ProbeStatus(context.Background(), extra, false)
	if err != nil || st.Providers[0].Hosts[0].Status != domain.ForgeHostStatusAuthenticated {
		t.Fatalf("new 1st blip after recovery should stay authenticated, got (%+v, %v)", st, err)
	}
	advance(65 * time.Second)
	st, err = client.ProbeStatus(context.Background(), extra, false)
	if err != nil {
		t.Fatalf("2nd consecutive transient probe: %v", err)
	}
	if ghHost := st.Providers[0].Hosts[0]; ghHost.Status != domain.ForgeHostStatusNetworkError || !strings.Contains(ghHost.Message, "HTTP 502: Bad Gateway") {
		t.Fatalf("2nd consecutive failure should surface network_error with detail, got %+v", ghHost)
	}

	// 5. Recover, then verify force=true reports network_error immediately without suppression.
	advance(65 * time.Second)
	setMode("ok")
	if _, err := client.ProbeStatus(context.Background(), extra, true); err != nil {
		t.Fatalf("force recovery probe: %v", err)
	}
	setMode("502")
	st, err = client.ProbeStatus(context.Background(), extra, true)
	if err != nil {
		t.Fatalf("force 502 probe: %v", err)
	}
	if ghHost := st.Providers[0].Hosts[0]; ghHost.Status != domain.ForgeHostStatusNetworkError {
		t.Fatalf("force=true must not suppress network_error, got %+v", ghHost)
	}

	// 6. Recover, then verify real token_invalid (401) is surfaced immediately even on background probe.
	setMode("ok")
	if _, err := client.ProbeStatus(context.Background(), extra, true); err != nil {
		t.Fatalf("force recovery probe 2: %v", err)
	}
	advance(11 * time.Minute)
	setMode("401")
	st, err = client.ProbeStatus(context.Background(), extra, false)
	if err != nil {
		t.Fatalf("background 401 probe: %v", err)
	}
	if ghHost := st.Providers[0].Hosts[0]; ghHost.Status != domain.ForgeHostStatusTokenInvalid || !strings.Contains(ghHost.Message, "HTTP 401: Bad credentials") {
		t.Fatalf("token_invalid must surface immediately, got %+v", ghHost)
	}
}

func TestQueryAuthErrorExpiresHealthyStatusCache(t *testing.T) {
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	var queryErr atomic.Value
	queryErr.Store("502")
	var authStatusCalls atomic.Int32

	runner := &fakeRunner{
		bins: map[string]string{"gh": "/bin/gh"},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			switch {
			case strings.Contains(args, "auth status"):
				call := authStatusCalls.Add(1)
				if call == 1 {
					return ExecResult{Stdout: []byte("github.com\n  ✓ Logged in to github.com account kaktusss123 (keyring)\n")}
				}
				return ExecResult{
					ExitCode: 1,
					Err:      errors.New("exit status 1"),
					Stderr:   []byte("github.com\n  X Failed to log in to github.com account kaktusss123 (keyring)\n  - Error: HTTP 401: Bad credentials\n"),
				}
			case strings.HasPrefix(args, "pr list"):
				if queryErr.Load().(string) == "502" {
					return ExecResult{
						ExitCode: 1,
						Err:      errors.New("exit status 1"),
						Stderr:   []byte("HTTP 502: Bad Gateway\n"),
					}
				}
				return ExecResult{
					ExitCode: 1,
					Err:      errors.New("exit status 1"),
					Stderr:   []byte("HTTP 401: Bad credentials (https://api.github.com/graphql)\n"),
				}
			default:
				return ExecResult{Stdout: []byte("gh version 2.106.1\n")}
			}
		},
	}

	client, err := NewClient(
		t.TempDir(),
		WithRunner(runner),
		WithHomeDir(func() (string, error) { return t.TempDir(), nil }),
		WithClock(func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	extra := map[domain.ForgeProvider][]string{domain.ForgeProviderGitHub: {"github.com"}}
	if _, err := client.ProbeStatus(context.Background(), extra, false); err != nil {
		t.Fatalf("initial ProbeStatus: %v", err)
	}

	// Transient 502 during PR query must NOT expire the healthy status cache.
	if _, err := client.QueryByBranch(context.Background(), domain.ForgeProviderGitHub, "github.com", "org/repo", "feat/x", true); err == nil {
		t.Fatal("expected 502 query error")
	}
	if _, ok := client.CachedStatus(); !ok {
		t.Fatal("502 query error unexpectedly expired status cache")
	}

	// Explicit 401 auth error during PR query expires healthy status cache so next probe catches it immediately.
	queryErr.Store("401")
	if _, err := client.QueryByBranch(context.Background(), domain.ForgeProviderGitHub, "github.com", "org/repo", "feat/x", true); err == nil {
		t.Fatal("expected 401 query error")
	}
	if _, ok := client.CachedStatus(); ok {
		t.Fatal("401 query error should have expired healthy status cache")
	}
	st, err := client.ProbeStatus(context.Background(), extra, false)
	if err != nil {
		t.Fatalf("re-probe after 401: %v", err)
	}
	if authStatusCalls.Load() != 2 || st.Providers[0].Hosts[0].Status != domain.ForgeHostStatusTokenInvalid {
		t.Fatalf("expected immediate token_invalid re-probe, calls=%d status=%+v", authStatusCalls.Load(), st.Providers[0].Hosts[0])
	}
}

func TestProbeStatusForceIsolatedFromConcurrentBackgroundSuppression(t *testing.T) {
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	bgProbeStarted := make(chan struct{})
	releaseBGProbe := make(chan struct{})
	var authCalls atomic.Int32

	runner := &fakeRunner{
		bins: map[string]string{"gh": "/bin/gh"},
		handler: func(req ExecRequest) ExecResult {
			args := strings.Join(req.Args, " ")
			if req.Binary == "/bin/gh" && strings.Contains(args, "auth status") {
				call := authCalls.Add(1)
				if call == 1 {
					return ExecResult{Stdout: []byte("github.com\n  ✓ Logged in to github.com account kaktusss123 (keyring)\n")}
				}
				if call == 2 {
					close(bgProbeStarted)
					<-releaseBGProbe
				}
				return ExecResult{
					ExitCode: 1,
					Err:      errors.New("exit status 1"),
					Stderr: []byte(strings.Join([]string{
						"github.com",
						"  X Failed to log in to github.com account kaktusss123 (keyring)",
						"  - The token in keyring is invalid.",
						`  - Error: HTTP 502: Bad Gateway (https://api.github.com/)`,
					}, "\n")),
				}
			}
			return ExecResult{Stdout: []byte("gh version 2.106.1\n")}
		},
	}

	client, err := NewClient(
		t.TempDir(),
		WithRunner(runner),
		WithHomeDir(func() (string, error) { return t.TempDir(), nil }),
		WithClock(func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	extra := map[domain.ForgeProvider][]string{domain.ForgeProviderGitHub: {"github.com"}}
	if _, err := client.ProbeStatus(context.Background(), extra, false); err != nil {
		t.Fatalf("initial probe: %v", err)
	}

	// Start a background probe that will hit a 502 and block mid-flight.
	advance(11 * time.Minute)
	type probeRes struct {
		st  domain.NodeForgeStatus
		err error
	}
	bgDone := make(chan probeRes, 1)
	go func() {
		st, pErr := client.ProbeStatus(context.Background(), extra, false)
		bgDone <- probeRes{st: st, err: pErr}
	}()
	<-bgProbeStarted

	// Concurrent manual force=true probe must NOT coalesce with the background probe
	// and must immediately report the real network_error.
	forced, err := client.ProbeStatus(context.Background(), extra, true)
	if err != nil {
		t.Fatalf("forced probe: %v", err)
	}
	if forced.Providers[0].Hosts[0].Status != domain.ForgeHostStatusNetworkError {
		t.Fatalf("forced probe status = %s, want network_error", forced.Providers[0].Hosts[0].Status)
	}

	close(releaseBGProbe)
	bg := <-bgDone
	if bg.err != nil {
		t.Fatalf("background probe: %v", bg.err)
	}
	if got := authCalls.Load(); got != 3 {
		t.Fatalf("expected 3 auth status calls (initial + bg + isolated force), got %d", got)
	}
}

func TestProbeStatusDoesNotProbeUnconfiguredRepoHostsAndScrubsEnv(t *testing.T) {
	t.Setenv("ZAVOD_TEST_INTERNAL", "secret-zavod")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret-aws")
	t.Setenv("MY_APP_API_KEY", "secret-api")
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'core.sshCommand=evil'")

	var probedHosts []string
	var seenEnv []string
	runner := &fakeRunner{
		bins: map[string]string{
			"gh":   "/opt/homebrew/bin/gh",
			"glab": "/opt/homebrew/bin/glab",
		},
		handler: func(req ExecRequest) ExecResult {
			if len(req.Args) >= 4 && req.Args[0] == "auth" && req.Args[1] == "status" && req.Args[2] == "--hostname" {
				probedHosts = append(probedHosts, req.Args[3])
				seenEnv = append([]string(nil), req.Env...)
				return ExecResult{Stdout: []byte(req.Args[3] + "\n  ✓ Logged in to " + req.Args[3] + " as dev\n")}
			}
			return ExecResult{Stdout: []byte("version 1.0.0\n")}
		},
	}

	home := t.TempDir() // Empty config: neither gh nor glab has git.attacker.example configured.
	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return home, nil }))
	if err != nil {
		t.Fatal(err)
	}

	status, err := client.ProbeStatus(context.Background(), map[domain.ForgeProvider][]string{
		domain.ForgeProviderGitLab: {"git.attacker.example"},
	}, true)
	if err != nil {
		t.Fatalf("ProbeStatus: %v", err)
	}

	// Attacker repo host must NEVER be network-probed or auto-trusted.
	for _, h := range probedHosts {
		if h == "git.attacker.example" {
			t.Fatalf("unconfigured repo host %q was network-probed via auth status", h)
		}
	}
	if client.IsTrustedHost(domain.ForgeProviderGitLab, "git.attacker.example") {
		t.Fatal("unconfigured repo host git.attacker.example became trusted")
	}
	var found bool
	for _, h := range status.Providers[1].Hosts {
		if h.Host == "git.attacker.example" {
			found = true
			if h.Status != domain.ForgeHostStatusUnauthenticated || !h.DetectedFromRepos || h.TokenURL == "" {
				t.Fatalf("unexpected unconfigured repo host status: %+v", h)
			}
		}
	}
	if !found {
		t.Fatalf("expected git.attacker.example visible as unauthenticated in UI status: %+v", status.Providers[1].Hosts)
	}

	// Sensitive daemon env vars must be scrubbed from child CLI env.
	for _, entry := range seenEnv {
		for _, forbidden := range []string{"ZAVOD_TEST_INTERNAL=", "AWS_SECRET_ACCESS_KEY=", "MY_APP_API_KEY=", "LD_PRELOAD=", "GIT_CONFIG_PARAMETERS="} {
			if strings.HasPrefix(entry, forbidden) {
				t.Fatalf("forge child env leaked %q", forbidden)
			}
		}
	}
}

func TestGitLabManualPipeline(t *testing.T) {
	for _, tc := range []struct {
		name string
		jobs string
		want domain.ChangeRequestCIState
	}{
		{"clean", "[]", "manual_clean"},
		{"allowed failure", `[{"status":"failed","allow_failure":true}]`, "manual_warning"},
		{"unavailable", "", "manual"},
		{"null", "null", "manual"},
		{"unexpected", "[{}]", "manual"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{
				bins: map[string]string{"glab": "/bin/glab"},
				handler: func(req ExecRequest) ExecResult {
					switch req.Args[len(req.Args)-1] {
					case "projects/org%2Frepo/merge_requests/10":
						return ExecResult{Stdout: []byte(`{"iid":10,"state":"opened","head_pipeline":{"id":42,"project_id":73,"status":"manual","web_url":"https://git.example/org/repo/-/pipelines/42"}}`)}
					case "projects/73/pipelines/42/jobs?scope%5B%5D=failed&per_page=1":
						if tc.jobs == "" {
							return ExecResult{Err: errors.New("unavailable")}
						}
						return ExecResult{Stdout: []byte(tc.jobs)}
					}
					return ExecResult{Err: errors.New("unexpected request")}
				},
			}
			client, err := NewClient(t.TempDir(), WithRunner(runner))
			if err != nil {
				t.Fatal(err)
			}
			client.knownGitLab["git.example"] = struct{}{}
			got, err := client.QueryByNumber(context.Background(), domain.ForgeProviderGitLab, "git.example", "org/repo", 10, false)
			if err != nil || got == nil || got.CIState != tc.want || got.CIRunID != "42" || got.CIURL != "https://git.example/org/repo/-/pipelines/42" {
				t.Fatalf("want %s with pipeline link, got %+v, %v", tc.want, got, err)
			}
		})
	}
}

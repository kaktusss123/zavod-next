package forge

import (
	"context"
	"errors"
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
					Stderr:   []byte(`github.com\n  X Failed to log in to github.com account kaktusss123\n  - Error: Get "https://api.github.com/": proxyconnect tcp: dial tcp: lookup http: no such host`),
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

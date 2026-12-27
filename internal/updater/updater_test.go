package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	commitOld  = "1111111111111111111111111111111111111111"
	commitNew  = "2222222222222222222222222222222222222222"
	commitNext = "3333333333333333333333333333333333333333"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func newInProcessHTTP(handler http.Handler) (*http.Client, string) {
	return &http.Client{
		Transport: handlerRoundTripper{handler: handler},
	}, "https://api.example.test"
}

type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func makeFakeExec(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "zavod-next")
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake exec: %v", err)
	}
	return p
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(t time.Time) *fakeClock {
	return &fakeClock{now: t.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t.UTC()
	c.mu.Unlock()
}

func TestInferChannelAndStableVersion(t *testing.T) {
	t.Parallel()

	cases := []struct {
		version string
		want    domain.UpdateChannel
	}{
		{"edge", domain.UpdateChannelEdge},
		{" edge ", domain.UpdateChannelEdge},
		{"v0.0.0", domain.UpdateChannelStable},
		{"v1.2.3", domain.UpdateChannelStable},
		{"v12.34.56", domain.UpdateChannelStable},
		{"dev", domain.UpdateChannelDev},
		{"", domain.UpdateChannelDev},
		{"1.2.3", domain.UpdateChannelDev},
		{"v1.2", domain.UpdateChannelDev},
		{"v1.2.3.4", domain.UpdateChannelDev},
		{"v01.2.3", domain.UpdateChannelDev},
		{"v1.2.3-rc.1", domain.UpdateChannelDev},
		{"v1.2.3+build.1", domain.UpdateChannelDev},
		{"vNext", domain.UpdateChannelDev},
	}
	for _, tc := range cases {
		if got := InferChannel(tc.version); got != tc.want {
			t.Errorf("InferChannel(%q) = %q, want %q", tc.version, got, tc.want)
		}
	}

	v100, _ := ParseStableVersion("v1.0.0")
	v101, _ := ParseStableVersion("v1.0.1")
	v110, _ := ParseStableVersion("v1.1.0")
	v200, _ := ParseStableVersion("v2.0.0")
	if CompareStableVersions(v100, v100) != 0 {
		t.Fatalf("expected equal versions to compare 0")
	}
	if CompareStableVersions(v101, v100) <= 0 || CompareStableVersions(v110, v101) <= 0 || CompareStableVersions(v200, v110) <= 0 {
		t.Fatalf("expected strictly ascending semver order")
	}
	if CompareStableVersions(v100, v101) >= 0 {
		t.Fatalf("expected downgrade to compare < 0")
	}
}

func TestParseSHA256Sums(t *testing.T) {
	t.Parallel()

	digest := strings.Repeat("ab", 32)
	valid := fmt.Sprintf("%s  zavod-linux-amd64\n%s *zavod-darwin-arm64\n", digest, strings.ToUpper(digest))
	got, err := ParseSHA256Sums([]byte(valid), "zavod-linux-amd64")
	if err != nil || got != digest {
		t.Fatalf("ParseSHA256Sums(linux) = (%q, %v), want (%q, nil)", got, err, digest)
	}
	got, err = ParseSHA256Sums([]byte(valid), "zavod-darwin-arm64")
	if err != nil || got != digest {
		t.Fatalf("ParseSHA256Sums(darwin) = (%q, %v), want (%q, nil)", got, err, digest)
	}

	if _, err := ParseSHA256Sums([]byte(valid), "zavod-missing"); err == nil {
		t.Fatalf("expected error for missing asset")
	}
	dup := fmt.Sprintf("%s  zavod-linux-amd64\n%s  zavod-linux-amd64\n", digest, digest)
	if _, err := ParseSHA256Sums([]byte(dup), "zavod-linux-amd64"); err == nil {
		t.Fatalf("expected error for duplicate entries")
	}
	bad := "not-a-sha  zavod-linux-amd64\n"
	if _, err := ParseSHA256Sums([]byte(bad), "zavod-linux-amd64"); err == nil {
		t.Fatalf("expected error for malformed digest")
	}
}

func TestNextScheduledCheckAlignment(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+3", 3*3600)
	cases := []struct {
		in   time.Time
		want time.Time
	}{
		{
			time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
			time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC),
		},
		{
			time.Date(2026, 6, 1, 12, 0, 1, 0, time.UTC),
			time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC),
		},
		{
			time.Date(2026, 6, 1, 12, 29, 59, 999999999, time.UTC),
			time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC),
		},
		{
			time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC),
			time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC),
		},
		{
			time.Date(2026, 6, 1, 15, 14, 22, 0, loc), // 12:14:22 UTC
			time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC),
		},
		{
			time.Date(2026, 6, 1, 23, 45, 0, 0, time.UTC),
			time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
		},
	}
	for _, tc := range cases {
		if got := NextScheduledCheck(tc.in); !got.Equal(tc.want) {
			t.Errorf("NextScheduledCheck(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestEdgeChannelCheckETagAndTokenRouting(t *testing.T) {
	t.Parallel()

	var (
		releaseReqs   atomic.Int32
		metaReqs      atomic.Int32
		lastAuthHdr   atomic.Value
		lastAcceptHdr atomic.Value
		lastAssetPath atomic.Value
	)
	lastAuthHdr.Store("")
	lastAcceptHdr.Store("")
	lastAssetPath.Store("")

	var srvURL string
	httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/repo/releases/tags/edge":
			releaseReqs.Add(1)
			if r.Header.Get("If-None-Match") == `"etag-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"etag-v1"`)
			w.Header().Set("Content-Type", "application/json")
			pub := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName:     "edge",
				HTMLURL:     "https://github.com/org/repo/releases/tag/edge",
				Prerelease:  true,
				PublishedAt: &pub,
				Assets: []githubAsset{
					{Name: "release-meta.json", URL: srvURL + "/api/assets/meta", BrowserDownloadURL: srvURL + "/browser/meta"},
					{Name: "SHA256SUMS", URL: srvURL + "/api/assets/sums", BrowserDownloadURL: srvURL + "/browser/sums"},
					{Name: "zavod-linux-amd64", URL: srvURL + "/api/assets/bin", BrowserDownloadURL: srvURL + "/browser/bin", Size: 16},
				},
			})
		case "/api/assets/meta", "/browser/meta":
			metaReqs.Add(1)
			lastAssetPath.Store(r.URL.Path)
			lastAuthHdr.Store(r.Header.Get("Authorization"))
			lastAcceptHdr.Store(r.Header.Get("Accept"))
			_ = json.NewEncoder(w).Encode(releaseMeta{
				Tag:     "edge",
				Version: "edge",
				Commit:  commitNew,
				BuiltAt: "2026-06-01T12:00:00Z",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	srvURL = baseURL

	execPath := makeFakeExec(t, "old-binary")
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 10, 0, 0, time.UTC))

	// 1. Unauthenticated uses browser_download_url, detects new commit, caches ETag on 2nd check.
	svc := New(Config{
		Repo:       "org/repo",
		APIBaseURL: srvURL,
		ExecPath:   execPath,
		Current: domain.UpdateBuildInfo{
			Version: "edge",
			Commit:  commitOld,
			OS:      "linux",
			Arch:    "amd64",
		},
		HTTPClient:    httpClient,
		TokenResolver: func(context.Context) string { return "" },
		ActivityFunc: func(context.Context) (domain.UpdateActivity, error) {
			return domain.UpdateActivity{RunningSessions: 2, WaitingInputSessions: 1}, nil
		},
		Clock:             clock.Now,
		InitialCheckDelay: -1,
	})
	defer func() { _ = svc.Close() }()

	initialNext := *mustStatus(t, svc).NextCheckAt
	wantNext := time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC)
	if !initialNext.Equal(wantNext) {
		t.Fatalf("initial NextCheckAt = %v, want %v", initialNext, wantNext)
	}

	st, err := svc.CheckForUpdates(context.Background())
	if err != nil {
		t.Fatalf("CheckForUpdates 1: %v", err)
	}
	if st.Channel != domain.UpdateChannelEdge || st.State != domain.UpdateStateAvailable || !st.CanSelfUpdate {
		t.Fatalf("status 1 = %+v", st)
	}
	if st.Available == nil || st.Available.Commit != commitNew || st.Available.Tag != "edge" {
		t.Fatalf("available 1 = %+v", st.Available)
	}
	if st.Activity.RunningSessions != 2 || st.Activity.WaitingInputSessions != 1 {
		t.Fatalf("activity 1 = %+v", st.Activity)
	}
	if gotPath := lastAssetPath.Load().(string); gotPath != "/browser/meta" {
		t.Fatalf("unauthenticated asset path = %q, want /browser/meta", gotPath)
	}
	if gotAuth := lastAuthHdr.Load().(string); gotAuth != "" {
		t.Fatalf("unauthenticated Authorization = %q, want empty", gotAuth)
	}
	if st.NextCheckAt == nil || !st.NextCheckAt.Equal(wantNext) {
		t.Fatalf("CheckForUpdates altered NextCheckAt: got %v, want %v", st.NextCheckAt, wantNext)
	}

	// 2nd check hits ETag 304 and MUST NOT re-download release-meta.json.
	clock.Set(time.Date(2026, 6, 1, 12, 20, 0, 0, time.UTC))
	st2, err := svc.CheckForUpdates(context.Background())
	if err != nil {
		t.Fatalf("CheckForUpdates 2: %v", err)
	}
	if st2.State != domain.UpdateStateAvailable || st2.Available == nil || st2.Available.Commit != commitNew {
		t.Fatalf("status 2 after 304 = %+v", st2)
	}
	if releaseReqs.Load() != 2 {
		t.Fatalf("releaseReqs = %d, want 2", releaseReqs.Load())
	}
	if metaReqs.Load() != 1 {
		t.Fatalf("metaReqs = %d, want 1 (304 must preserve cached release-meta)", metaReqs.Load())
	}
	if st2.NextCheckAt == nil || !st2.NextCheckAt.Equal(wantNext) {
		t.Fatalf("CheckForUpdates 2 altered NextCheckAt: got %v, want %v", st2.NextCheckAt, wantNext)
	}

	// 2. Authenticated uses API asset URL with Bearer token and application/octet-stream.
	svcAuth := New(Config{
		Repo:       "org/repo",
		APIBaseURL: srvURL,
		ExecPath:   execPath,
		Current: domain.UpdateBuildInfo{
			Version: "edge",
			Commit:  commitNew, // Already up to date!
			OS:      "linux",
			Arch:    "amd64",
		},
		HTTPClient:        httpClient,
		TokenResolver:     func(context.Context) string { return "secret-tok" },
		Clock:             clock.Now,
		InitialCheckDelay: -1,
	})
	defer func() { _ = svcAuth.Close() }()

	stAuth, err := svcAuth.CheckForUpdates(context.Background())
	if err != nil {
		t.Fatalf("CheckForUpdates auth: %v", err)
	}
	if stAuth.State != domain.UpdateStateIdle || stAuth.Available != nil {
		t.Fatalf("same-commit edge status = %+v, want idle with nil available", stAuth)
	}
	if gotPath := lastAssetPath.Load().(string); gotPath != "/api/assets/meta" {
		t.Fatalf("authenticated asset path = %q, want /api/assets/meta", gotPath)
	}
	if gotAuth := lastAuthHdr.Load().(string); gotAuth != "Bearer secret-tok" {
		t.Fatalf("authenticated Authorization = %q, want Bearer secret-tok", gotAuth)
	}
	if gotAccept := lastAcceptHdr.Load().(string); gotAccept != "application/octet-stream" {
		t.Fatalf("authenticated Accept = %q, want application/octet-stream", gotAccept)
	}
}

func TestStableChannelSemverAndPrereleaseRejection(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		relResp githubRelease
		metaVal releaseMeta
	)

	var srvURL string
	httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		rel := relResp
		meta := metaVal
		mu.Unlock()

		switch r.URL.Path {
		case "/repos/org/repo/releases/latest":
			_ = json.NewEncoder(w).Encode(rel)
		case "/meta":
			_ = json.NewEncoder(w).Encode(meta)
		default:
			http.NotFound(w, r)
		}
	}))
	srvURL = baseURL

	setRelease := func(tag string, draft, prerelease bool) {
		mu.Lock()
		relResp = githubRelease{
			TagName:    tag,
			Draft:      draft,
			Prerelease: prerelease,
			Assets: []githubAsset{
				{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta"},
				{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
				{Name: "zavod-darwin-arm64", BrowserDownloadURL: srvURL + "/bin"},
			},
		}
		metaVal = releaseMeta{Tag: tag, Version: tag, Commit: commitNew}
		mu.Unlock()
	}

	execPath := makeFakeExec(t, "stable-bin")
	newStable := func(ver string) *Service {
		s := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   execPath,
			Current: domain.UpdateBuildInfo{
				Version: ver,
				Commit:  commitOld,
				OS:      "darwin",
				Arch:    "arm64",
			},
			HTTPClient:        httpClient,
			TokenResolver:     func(context.Context) string { return "" },
			InitialCheckDelay: -1,
		})
		t.Cleanup(func() { _ = s.Close() })
		return s
	}

	// Higher version -> available.
	setRelease("v1.3.0", false, false)
	st, err := newStable("v1.2.3").CheckForUpdates(context.Background())
	if err != nil || st.State != domain.UpdateStateAvailable || st.Available == nil || st.Available.Tag != "v1.3.0" {
		t.Fatalf("upgrade check = (%+v, %v), want available v1.3.0", st, err)
	}

	// Equal version -> idle (not available).
	setRelease("v1.2.3", false, false)
	st, err = newStable("v1.2.3").CheckForUpdates(context.Background())
	if err != nil || st.State != domain.UpdateStateIdle || st.Available != nil {
		t.Fatalf("equal check = (%+v, %v), want idle", st, err)
	}

	// Lower version (downgrade) -> idle (not available).
	setRelease("v1.2.2", false, false)
	st, err = newStable("v1.2.3").CheckForUpdates(context.Background())
	if err != nil || st.State != domain.UpdateStateIdle || st.Available != nil {
		t.Fatalf("downgrade check = (%+v, %v), want idle", st, err)
	}

	// Prerelease flag -> rejected (error, not available).
	setRelease("v1.4.0", false, true)
	st, err = newStable("v1.2.3").CheckForUpdates(context.Background())
	if err != nil || st.State != domain.UpdateStateError || st.Available != nil {
		t.Fatalf("prerelease check = (%+v, %v), want error", st, err)
	}

	// Prerelease suffix tag with no valid stable fallback -> rejected.
	setRelease("v1.4.0-rc.1", false, false)
	st, err = newStable("v1.2.3").CheckForUpdates(context.Background())
	if err != nil || st.State != domain.UpdateStateError || st.Available != nil {
		t.Fatalf("rc-tag check = (%+v, %v), want error", st, err)
	}
}

func TestStableFallbackChecksAllReleasePages(t *testing.T) {
	t.Parallel()
	client, base := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "api.example.test" || r.URL.Path != "/repos/org/repo/releases" || r.Header.Get("Authorization") != "Bearer test" {
			t.Errorf("unexpected release request to %s", r.URL)
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("page") {
		case "", "1":
			w.Header().Set("Link", `<https://api.example.test/repos/org/repo/releases?page=2>; rel="next"`)
			_, _ = io.WriteString(w, `[{"tag_name":"v3.0.0","prerelease":true},{"tag_name":"v1.9.8"}]`)
		case "2":
			w.Header().Set("Link", `<https://api.example.test/repos/org/repo/releases?page=3>; rel="next"`)
			_, _ = io.WriteString(w, `[{"tag_name":"v1.10.0"}]`)
		case "3":
			_, _ = io.WriteString(w, `[{"tag_name":"v1.9.9"},{"tag_name":"v2.0.0","draft":true}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	g := githubClient{apiBaseURL: base, repo: "org/repo", metaClient: client}
	got, found, err := g.findLatestStableFromList(t.Context(), "test")
	if err != nil || !found || got.TagName != "v1.10.0" {
		t.Fatalf("stable fallback = %q, %v, %v", got.TagName, found, err)
	}
}

func TestStableChannelFallsBackToReleaseListWhenLatestIsPrereleaseTag(t *testing.T) {
	t.Parallel()

	var srvURL string
	var listCalls atomic.Int32
	var listFailStatus atomic.Int32
	var lastIfNoneMatch atomic.Value
	lastIfNoneMatch.Store("")
	httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/repo/releases/latest":
			lastIfNoneMatch.Store(r.Header.Get("If-None-Match"))
			// Simulate a hyphenated prerelease tag published with prerelease=false.
			w.Header().Set("ETag", `"etag-rc1"`)
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName:    "v1.4.0-rc.1",
				Draft:      false,
				Prerelease: false,
				Assets: []githubAsset{
					{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta-rc"},
				},
			})
		case "/repos/org/repo/releases":
			listCalls.Add(1)
			if code := int(listFailStatus.Load()); code != 0 {
				w.WriteHeader(code)
				return
			}
			_ = json.NewEncoder(w).Encode([]githubRelease{
				{
					TagName:    "edge",
					Prerelease: true,
					Assets:     []githubAsset{{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta-edge"}},
				},
				{
					TagName:    "v1.4.0-rc.1",
					Prerelease: false,
					Assets:     []githubAsset{{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta-rc"}},
				},
				{
					TagName:    "v1.5.0",
					Draft:      true,
					Prerelease: false,
					Assets:     []githubAsset{{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta-draft"}},
				},
				{
					TagName:    "v1.2.9",
					Prerelease: false,
					Assets:     []githubAsset{{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta-129"}},
				},
				{
					TagName:    "v1.3.0",
					Prerelease: false,
					Assets: []githubAsset{
						{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta-130"},
						{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums-130"},
						{Name: "zavod-darwin-arm64", BrowserDownloadURL: srvURL + "/bin-130"},
					},
				},
			})
		case "/meta-130":
			_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "v1.3.0", Version: "v1.3.0", Commit: commitNew})
		default:
			http.NotFound(w, r)
		}
	}))
	srvURL = baseURL

	execPath := makeFakeExec(t, "stable-bin")
	newStable := func(ver string) *Service {
		s := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   execPath,
			Current: domain.UpdateBuildInfo{
				Version: ver,
				Commit:  commitOld,
				OS:      "darwin",
				Arch:    "arm64",
			},
			HTTPClient:        httpClient,
			TokenResolver:     func(context.Context) string { return "" },
			InitialCheckDelay: -1,
		})
		t.Cleanup(func() { _ = s.Close() })
		return s
	}

	// Older stable node discovers v1.3.0 despite v1.4.0-rc.1 sitting at /releases/latest.
	svc123 := newStable("v1.2.3")
	st, err := svc123.CheckForUpdates(context.Background())
	if err != nil || st.State != domain.UpdateStateAvailable || st.Available == nil || st.Available.Tag != "v1.3.0" {
		t.Fatalf("fallback upgrade check = (%+v, %v), want available v1.3.0", st, err)
	}
	if listCalls.Load() != 1 {
		t.Fatalf("listCalls = %d, want 1", listCalls.Load())
	}

	// Second check on the same service must NOT send stale /releases/latest ETag ("etag-rc1").
	st2, err := svc123.CheckForUpdates(context.Background())
	if err != nil || st2.State != domain.UpdateStateAvailable || st2.Available == nil || st2.Available.Tag != "v1.3.0" {
		t.Fatalf("second fallback check = (%+v, %v), want available v1.3.0", st2, err)
	}
	if got := lastIfNoneMatch.Load().(string); got != "" {
		t.Fatalf("second check sent If-None-Match = %q, want empty after fallback", got)
	}
	if listCalls.Load() != 2 {
		t.Fatalf("listCalls after second check = %d, want 2", listCalls.Load())
	}

	// Already on v1.3.0 -> stays idle (no error state).
	stSame, err := newStable("v1.3.0").CheckForUpdates(context.Background())
	if err != nil || stSame.State != domain.UpdateStateIdle || stSame.Available != nil {
		t.Fatalf("fallback same-version check = (%+v, %v), want idle", stSame, err)
	}

	// Non-404 error from /releases fallback surfaces directly instead of being masked.
	listFailStatus.Store(http.StatusInternalServerError)
	stErr, err := newStable("v1.2.3").CheckForUpdates(context.Background())
	if err != nil || stErr.State != domain.UpdateStateError || !strings.Contains(stErr.LastError, "HTTP 500") {
		t.Fatalf("fallback HTTP 500 check = (%+v, %v), want error mentioning HTTP 500", stErr, err)
	}
}

func TestScheduleSleepWakeCatchupAndForceCheckPreservesSchedule(t *testing.T) {
	t.Parallel()

	var reqCount atomic.Int32
	var srvURL string
	httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/repo/releases/tags/edge":
			reqCount.Add(1)
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "edge",
				Assets: []githubAsset{
					{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta"},
					{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
					{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/bin"},
				},
			})
		case "/meta":
			_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitOld})
		}
	}))
	srvURL = baseURL

	clock := newFakeClock(time.Date(2026, 6, 1, 12, 10, 0, 0, time.UTC))
	svc := New(Config{
		Repo:       "org/repo",
		APIBaseURL: srvURL,
		ExecPath:   makeFakeExec(t, "bin"),
		Current: domain.UpdateBuildInfo{
			Version: "edge",
			Commit:  commitOld,
			OS:      "linux",
			Arch:    "amd64",
		},
		HTTPClient:        httpClient,
		TokenResolver:     func(context.Context) string { return "" },
		Clock:             clock.Now,
		PollInterval:      10 * time.Millisecond,
		InitialCheckDelay: 10 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)
	defer func() { _ = svc.Close() }()

	// Wait for the one-shot initial check without shifting nextCheckAt (12:30:00Z).
	waitUntil(t, 2*time.Second, func() bool { return reqCount.Load() >= 1 })
	st := mustStatus(t, svc)
	want1230 := time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC)
	if st.NextCheckAt == nil || !st.NextCheckAt.Equal(want1230) {
		t.Fatalf("after initial check NextCheckAt = %v, want %v", st.NextCheckAt, want1230)
	}

	// Manual force check at 12:25:00Z MUST NOT alter NextCheckAt.
	clock.Set(time.Date(2026, 6, 1, 12, 25, 0, 0, time.UTC))
	if _, err := svc.CheckForUpdates(ctx); err != nil {
		t.Fatalf("CheckForUpdates: %v", err)
	}
	st = mustStatus(t, svc)
	if st.NextCheckAt == nil || !st.NextCheckAt.Equal(want1230) {
		t.Fatalf("after force check NextCheckAt = %v, want %v", st.NextCheckAt, want1230)
	}
	beforeWake := reqCount.Load()

	// Simulate laptop sleep from 12:25Z to 14:12Z -> immediate catch-up check,
	// and NextCheckAt snaps cleanly to 14:30:00Z!
	clock.Set(time.Date(2026, 6, 1, 14, 12, 0, 0, time.UTC))
	waitUntil(t, 2*time.Second, func() bool { return reqCount.Load() > beforeWake })

	st = mustStatus(t, svc)
	want1430 := time.Date(2026, 6, 1, 14, 30, 0, 0, time.UTC)
	if st.NextCheckAt == nil || !st.NextCheckAt.Equal(want1430) {
		t.Fatalf("after sleep-wake NextCheckAt = %v, want %v", st.NextCheckAt, want1430)
	}
}

func TestSingleFlightCheckDeduplication(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	var reqCount atomic.Int32
	var srvURL string
	httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/repo/releases/tags/edge":
			reqCount.Add(1)
			<-gate
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "edge",
				Assets: []githubAsset{
					{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta"},
					{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
					{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/bin"},
				},
			})
		case "/meta":
			_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNew})
		}
	}))
	srvURL = baseURL

	svc := New(Config{
		Repo:       "org/repo",
		APIBaseURL: srvURL,
		ExecPath:   makeFakeExec(t, "bin"),
		Current: domain.UpdateBuildInfo{
			Version: "edge",
			Commit:  commitOld,
			OS:      "linux",
			Arch:    "amd64",
		},
		HTTPClient:        httpClient,
		TokenResolver:     func(context.Context) string { return "" },
		InitialCheckDelay: -1,
	})
	defer func() { _ = svc.Close() }()

	var wg sync.WaitGroup
	results := make([]domain.NodeUpdateStatus, 5)
	errs := make([]error, 5)
	for i := range 5 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = svc.CheckForUpdates(context.Background())
		}(i)
	}

	waitUntil(t, 2*time.Second, func() bool { return reqCount.Load() == 1 })
	close(gate)
	wg.Wait()

	if reqCount.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream request for 5 concurrent CheckForUpdates calls, got %d", reqCount.Load())
	}
	for i := range 5 {
		if errs[i] != nil || results[i].State != domain.UpdateStateAvailable {
			t.Fatalf("caller %d got (%+v, %v), want available", i, results[i], errs[i])
		}
	}
}

func TestSelfUpdateCapabilityChecks(t *testing.T) {
	t.Parallel()

	// 1. Dev build
	devSvc := New(Config{
		ExecPath: makeFakeExec(t, "dev"),
		Current:  domain.UpdateBuildInfo{Version: "dev", Commit: "unknown", OS: "linux", Arch: "amd64"},
	})
	defer func() { _ = devSvc.Close() }()
	st := mustStatus(t, devSvc)
	if st.CanSelfUpdate || st.DisabledReason != "dev_build" || st.Channel != domain.UpdateChannelDev {
		t.Fatalf("dev status = %+v", st)
	}
	if _, err := devSvc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("ApplyUpdate on dev err = %v, want ErrBadRequest", err)
	}
	if _, err := devSvc.SetUpdateChannel(context.Background(), domain.UpdateChannelStable); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("SetUpdateChannel on dev err = %v, want ErrBadRequest", err)
	}

	// 2. Unsupported platform
	platSvc := New(Config{
		ExecPath: makeFakeExec(t, "bin"),
		Current:  domain.UpdateBuildInfo{Version: "edge", Commit: commitOld, OS: "freebsd", Arch: "amd64"},
	})
	defer func() { _ = platSvc.Close() }()
	if st := mustStatus(t, platSvc); st.CanSelfUpdate || st.DisabledReason != "unsupported_platform" {
		t.Fatalf("unsupported platform status = %+v", st)
	}

	// 3. Symlink binary
	dir := t.TempDir()
	realBin := filepath.Join(dir, "real")
	if err := os.WriteFile(realBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkBin := filepath.Join(dir, "link")
	if err := os.Symlink(realBin, linkBin); err != nil {
		t.Fatal(err)
	}
	symSvc := New(Config{
		ExecPath: linkBin,
		Current:  domain.UpdateBuildInfo{Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64"},
	})
	defer func() { _ = symSvc.Close() }()
	if st := mustStatus(t, symSvc); st.CanSelfUpdate || st.DisabledReason != "exec_is_symlink" {
		t.Fatalf("symlink status = %+v", st)
	}
}

func TestApplyUpdateSuccessSHA256MismatchVerifierMismatchAndLockContention(t *testing.T) {
	t.Parallel()

	binBytes := []byte("#!/bin/sh\necho new-binary-payload\n")
	goodSHA := sha256Hex(binBytes)
	badSHA := strings.Repeat("0", 64)

	var (
		mu       sync.Mutex
		sumsBody = fmt.Sprintf("%s  zavod-linux-amd64\n", goodSHA)
	)
	var srvURL string
	httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sums := sumsBody
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/org/repo/releases/tags/edge":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "edge",
				Assets: []githubAsset{
					{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta"},
					{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
					{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/bin", Size: int64(len(binBytes))},
				},
			})
		case "/meta":
			_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNew})
		case "/sums":
			_, _ = w.Write([]byte(sums))
		case "/bin":
			_, _ = w.Write(binBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	srvURL = baseURL

	t.Run("success stages verifies and hands off RestartPlan", func(t *testing.T) {
		execPath := makeFakeExec(t, "old-bin")
		planCh := make(chan *RestartPlan, 1)
		var verifiedStagedPath string

		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   execPath,
			Current: domain.UpdateBuildInfo{
				Version: "edge",
				Commit:  commitOld,
				OS:      "linux",
				Arch:    "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "" },
			BinaryVerifier: func(_ context.Context, stagedPath, expectedCommit string) error {
				verifiedStagedPath = stagedPath
				if expectedCommit != commitNew {
					return fmt.Errorf("unexpected commit %q", expectedCommit)
				}
				fi, err := os.Stat(stagedPath)
				if err != nil {
					return err
				}
				if fi.Mode().Perm()&0o111 == 0 {
					return fmt.Errorf("staged binary not executable: %v", fi.Mode())
				}
				return nil
			},
			OnRestartReady: func(_ context.Context, plan *RestartPlan) error {
				planCh <- plan
				return nil
			},
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		defer func() { _ = svc.Close() }()

		sub, err := svc.SubscribeUpdates(context.Background())
		if err != nil {
			t.Fatalf("SubscribeUpdates: %v", err)
		}
		defer sub.Close()

		if _, err := svc.CheckForUpdates(context.Background()); err != nil {
			t.Fatalf("CheckForUpdates: %v", err)
		}
		applyStatus, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{})
		if err != nil {
			t.Fatalf("ApplyUpdate: %v", err)
		}
		if applyStatus.State != domain.UpdateStateDownloading {
			t.Fatalf("ApplyUpdate immediate state = %q, want downloading", applyStatus.State)
		}

		// Concurrent ApplyUpdate must fail with ErrConflict.
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("concurrent ApplyUpdate err = %v, want ErrConflict", err)
		}

		var plan *RestartPlan
		select {
		case plan = <-planCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for OnRestartReady")
		}
		defer plan.Cleanup()

		if plan.ExecPath != execPath || plan.StagedPath != verifiedStagedPath || plan.TargetRelease.Commit != commitNew {
			t.Fatalf("unexpected RestartPlan: %+v", plan)
		}
		if st := mustStatus(t, svc); st.State != domain.UpdateStateRestarting {
			t.Fatalf("final status = %+v, want restarting", st)
		}
		// Ensure subscriber saw restarting state.
		sawRestarting := false
		deadline := time.After(2 * time.Second)
		for !sawRestarting {
			select {
			case ev := <-sub.Events():
				if ev.State == domain.UpdateStateRestarting {
					sawRestarting = true
				}
			case <-deadline:
				t.Fatalf("subscriber never observed restarting transition")
			}
		}
	})

	t.Run("SHA-256 mismatch transitions to error and cleans up staging", func(t *testing.T) {
		mu.Lock()
		sumsBody = fmt.Sprintf("%s  zavod-linux-amd64\n", badSHA)
		mu.Unlock()
		defer func() {
			mu.Lock()
			sumsBody = fmt.Sprintf("%s  zavod-linux-amd64\n", goodSHA)
			mu.Unlock()
		}()

		execPath := makeFakeExec(t, "old-bin")
		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   execPath,
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:         httpClient,
			TokenResolver:      func(context.Context) string { return "" },
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		defer func() { _ = svc.Close() }()

		if _, err := svc.CheckForUpdates(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return mustStatus(t, svc).State == domain.UpdateStateError
		})
		st := mustStatus(t, svc)
		if !strings.Contains(st.LastError, "SHA-256 mismatch") {
			t.Fatalf("LastError = %q, want SHA-256 mismatch", st.LastError)
		}
		if st.Available == nil {
			t.Fatalf("Available should be preserved on apply error for retry")
		}
		// Verify staging dir was cleaned up.
		entries, _ := filepath.Glob(filepath.Join(filepath.Dir(execPath), ".zavod-update.*"))
		if len(entries) != 0 {
			t.Fatalf("leftover staging dirs: %v", entries)
		}
	})

	t.Run("version --json commit mismatch fails cleanly", func(t *testing.T) {
		execPath := makeFakeExec(t, "old-bin")
		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   execPath,
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "" },
			BinaryVerifier: func(_ context.Context, _, _ string) error {
				return errors.New("staged binary commit mismatch")
			},
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		defer func() { _ = svc.Close() }()

		if _, err := svc.CheckForUpdates(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return mustStatus(t, svc).State == domain.UpdateStateError
		})
		if st := mustStatus(t, svc); !strings.Contains(st.LastError, "commit mismatch") {
			t.Fatalf("LastError = %q, want commit mismatch", st.LastError)
		}
	})

	t.Run("cross-process flock contention fails apply cleanly", func(t *testing.T) {
		execPath := makeFakeExec(t, "old-bin")
		lockPath := execPath + ".update.lock"
		heldLock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = syscall.Flock(int(heldLock.Fd()), syscall.LOCK_UN)
			_ = heldLock.Close()
		}()
		if err := syscall.Flock(int(heldLock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}

		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   execPath,
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:         httpClient,
			TokenResolver:      func(context.Context) string { return "" },
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		defer func() { _ = svc.Close() }()

		if _, err := svc.CheckForUpdates(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return mustStatus(t, svc).State == domain.UpdateStateError
		})
		if st := mustStatus(t, svc); !strings.Contains(st.LastError, "already in progress") {
			t.Fatalf("LastError = %q, want flock contention message", st.LastError)
		}
	})
}

func TestFinalizeSwapAndExecBackupAndRollback(t *testing.T) {
	t.Parallel()

	t.Run("backs up previous binary, swaps staged binary, cleans stage, and execs", func(t *testing.T) {
		dir := t.TempDir()
		execPath := filepath.Join(dir, "zavod-next")
		if err := os.WriteFile(execPath, []byte("OLD-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		stageDir, err := os.MkdirTemp(dir, ".zavod-update.*")
		if err != nil {
			t.Fatal(err)
		}
		stagedPath := filepath.Join(stageDir, "zavod-linux-amd64")
		if err := os.WriteFile(stagedPath, []byte("NEW-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		lockFile, err := acquireUpdateLock(execPath)
		if err != nil {
			t.Fatal(err)
		}
		plan := &RestartPlan{
			ExecPath:   execPath,
			StagedPath: stagedPath,
			StageDir:   stageDir,
			BackupPath: execPath + ".prev",
			lockFile:   lockFile,
		}

		var gotArgv0 string
		var gotArgs []string
		err = finalizeSwapAndExecWith(plan, []string{"zavod", "serve"}, []string{"FOO=bar"}, func(argv0 string, argv []string, _ []string) error {
			gotArgv0 = argv0
			gotArgs = argv
			// Lock must stay held through the exec boundary so no competing updater can race
			// before the kernel atomically closes the O_CLOEXEC descriptor on real exec.
			probe, lErr := acquireUpdateLock(execPath)
			if !errors.Is(lErr, domain.ErrConflict) {
				if probe != nil {
					_ = syscall.Flock(int(probe.Fd()), syscall.LOCK_UN)
					_ = probe.Close()
				}
				return fmt.Errorf("expected lock held during exec (ErrConflict), got err=%w", lErr)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("finalizeSwapAndExecWith: %v", err)
		}
		if gotArgv0 != execPath || len(gotArgs) != 2 || gotArgs[1] != "serve" {
			t.Fatalf("exec args = (%q, %v)", gotArgv0, gotArgs)
		}
		// Deferred cleanup releases the lock when execFn returns.
		probeAfter, lErr := acquireUpdateLock(execPath)
		if lErr != nil {
			t.Fatalf("expected lock released after finalizeSwapAndExecWith returned: %v", lErr)
		}
		_ = syscall.Flock(int(probeAfter.Fd()), syscall.LOCK_UN)
		_ = probeAfter.Close()
		cur, _ := os.ReadFile(execPath)
		prev, _ := os.ReadFile(execPath + ".prev")
		if string(cur) != "NEW-BIN" || string(prev) != "OLD-BIN" {
			t.Fatalf("cur=%q prev=%q, want NEW-BIN / OLD-BIN", cur, prev)
		}
		if _, err := os.Stat(stageDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected stageDir removed, stat err = %v", err)
		}
	})

	t.Run("restores backup binary and holds lock across rollback and retry exec", func(t *testing.T) {
		dir := t.TempDir()
		execPath := filepath.Join(dir, "zavod-next")
		if err := os.WriteFile(execPath, []byte("OLD-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		stageDir, err := os.MkdirTemp(dir, ".zavod-update.*")
		if err != nil {
			t.Fatal(err)
		}
		stagedPath := filepath.Join(stageDir, "zavod-darwin-arm64")
		if err := os.WriteFile(stagedPath, []byte("BAD-NEW-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		lockFile, err := acquireUpdateLock(execPath)
		if err != nil {
			t.Fatal(err)
		}
		plan := &RestartPlan{
			ExecPath:   execPath,
			StagedPath: stagedPath,
			StageDir:   stageDir,
			BackupPath: execPath + ".prev",
			lockFile:   lockFile,
		}

		calls := 0
		var seenContents []string
		err = finalizeSwapAndExecWith(plan, []string{"zavod", "serve"}, nil, func(argv0 string, _ []string, _ []string) error {
			calls++
			// Lock must remain held on both initial exec and post-rollback retry exec.
			if probe, lErr := acquireUpdateLock(execPath); !errors.Is(lErr, domain.ErrConflict) {
				if probe != nil {
					_ = syscall.Flock(int(probe.Fd()), syscall.LOCK_UN)
					_ = probe.Close()
				}
				return fmt.Errorf("call %d: expected lock held across exec/rollback, got err=%w", calls, lErr)
			}
			b, rErr := os.ReadFile(argv0)
			if rErr != nil {
				return rErr
			}
			seenContents = append(seenContents, string(b))
			if calls == 1 {
				return errors.New("ENOEXEC bad binary")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("expected rollback retry to succeed, got %v", err)
		}
		if calls != 2 {
			t.Fatalf("exec calls = %d, want 2", calls)
		}
		if seenContents[0] != "BAD-NEW-BIN" || seenContents[1] != "OLD-BIN" {
			t.Fatalf("seen exec binaries = %v, want [BAD-NEW-BIN OLD-BIN]", seenContents)
		}
		probeAfter, lErr := acquireUpdateLock(execPath)
		if lErr != nil {
			t.Fatalf("expected lock released after rollback retry returned: %v", lErr)
		}
		_ = syscall.Flock(int(probeAfter.Fd()), syscall.LOCK_UN)
		_ = probeAfter.Close()
		cur, _ := os.ReadFile(execPath)
		prev, _ := os.ReadFile(execPath + ".prev")
		if string(cur) != "OLD-BIN" || string(prev) != "OLD-BIN" {
			t.Fatalf("after rollback cur=%q prev=%q, want OLD-BIN / OLD-BIN", cur, prev)
		}
	})

	t.Run("releases lock when both exec and rollback retry fail", func(t *testing.T) {
		dir := t.TempDir()
		execPath := filepath.Join(dir, "zavod-next")
		if err := os.WriteFile(execPath, []byte("OLD-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		stageDir, err := os.MkdirTemp(dir, ".zavod-update.*")
		if err != nil {
			t.Fatal(err)
		}
		stagedPath := filepath.Join(stageDir, "zavod-linux-amd64")
		if err := os.WriteFile(stagedPath, []byte("BAD-NEW-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		lockFile, err := acquireUpdateLock(execPath)
		if err != nil {
			t.Fatal(err)
		}
		plan := &RestartPlan{
			ExecPath:   execPath,
			StagedPath: stagedPath,
			StageDir:   stageDir,
			BackupPath: execPath + ".prev",
			lockFile:   lockFile,
		}

		err = finalizeSwapAndExecWith(plan, []string{"zavod", "serve"}, nil, func(string, []string, []string) error {
			return errors.New("ENOEXEC")
		})
		if err == nil || !strings.Contains(err.Error(), "rollback exec failed") {
			t.Fatalf("expected rollback exec failure, got %v", err)
		}
		probeAfter, lErr := acquireUpdateLock(execPath)
		if lErr != nil {
			t.Fatalf("expected lock released after failed rollback: %v", lErr)
		}
		_ = syscall.Flock(int(probeAfter.Fd()), syscall.LOCK_UN)
		_ = probeAfter.Close()
		cur, _ := os.ReadFile(execPath)
		if string(cur) != "OLD-BIN" {
			t.Fatalf("after failed rollback cur=%q, want OLD-BIN", cur)
		}
	})
}

func TestFinalizeSwapAndExecRealExecReleasesLockViaCloseOnExec(t *testing.T) {
	mode := os.Getenv("ZAVOD_TEST_REAL_EXEC_MODE")
	switch mode {
	case "run":
		execPath := os.Getenv("ZAVOD_TEST_REAL_EXEC_PATH")
		stagedPath := os.Getenv("ZAVOD_TEST_REAL_EXEC_STAGED")
		stageDir := os.Getenv("ZAVOD_TEST_REAL_EXEC_STAGE_DIR")
		lockFile, err := acquireUpdateLock(execPath)
		if err != nil {
			t.Fatalf("helper acquireUpdateLock: %v", err)
		}
		if probe, lErr := acquireUpdateLock(execPath); !errors.Is(lErr, domain.ErrConflict) {
			if probe != nil {
				_ = probe.Close()
			}
			t.Fatalf("expected conflict while lock held before real exec, got %v", lErr)
		}
		plan := &RestartPlan{
			ExecPath:   execPath,
			StagedPath: stagedPath,
			StageDir:   stageDir,
			BackupPath: execPath + ".prev",
			lockFile:   lockFile,
		}
		env := append(os.Environ(), "ZAVOD_TEST_REAL_EXEC_MODE=after")
		if err := FinalizeSwapAndExec(plan, []string{execPath}, env); err != nil {
			t.Fatalf("FinalizeSwapAndExec real exec failed: %v", err)
		}
		t.Fatalf("FinalizeSwapAndExec returned nil unexpectedly")
		return

	case "after":
		execPath := os.Getenv("ZAVOD_TEST_REAL_EXEC_PATH")
		lockFile, err := acquireUpdateLock(execPath)
		if err != nil {
			t.Fatalf("expected O_CLOEXEC to release flock on real syscall.Exec, got: %v", err)
		}
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
		fmt.Println("REAL_EXEC_LOCK_FREE")
		return
	}

	t.Parallel()
	dir := t.TempDir()
	execPath := filepath.Join(dir, "zavod-next")
	if err := os.WriteFile(execPath, []byte("OLD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	stageDir, err := os.MkdirTemp(dir, ".zavod-update.*")
	if err != nil {
		t.Fatal(err)
	}
	stagedPath := filepath.Join(stageDir, "zavod-new")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run=^TestFinalizeSwapAndExecRealExecReleasesLockViaCloseOnExec$\n", os.Args[0])
	if err := os.WriteFile(stagedPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestFinalizeSwapAndExecRealExecReleasesLockViaCloseOnExec$")
	cmd.Env = append(os.Environ(),
		"ZAVOD_TEST_REAL_EXEC_MODE=run",
		"ZAVOD_TEST_REAL_EXEC_PATH="+execPath,
		"ZAVOD_TEST_REAL_EXEC_STAGED="+stagedPath,
		"ZAVOD_TEST_REAL_EXEC_STAGE_DIR="+stageDir,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("real exec subprocess failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(string(out), "REAL_EXEC_LOCK_FREE") {
		t.Fatalf("expected REAL_EXEC_LOCK_FREE in output, got:\n%s", out)
	}
	prev, err := os.ReadFile(execPath + ".prev")
	if err != nil || string(prev) != "OLD-BIN" {
		t.Fatalf("backup = (%q, %v), want OLD-BIN", prev, err)
	}
	lockAfter, err := acquireUpdateLock(execPath)
	if err != nil {
		t.Fatalf("expected lock free after real exec process exited: %v", err)
	}
	_ = syscall.Flock(int(lockAfter.Fd()), syscall.LOCK_UN)
	_ = lockAfter.Close()
}

func TestDefaultVerifyBinarySubprocess(t *testing.T) {
	t.Parallel()

	script := filepath.Join(t.TempDir(), "fake-zavod")
	body := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"version\" ] && [ \"$2\" = \"--json\" ]; then\n  printf '{\"version\":\"edge\",\"commit\":\"%s\",\"builtAt\":\"2026-06-01T00:00:00Z\",\"schemaVersion\":21}\\n'\n  exit 0\nfi\nexit 1\n", commitNew)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	info, err := defaultVerifyBinaryInfo(context.Background(), script, commitNew)
	if err != nil || info.SchemaVersion != 21 {
		t.Fatalf("defaultVerifyBinaryInfo(match) = (%+v, %v), want schemaVersion=21", info, err)
	}
	if _, err := defaultVerifyBinaryInfo(context.Background(), script, commitOld); err == nil {
		t.Fatalf("expected commit mismatch error from defaultVerifyBinaryInfo")
	}
}

func TestSetUpdateChannelPersistenceNoStableAndDowngradeSchemaGuard(t *testing.T) {
	t.Parallel()

	stagedOlderSchemaBin := []byte(fmt.Sprintf(
		"#!/bin/sh\nif [ \"$1\" = \"version\" ] && [ \"$2\" = \"--json\" ] && [ \"$3\" = \"--schema\" ]; then\n  printf '{\"version\":\"v1.0.0\",\"commit\":\"%s\",\"builtAt\":\"2026-05-01T00:00:00Z\",\"schemaVersion\":19}\\n'\n  exit 0\nfi\nexit 1\n",
		commitNew,
	))
	stagedMatchingSchemaBin := []byte(fmt.Sprintf(
		"#!/bin/sh\nif [ \"$1\" = \"version\" ] && [ \"$2\" = \"--json\" ] && [ \"$3\" = \"--schema\" ]; then\n  printf '{\"version\":\"v1.0.0\",\"commit\":\"%s\",\"builtAt\":\"2026-05-01T00:00:00Z\",\"schemaVersion\":21}\\n'\n  exit 0\nfi\nexit 1\n",
		commitNew,
	))
	stagedLegacyNoSchemaFlagBin := []byte(fmt.Sprintf(
		"#!/bin/sh\nif [ \"$#\" -eq 2 ] && [ \"$1\" = \"version\" ] && [ \"$2\" = \"--json\" ]; then\n  printf '{\"version\":\"v1.0.0\",\"commit\":\"%s\",\"builtAt\":\"2026-05-01T00:00:00Z\"}\\n'\n  exit 0\nfi\nexit 2\n",
		commitNew,
	))
	stagedZeroSchemaBin := []byte(fmt.Sprintf(
		"#!/bin/sh\nif [ \"$1\" = \"version\" ] && [ \"$2\" = \"--json\" ] && [ \"$3\" = \"--schema\" ]; then\n  printf '{\"version\":\"v1.0.0\",\"commit\":\"%s\",\"builtAt\":\"2026-05-01T00:00:00Z\",\"schemaVersion\":0}\\n'\n  exit 0\nfi\nexit 1\n",
		commitNew,
	))

	var (
		mu             sync.Mutex
		hasStable      = false
		stableBuiltAt  = "2026-05-01T00:00:00Z"
		stableBinBytes = stagedOlderSchemaBin
		curSchemaVer   = int64(21)
		schemaReadErr  error
		srvURL         string
	)
	httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stableReady := hasStable
		built := stableBuiltAt
		binPayload := stableBinBytes
		mu.Unlock()

		switch r.URL.Path {
		case "/repos/org/repo/releases/tags/edge":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName:    "edge",
				Prerelease: true,
				Assets: []githubAsset{
					{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta-edge"},
					{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
					{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/bin"},
				},
			})
		case "/repos/org/repo/releases/latest":
			if !stableReady {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v1.0.0",
				Assets: []githubAsset{
					{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta-stable"},
					{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
					{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/bin", Size: int64(len(binPayload))},
				},
			})
		case "/repos/org/repo/releases":
			if !stableReady {
				_ = json.NewEncoder(w).Encode([]githubRelease{{TagName: "edge", Prerelease: true}})
				return
			}
			_ = json.NewEncoder(w).Encode([]githubRelease{{TagName: "v1.0.0"}})
		case "/meta-edge":
			_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitOld, BuiltAt: "2026-06-01T12:00:00Z"})
		case "/meta-stable":
			_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "v1.0.0", Version: "v1.0.0", Commit: commitNew, BuiltAt: built})
		case "/sums":
			_, _ = fmt.Fprintf(w, "%s  zavod-linux-amd64\n", sha256Hex(binPayload))
		case "/bin":
			_, _ = w.Write(binPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	srvURL = baseURL

	dataDir := t.TempDir()
	execPath := makeFakeExec(t, "edge-bin")
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 10, 0, 0, time.UTC))
	planCh := make(chan *RestartPlan, 1)

	newSvc := func() *Service {
		return New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			DataDir:    dataDir,
			ExecPath:   execPath,
			Current: domain.UpdateBuildInfo{
				Version: "edge",
				Commit:  commitOld,
				BuiltAt: "2026-06-01T12:00:00Z",
				OS:      "linux",
				Arch:    "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "" },
			SchemaVersionFunc: func(context.Context) (int64, error) {
				mu.Lock()
				err := schemaReadErr
				ver := curSchemaVer
				mu.Unlock()
				if err != nil {
					return 0, err
				}
				return ver, nil
			},
			OnRestartReady: func(_ context.Context, plan *RestartPlan) error {
				planCh <- plan
				return nil
			},
			Clock:              clock.Now,
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
	}

	svc := newSvc()
	defer func() { _ = svc.Close() }()
	wantNext := *mustStatus(t, svc).NextCheckAt

	// 1. Switch edge -> stable when zero stable releases exist -> idle + NoStableReleases=true, nextCheckAt unchanged.
	st, err := svc.SetUpdateChannel(context.Background(), domain.UpdateChannelStable)
	if err != nil {
		t.Fatalf("SetUpdateChannel(stable): %v", err)
	}
	if st.Channel != domain.UpdateChannelStable || st.State != domain.UpdateStateIdle || !st.NoStableReleases || st.Available != nil {
		t.Fatalf("no-stable status = %+v, want stable/idle/noStableReleases", st)
	}
	if st.NextCheckAt == nil || !st.NextCheckAt.Equal(wantNext) {
		t.Fatalf("SetUpdateChannel altered NextCheckAt: got %v, want %v", st.NextCheckAt, wantNext)
	}

	// Persistence survives process restart.
	svcReloaded := newSvc()
	defer func() { _ = svcReloaded.Close() }()
	if reloaded := mustStatus(t, svcReloaded); reloaded.Channel != domain.UpdateChannelStable {
		t.Fatalf("reloaded channel = %q, want stable", reloaded.Channel)
	}

	// 2. Older stable v1.0.0 appears -> marks IsDowngrade=true, keeps State=idle, blocks normal ApplyUpdate.
	mu.Lock()
	hasStable = true
	mu.Unlock()
	stDown, err := svc.CheckForUpdates(context.Background())
	if err != nil {
		t.Fatalf("CheckForUpdates(older stable): %v", err)
	}
	if stDown.State != domain.UpdateStateIdle || stDown.NoStableReleases || stDown.Available == nil || !stDown.Available.IsDowngrade {
		t.Fatalf("older stable status = %+v, want idle + available.isDowngrade=true", stDown)
	}
	if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("ApplyUpdate without AllowDowngrade err = %v, want ErrBadRequest", err)
	}

	// 3. Explicit downgrade with older DB schema v19 (< current v21) aborts cleanly BEFORE OnRestartReady.
	if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{AllowDowngrade: true}); err != nil {
		t.Fatalf("ApplyUpdate(AllowDowngrade, old schema): %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		return mustStatus(t, svc).State == domain.UpdateStateError
	})
	if stErr := mustStatus(t, svc); !strings.Contains(stErr.LastError, "DB schema v19") {
		t.Fatalf("schema mismatch LastError = %q, want DB schema v19 error", stErr.LastError)
	}
	select {
	case unexpected := <-planCh:
		unexpected.Cleanup()
		t.Fatalf("OnRestartReady must not fire when staged binary schema is older than current DB")
	default:
	}

	// 4. SchemaVersionFunc error fails closed and aborts cleanly BEFORE OnRestartReady.
	mu.Lock()
	stableBinBytes = stagedMatchingSchemaBin
	schemaReadErr = errors.New("sqlite database is locked")
	mu.Unlock()
	if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{AllowDowngrade: true}); err != nil {
		t.Fatalf("ApplyUpdate(AllowDowngrade, schema read error): %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		stErr := mustStatus(t, svc)
		return stErr.State == domain.UpdateStateError && strings.Contains(stErr.LastError, "read current DB schema version")
	})
	select {
	case unexpected := <-planCh:
		unexpected.Cleanup()
		t.Fatalf("OnRestartReady must not fire when reading current DB schema version fails")
	default:
	}

	// 4b. Legacy binary without --schema support fails closed before OnRestartReady with binary untouched.
	mu.Lock()
	schemaReadErr = nil
	curSchemaVer = 21
	stableBinBytes = stagedLegacyNoSchemaFlagBin
	mu.Unlock()
	if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{AllowDowngrade: true}); err != nil {
		t.Fatalf("ApplyUpdate(AllowDowngrade, legacy no-schema): %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		stErr := mustStatus(t, svc)
		return stErr.State == domain.UpdateStateError && strings.Contains(stErr.LastError, "did not report a supported DB schema version")
	})
	select {
	case unexpected := <-planCh:
		unexpected.Cleanup()
		t.Fatalf("OnRestartReady must not fire for legacy binary without --schema support")
	default:
	}
	if curBin, err := os.ReadFile(execPath); err != nil || string(curBin) != "edge-bin" {
		t.Fatalf("execPath after legacy rejection = (%q, %v), want untouched edge-bin", curBin, err)
	}

	// 4c. Binary reporting schemaVersion: 0 fails closed before OnRestartReady with binary untouched.
	mu.Lock()
	stableBinBytes = stagedZeroSchemaBin
	mu.Unlock()
	if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{AllowDowngrade: true}); err != nil {
		t.Fatalf("ApplyUpdate(AllowDowngrade, zero schema): %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		stErr := mustStatus(t, svc)
		return stErr.State == domain.UpdateStateError && strings.Contains(stErr.LastError, "did not report a supported DB schema version")
	})
	select {
	case unexpected := <-planCh:
		unexpected.Cleanup()
		t.Fatalf("OnRestartReady must not fire when staged binary reports schemaVersion 0")
	default:
	}
	if curBin, err := os.ReadFile(execPath); err != nil || string(curBin) != "edge-bin" {
		t.Fatalf("execPath after zero-schema rejection = (%q, %v), want untouched edge-bin", curBin, err)
	}

	// 4d. Current DB schema version == 0 fails closed before OnRestartReady with binary untouched.
	mu.Lock()
	stableBinBytes = stagedMatchingSchemaBin
	curSchemaVer = 0
	mu.Unlock()
	if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{AllowDowngrade: true}); err != nil {
		t.Fatalf("ApplyUpdate(AllowDowngrade, curSchema==0): %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		stErr := mustStatus(t, svc)
		return stErr.State == domain.UpdateStateError && strings.Contains(stErr.LastError, "current DB schema version is unknown")
	})
	select {
	case unexpected := <-planCh:
		unexpected.Cleanup()
		t.Fatalf("OnRestartReady must not fire when current DB schema version is 0")
	default:
	}
	if curBin, err := os.ReadFile(execPath); err != nil || string(curBin) != "edge-bin" {
		t.Fatalf("execPath after curSchema==0 rejection = (%q, %v), want untouched edge-bin", curBin, err)
	}

	// 5. Explicit downgrade with matching DB schema v21 succeeds and hands off RestartPlan.
	mu.Lock()
	schemaReadErr = nil
	curSchemaVer = 21
	stableBinBytes = stagedMatchingSchemaBin
	mu.Unlock()
	if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{AllowDowngrade: true}); err != nil {
		t.Fatalf("ApplyUpdate(AllowDowngrade, matching schema): %v", err)
	}
	select {
	case plan := <-planCh:
		plan.Cleanup()
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for OnRestartReady on compatible-schema rollback")
	}

	// Legacy pre-schema staged binary that rejects --schema falls back cleanly to version --json.
	legacyBinPath := filepath.Join(t.TempDir(), "legacy-zavod")
	if err := os.WriteFile(legacyBinPath, stagedLegacyNoSchemaFlagBin, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyInfo, err := defaultVerifyBinaryInfo(context.Background(), legacyBinPath, commitNew)
	if err != nil {
		t.Fatalf("defaultVerifyBinaryInfo(legacy binary): %v", err)
	}
	if legacyInfo.Commit != commitNew || legacyInfo.SchemaVersion != 0 {
		t.Fatalf("legacyInfo = %+v, want commit=%s schemaVersion=0", legacyInfo, commitNew)
	}

	// 6. Newer stable v1.0.0 (built after edge) is a normal forward upgrade (IsDowngrade=false, State=available),
	// yet still fails closed if its DB schema (v19) is older than current DB schema (v21).
	mu.Lock()
	stableBuiltAt = "2026-06-02T12:00:00Z"
	stableBinBytes = stagedOlderSchemaBin
	curSchemaVer = 21
	mu.Unlock()
	svcForward := newSvc()
	defer func() { _ = svcForward.Close() }()
	stForward, err := svcForward.CheckForUpdates(context.Background())
	if err != nil {
		t.Fatalf("CheckForUpdates(newer stable): %v", err)
	}
	if stForward.State != domain.UpdateStateAvailable || stForward.Available == nil || stForward.Available.IsDowngrade {
		t.Fatalf("newer stable status = %+v, want available + isDowngrade=false", stForward)
	}
	if _, err := svcForward.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
		t.Fatalf("ApplyUpdate(cross-channel older schema): %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		stErr := mustStatus(t, svcForward)
		return stErr.State == domain.UpdateStateError && strings.Contains(stErr.LastError, "DB schema v19")
	})
	select {
	case unexpected := <-planCh:
		unexpected.Cleanup()
		t.Fatalf("OnRestartReady must not fire on cross-channel older DB schema")
	default:
	}
	if curBin, err := os.ReadFile(execPath); err != nil || string(curBin) != "edge-bin" {
		t.Fatalf("execPath after cross-channel older schema rejection = (%q, %v), want untouched edge-bin", curBin, err)
	}
}

func TestStableChannelErrorsNotMisclassifiedAsNoStableReleases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		latestStatus   int
		releasesStatus int
		rateLimited    bool
		wantErrSubstr  string
	}{
		{
			name:           "private or missing repo returns 404 on both endpoints",
			latestStatus:   http.StatusNotFound,
			releasesStatus: http.StatusNotFound,
			wantErrSubstr:  "http 404",
		},
		{
			name:           "rate limit 403 on latest",
			latestStatus:   http.StatusForbidden,
			releasesStatus: http.StatusOK,
			rateLimited:    true,
			wantErrSubstr:  "rate limit",
		},
		{
			name:           "transient 500 on releases probe",
			latestStatus:   http.StatusNotFound,
			releasesStatus: http.StatusInternalServerError,
			wantErrSubstr:  "http 500",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/org/private/releases/latest":
					if tc.rateLimited {
						w.Header().Set("X-RateLimit-Remaining", "0")
					}
					w.WriteHeader(tc.latestStatus)
					_, _ = w.Write([]byte(`{"message":"error"}`))
				case "/repos/org/private/releases":
					w.WriteHeader(tc.releasesStatus)
					_, _ = w.Write([]byte(`{"message":"error"}`))
				default:
					http.NotFound(w, r)
				}
			}))

			svc := New(Config{
				Repo:       "org/private",
				APIBaseURL: baseURL,
				ExecPath:   makeFakeExec(t, "stable-bin"),
				Current: domain.UpdateBuildInfo{
					Version: "v1.0.0",
					Commit:  commitOld,
					BuiltAt: "2026-06-01T12:00:00Z",
					OS:      "linux",
					Arch:    "amd64",
				},
				HTTPClient:        httpClient,
				TokenResolver:     func(context.Context) string { return "" },
				InitialCheckDelay: -1,
			})
			defer func() { _ = svc.Close() }()

			st, err := svc.CheckForUpdates(context.Background())
			if err != nil {
				t.Fatalf("CheckForUpdates: %v", err)
			}
			if st.State != domain.UpdateStateError || st.NoStableReleases {
				t.Fatalf("status = %+v, want state=error and noStableReleases=false", st)
			}
			if !strings.Contains(strings.ToLower(st.LastError), tc.wantErrSubstr) {
				t.Fatalf("LastError = %q, want substring %q", st.LastError, tc.wantErrSubstr)
			}
		})
	}
}

func TestServiceStartAndCloseConcurrent(t *testing.T) {
	t.Parallel()

	for i := 0; i < 20; i++ {
		svc := New(Config{
			Repo:     "org/repo",
			ExecPath: filepath.Join(t.TempDir(), "zavod"),
			Current: domain.UpdateBuildInfo{
				Version: "edge",
				Commit:  commitOld,
				OS:      "linux",
				Arch:    "amd64",
			},
			InitialCheckDelay: time.Hour,
			PollInterval:      time.Hour,
			HTTPClient:        &http.Client{},
			TokenResolver:     func(context.Context) string { return "" },
		})

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			svc.Start(context.Background())
		}()
		go func() {
			defer wg.Done()
			_ = svc.Close()
		}()
		wg.Wait()
		_ = svc.Close()
	}
}

func TestSubscribeUpdatesConcurrentWithClose(t *testing.T) {
	t.Parallel()

	for i := 0; i < 30; i++ {
		svc := New(Config{
			Repo:     "org/repo",
			ExecPath: filepath.Join(t.TempDir(), "zavod"),
			Current: domain.UpdateBuildInfo{
				Version: "edge",
				Commit:  commitOld,
				OS:      "linux",
				Arch:    "amd64",
			},
			InitialCheckDelay: -1,
			TokenResolver:     func(context.Context) string { return "" },
		})

		var (
			sub domain.UpdateSubscription
			err error
			wg  sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			sub, err = svc.SubscribeUpdates(context.Background())
		}()
		go func() {
			defer wg.Done()
			_ = svc.Close()
		}()
		wg.Wait()

		if err == nil && sub != nil {
			// If SubscribeUpdates succeeded before Close completed, Close must have closed sub.Events().
			select {
			case _, ok := <-sub.Events():
				if ok {
					t.Fatalf("expected closed subscription channel after Close()")
				}
			case <-time.After(time.Second):
				t.Fatalf("subscription Events() channel leaked open after Close()")
			}
			sub.Close()
		}
	}
}

func TestRollingEdgeClobberRecoveryAndCacheInvalidation(t *testing.T) {
	t.Parallel()

	binV1 := []byte("#!/bin/sh\necho edge-v1\n")
	binV2 := []byte("#!/bin/sh\necho edge-v2\n")
	shaV1 := sha256Hex(binV1)
	shaV2 := sha256Hex(binV2)

	t.Run("authenticated apply recovers when edge assets were clobbered between check and apply", func(t *testing.T) {
		t.Parallel()

		var (
			mu         sync.Mutex
			generation = 1
			v1MetaHits atomic.Int32
			srvURL     string
		)
		httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			gen := generation
			mu.Unlock()

			switch r.URL.Path {
			case "/repos/org/repo/releases/tags/edge":
				etag := fmt.Sprintf(`"etag-v%d"`, gen)
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", etag)
				w.Header().Set("Content-Type", "application/json")
				prefix := fmt.Sprintf("%s/api/assets/v%d", srvURL, gen)
				size := int64(len(binV1))
				if gen == 2 {
					size = int64(len(binV2))
				}
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName:    "edge",
					Prerelease: true,
					Assets: []githubAsset{
						{Name: "release-meta.json", URL: prefix + "/meta", BrowserDownloadURL: srvURL + "/browser/meta"},
						{Name: "SHA256SUMS", URL: prefix + "/sums", BrowserDownloadURL: srvURL + "/browser/sums"},
						{Name: "zavod-linux-amd64", URL: prefix + "/bin", BrowserDownloadURL: srvURL + "/browser/bin", Size: size},
					},
				})
			case "/api/assets/v1/meta":
				v1MetaHits.Add(1)
				if gen != 1 {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNew})
			case "/api/assets/v2/meta":
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNext})
			case "/api/assets/v2/sums":
				_, _ = fmt.Fprintf(w, "%s  zavod-linux-amd64\n", shaV2)
			case "/api/assets/v2/bin":
				_, _ = w.Write(binV2)
			default:
				http.NotFound(w, r)
			}
		}))
		srvURL = baseURL

		planCh := make(chan *RestartPlan, 1)
		var verifiedCommit string
		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   makeFakeExec(t, "old-bin"),
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "tok" },
			BinaryVerifier: func(_ context.Context, stagedPath, expectedCommit string) error {
				verifiedCommit = expectedCommit
				got, err := os.ReadFile(stagedPath)
				if err != nil {
					return err
				}
				if string(got) != string(binV2) {
					return fmt.Errorf("staged binary mismatch: got %q", string(got))
				}
				return nil
			},
			OnRestartReady: func(_ context.Context, plan *RestartPlan) error {
				planCh <- plan
				return nil
			},
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		svc.retryDelay = -1
		defer func() { _ = svc.Close() }()

		// 1. Check caches v1 (commitNew) with old numeric asset IDs (/api/assets/v1/*).
		st, err := svc.CheckForUpdates(context.Background())
		if err != nil || st.State != domain.UpdateStateAvailable || st.Available == nil || st.Available.Commit != commitNew {
			t.Fatalf("CheckForUpdates v1 = (%+v, %v), want available %s", st, err, commitNew)
		}

		// 2. CI clobbers edge to v2 (commitNext): /api/assets/v1/* now return 404.
		mu.Lock()
		generation = 2
		mu.Unlock()

		// 3. Apply without re-checking manually must resolve v2 cleanly without 404.
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatalf("ApplyUpdate: %v", err)
		}
		var plan *RestartPlan
		select {
		case plan = <-planCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for OnRestartReady; status = %+v", mustStatus(t, svc))
		}
		defer plan.Cleanup()

		if plan.TargetRelease.Commit != commitNext {
			t.Fatalf("plan.TargetRelease.Commit = %q, want %q", plan.TargetRelease.Commit, commitNext)
		}
		if verifiedCommit != commitNext {
			t.Fatalf("verifiedCommit = %q, want %q", verifiedCommit, commitNext)
		}
		if v1MetaHits.Load() != 1 {
			t.Fatalf("expected stale /api/assets/v1/meta never to be requested during apply, got %d hits", v1MetaHits.Load())
		}
		if cur := mustStatus(t, svc); cur.Available == nil || cur.Available.Commit != commitNext {
			t.Fatalf("status.Available after apply = %+v, want %s", cur.Available, commitNext)
		}
	})

	t.Run("mid-apply 404 after stale 304 retries uncached and stages fresh release", func(t *testing.T) {
		t.Parallel()

		var (
			mu          sync.Mutex
			generation  = 1
			stale304    = true
			sums404Hits atomic.Int32
			srvURL      string
		)
		httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			gen := generation
			return304 := stale304
			mu.Unlock()

			switch r.URL.Path {
			case "/repos/org/repo/releases/tags/edge":
				if return304 && r.Header.Get("If-None-Match") == `"etag-v1"` {
					// Simulate a proxy/race returning 304 just as --clobber deletes v1 assets.
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", fmt.Sprintf(`"etag-v%d"`, gen))
				prefix := fmt.Sprintf("%s/api/assets/v%d", srvURL, gen)
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName:    "edge",
					Prerelease: true,
					Assets: []githubAsset{
						{Name: "release-meta.json", URL: prefix + "/meta"},
						{Name: "SHA256SUMS", URL: prefix + "/sums"},
						{Name: "zavod-linux-amd64", URL: prefix + "/bin"},
					},
				})
			case "/api/assets/v1/meta":
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNew})
			case "/api/assets/v1/sums":
				sums404Hits.Add(1)
				mu.Lock()
				generation = 2
				stale304 = false
				mu.Unlock()
				http.NotFound(w, r)
			case "/api/assets/v2/meta":
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNext})
			case "/api/assets/v2/sums":
				_, _ = fmt.Fprintf(w, "%s  zavod-linux-amd64\n", shaV2)
			case "/api/assets/v2/bin":
				_, _ = w.Write(binV2)
			default:
				http.NotFound(w, r)
			}
		}))
		srvURL = baseURL

		planCh := make(chan *RestartPlan, 1)
		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   makeFakeExec(t, "old-bin"),
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "tok" },
			BinaryVerifier: func(_ context.Context, _ string, expectedCommit string) error {
				if expectedCommit != commitNext {
					return fmt.Errorf("unexpected commit %q", expectedCommit)
				}
				return nil
			},
			OnRestartReady: func(_ context.Context, plan *RestartPlan) error {
				planCh <- plan
				return nil
			},
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		svc.retryDelay = -1
		defer func() { _ = svc.Close() }()

		if _, err := svc.CheckForUpdates(context.Background()); err != nil {
			t.Fatalf("CheckForUpdates: %v", err)
		}
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatalf("ApplyUpdate: %v", err)
		}
		select {
		case plan := <-planCh:
			defer plan.Cleanup()
			if plan.TargetRelease.Commit != commitNext {
				t.Fatalf("plan commit = %q, want %q", plan.TargetRelease.Commit, commitNext)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for OnRestartReady; status = %+v", mustStatus(t, svc))
		}
		if sums404Hits.Load() != 1 {
			t.Fatalf("sums404Hits = %d, want 1", sums404Hits.Load())
		}
	})

	t.Run("mid-download SHA-256 drift when rolling edge advances retries and succeeds", func(t *testing.T) {
		t.Parallel()

		var (
			mu         sync.Mutex
			generation = 1
			binAttempt = 0
			srvURL     string
		)
		httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			gen := generation
			mu.Unlock()

			switch r.URL.Path {
			case "/repos/org/repo/releases/tags/edge":
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName:    "edge",
					Prerelease: true,
					Assets: []githubAsset{
						{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/browser/meta"},
						{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/browser/sums"},
						{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/browser/bin"},
					},
				})
			case "/browser/meta":
				commit := commitNew
				if gen == 2 {
					commit = commitNext
				}
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commit})
			case "/browser/sums":
				if gen == 1 {
					_, _ = fmt.Fprintf(w, "%s  zavod-linux-amd64\n", shaV1)
					return
				}
				_, _ = fmt.Fprintf(w, "%s  zavod-linux-amd64\n", shaV2)
			case "/browser/bin":
				mu.Lock()
				binAttempt++
				if binAttempt == 1 {
					// Simulate --clobber replacing the binary and flipping edge to v2 right after SHA256SUMS was read.
					generation = 2
				}
				mu.Unlock()
				_, _ = w.Write(binV2)
			default:
				http.NotFound(w, r)
			}
		}))
		srvURL = baseURL

		planCh := make(chan *RestartPlan, 1)
		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   makeFakeExec(t, "old-bin"),
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "" },
			BinaryVerifier: func(_ context.Context, _ string, expectedCommit string) error {
				if expectedCommit != commitNext {
					return fmt.Errorf("unexpected commit %q", expectedCommit)
				}
				return nil
			},
			OnRestartReady: func(_ context.Context, plan *RestartPlan) error {
				planCh <- plan
				return nil
			},
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		svc.retryDelay = -1
		defer func() { _ = svc.Close() }()

		if _, err := svc.CheckForUpdates(context.Background()); err != nil {
			t.Fatalf("CheckForUpdates: %v", err)
		}
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatalf("ApplyUpdate: %v", err)
		}
		select {
		case plan := <-planCh:
			defer plan.Cleanup()
			if plan.TargetRelease.Commit != commitNext {
				t.Fatalf("plan commit = %q, want %q", plan.TargetRelease.Commit, commitNext)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for OnRestartReady; status = %+v", mustStatus(t, svc))
		}
	})

	t.Run("transient 404 during CheckForUpdates retries cleanly and persistent 404 avoids duplicate prefix", func(t *testing.T) {
		t.Parallel()

		var (
			metaCalls atomic.Int32
			failAll   atomic.Bool
			srvURL    string
		)
		httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/org/repo/releases/tags/edge":
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName:    "edge",
					Prerelease: true,
					Assets: []githubAsset{
						{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta"},
						{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
						{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/bin"},
					},
				})
			case "/meta":
				n := metaCalls.Add(1)
				if failAll.Load() || n == 1 {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNew})
			default:
				http.NotFound(w, r)
			}
		}))
		srvURL = baseURL

		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   makeFakeExec(t, "old-bin"),
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:        httpClient,
			TokenResolver:     func(context.Context) string { return "" },
			InitialCheckDelay: -1,
		})
		svc.retryDelay = -1
		defer func() { _ = svc.Close() }()

		// 1st call hits 404 once and recovers on retry.
		st, err := svc.CheckForUpdates(context.Background())
		if err != nil || st.State != domain.UpdateStateAvailable || st.Available == nil || st.Available.Commit != commitNew {
			t.Fatalf("CheckForUpdates transient recovery = (%+v, %v), want available %s", st, err, commitNew)
		}

		// Persistent 404 formats cleanly without duplicated "download release-meta.json:" prefix.
		failAll.Store(true)
		stErr, err := svc.CheckForUpdates(context.Background())
		if err != nil || stErr.State != domain.UpdateStateError {
			t.Fatalf("CheckForUpdates persistent 404 = (%+v, %v), want error", stErr, err)
		}
		if stErr.LastError != "download release-meta.json: HTTP 404" {
			t.Fatalf("LastError = %q, want exact %q", stErr.LastError, "download release-meta.json: HTTP 404")
		}
	})

	t.Run("failed apply invalidates cached release so subsequent retry recovers", func(t *testing.T) {
		t.Parallel()

		var (
			mu       sync.Mutex
			broken   = true
			etagSeen atomic.Value
			srvURL   string
		)
		etagSeen.Store("")
		httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			isBroken := broken
			mu.Unlock()

			switch r.URL.Path {
			case "/repos/org/repo/releases/tags/edge":
				etagSeen.Store(r.Header.Get("If-None-Match"))
				if !isBroken {
					w.Header().Set("ETag", `"etag-v2"`)
					_ = json.NewEncoder(w).Encode(githubRelease{
						TagName:    "edge",
						Prerelease: true,
						Assets: []githubAsset{
							{Name: "release-meta.json", URL: srvURL + "/v2/meta"},
							{Name: "SHA256SUMS", URL: srvURL + "/v2/sums"},
							{Name: "zavod-linux-amd64", URL: srvURL + "/v2/bin"},
						},
					})
					return
				}
				w.Header().Set("ETag", `"etag-v1"`)
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName:    "edge",
					Prerelease: true,
					Assets: []githubAsset{
						{Name: "release-meta.json", URL: srvURL + "/v1/meta"},
						{Name: "SHA256SUMS", URL: srvURL + "/v1/sums"},
						{Name: "zavod-linux-amd64", URL: srvURL + "/v1/bin"},
					},
				})
			case "/v1/meta":
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNew})
			case "/v1/sums":
				http.NotFound(w, r)
			case "/v2/meta":
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitNext})
			case "/v2/sums":
				_, _ = fmt.Fprintf(w, "%s  zavod-linux-amd64\n", shaV2)
			case "/v2/bin":
				_, _ = w.Write(binV2)
			default:
				http.NotFound(w, r)
			}
		}))
		srvURL = baseURL

		planCh := make(chan *RestartPlan, 1)
		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   makeFakeExec(t, "old-bin"),
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "tok" },
			BinaryVerifier: func(_ context.Context, _ string, expectedCommit string) error {
				if expectedCommit != commitNext {
					return fmt.Errorf("unexpected commit %q", expectedCommit)
				}
				return nil
			},
			OnRestartReady: func(_ context.Context, plan *RestartPlan) error {
				planCh <- plan
				return nil
			},
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		svc.retryDelay = -1
		defer func() { _ = svc.Close() }()

		if _, err := svc.CheckForUpdates(context.Background()); err != nil {
			t.Fatalf("CheckForUpdates: %v", err)
		}
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatalf("ApplyUpdate 1: %v", err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return mustStatus(t, svc).State == domain.UpdateStateError
		})
		stErr := mustStatus(t, svc)
		if stErr.LastError != "download SHA256SUMS: HTTP 404" {
			t.Fatalf("LastError = %q, want %q", stErr.LastError, "download SHA256SUMS: HTTP 404")
		}
		if stErr.Available == nil {
			t.Fatalf("Available should remain set so Retry stays actionable")
		}

		// Publish finishes -> clicking Retry (ApplyUpdate) must fetch without stale ETag and succeed.
		mu.Lock()
		broken = false
		mu.Unlock()
		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatalf("ApplyUpdate retry: %v", err)
		}
		select {
		case plan := <-planCh:
			defer plan.Cleanup()
			if plan.TargetRelease.Commit != commitNext {
				t.Fatalf("plan commit = %q, want %q", plan.TargetRelease.Commit, commitNext)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for retry OnRestartReady; status = %+v", mustStatus(t, svc))
		}
		if gotETag := etagSeen.Load().(string); gotETag != "" {
			t.Fatalf("retry sent stale If-None-Match %q, want empty", gotETag)
		}
	})

	t.Run("edge reverting to current commit between check and apply returns cleanly to idle", func(t *testing.T) {
		t.Parallel()

		var (
			mu     sync.Mutex
			commit = commitNew
			srvURL string
		)
		httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			curCommit := commit
			mu.Unlock()

			switch r.URL.Path {
			case "/repos/org/repo/releases/tags/edge":
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName:    "edge",
					Prerelease: true,
					Assets: []githubAsset{
						{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta"},
						{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
						{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/bin"},
					},
				})
			case "/meta":
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: curCommit})
			default:
				http.NotFound(w, r)
			}
		}))
		srvURL = baseURL

		restarted := atomic.Bool{}
		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			ExecPath:   makeFakeExec(t, "old-bin"),
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "" },
			OnRestartReady: func(_ context.Context, plan *RestartPlan) error {
				restarted.Store(true)
				plan.Cleanup()
				return nil
			},
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		svc.retryDelay = -1
		defer func() { _ = svc.Close() }()

		if _, err := svc.CheckForUpdates(context.Background()); err != nil {
			t.Fatalf("CheckForUpdates: %v", err)
		}
		mu.Lock()
		commit = commitOld
		mu.Unlock()

		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatalf("ApplyUpdate: %v", err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return mustStatus(t, svc).State == domain.UpdateStateIdle
		})
		st := mustStatus(t, svc)
		if st.Available != nil || st.LastError != "" || restarted.Load() {
			t.Fatalf("unexpected state after already-current apply: status=%+v restarted=%v", st, restarted.Load())
		}
	})

	t.Run("stable moving to a downgrade between check and apply still requires AllowDowngrade", func(t *testing.T) {
		t.Parallel()

		var (
			mu      sync.Mutex
			builtAt = "2026-06-02T12:00:00Z" // newer than current 2026-06-01 -> forward upgrade
			tag     = "v1.2.0"
			srvURL  string
		)
		httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			curBuilt := builtAt
			curTag := tag
			mu.Unlock()

			switch r.URL.Path {
			case "/repos/org/repo/releases/latest":
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName: curTag,
					Assets: []githubAsset{
						{Name: "release-meta.json", BrowserDownloadURL: srvURL + "/meta"},
						{Name: "SHA256SUMS", BrowserDownloadURL: srvURL + "/sums"},
						{Name: "zavod-linux-amd64", BrowserDownloadURL: srvURL + "/bin"},
					},
				})
			case "/meta":
				_ = json.NewEncoder(w).Encode(releaseMeta{Tag: curTag, Version: curTag, Commit: commitNew, BuiltAt: curBuilt})
			default:
				http.NotFound(w, r)
			}
		}))
		srvURL = baseURL

		restarted := atomic.Bool{}
		svc := New(Config{
			Repo:       "org/repo",
			APIBaseURL: srvURL,
			DataDir:    t.TempDir(),
			ExecPath:   makeFakeExec(t, "edge-bin"),
			Current: domain.UpdateBuildInfo{
				Version: "edge", Commit: commitOld, BuiltAt: "2026-06-01T12:00:00Z", OS: "linux", Arch: "amd64",
			},
			HTTPClient:    httpClient,
			TokenResolver: func(context.Context) string { return "" },
			OnRestartReady: func(_ context.Context, plan *RestartPlan) error {
				restarted.Store(true)
				plan.Cleanup()
				return nil
			},
			InitialCheckDelay:  -1,
			RestartNotifyDelay: -1,
		})
		svc.retryDelay = -1
		defer func() { _ = svc.Close() }()

		if st, err := svc.SetUpdateChannel(context.Background(), domain.UpdateChannelStable); err != nil || st.State != domain.UpdateStateAvailable {
			t.Fatalf("SetUpdateChannel(stable) = (%+v, %v), want available", st, err)
		}

		// Remote stable changes to an older build before ApplyUpdate.
		mu.Lock()
		tag = "v1.0.0"
		builtAt = "2026-05-01T12:00:00Z"
		mu.Unlock()

		if _, err := svc.ApplyUpdate(context.Background(), domain.ApplyUpdateOptions{}); err != nil {
			t.Fatalf("ApplyUpdate: %v", err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return mustStatus(t, svc).State == domain.UpdateStateError
		})
		st := mustStatus(t, svc)
		if !strings.Contains(st.LastError, "confirm downgrade explicitly") || st.Available == nil || !st.Available.IsDowngrade || st.Available.Tag != "v1.0.0" || restarted.Load() {
			t.Fatalf("unexpected downgrade-guard state: status=%+v restarted=%v", st, restarted.Load())
		}
	})
}

func mustStatus(t *testing.T, svc *Service) domain.NodeUpdateStatus {
	t.Helper()
	st, err := svc.GetUpdateStatus(context.Background())
	if err != nil {
		t.Fatalf("GetUpdateStatus: %v", err)
	}
	return st
}

func waitUntil(t *testing.T, timeout time.Duration, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", timeout)
}

func TestUpdaterRejectsTokenHostMismatchHTTPSDowngradeAndEdgeRollback(t *testing.T) {
	t.Parallel()

	gh := &githubClient{apiBaseURL: "https://api.github.com", repo: "org/repo"}

	// 1. Authenticated asset URL pointing to a foreign host must fail closed (never leak token).
	if _, err := gh.openAssetRequest(context.Background(), githubAsset{
		Name: "zavod-linux-amd64",
		URL:  "https://evil.example/api/assets/1",
	}, "ghp_secret"); err == nil {
		t.Fatal("expected foreign-host asset.URL with token to fail")
	}

	// 2. HTTP downgrade on asset URL when API base is HTTPS must fail.
	if _, err := gh.openAssetRequest(context.Background(), githubAsset{
		Name:               "zavod-linux-amd64",
		BrowserDownloadURL: "http://github.com/org/repo/releases/download/edge/zavod-linux-amd64",
	}, ""); err == nil {
		t.Fatal("expected HTTP asset URL downgrade to fail")
	}

	// 3. Default HTTP client CheckRedirect blocks direct and multi-hop HTTPS -> HTTP downgrades.
	client := newDefaultHTTPClient(5 * time.Second)
	fromHTTP, _ := http.NewRequest(http.MethodGet, "http://api.github.com/repos/org/repo", nil)
	fromHTTPS, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/org/repo", nil)
	fromHTTPS.Header.Set("Authorization", "Bearer secret")
	toHTTP, _ := http.NewRequest(http.MethodGet, "http://api.github.com/repos/org/repo", nil)
	if err := client.CheckRedirect(toHTTP, []*http.Request{fromHTTPS}); err == nil {
		t.Fatal("expected CheckRedirect to reject HTTPS -> HTTP downgrade")
	}
	if err := client.CheckRedirect(toHTTP, []*http.Request{fromHTTP, fromHTTPS}); err == nil {
		t.Fatal("expected CheckRedirect to reject HTTP -> HTTPS -> HTTP downgrade")
	}

	// 4. Edge channel marks a release built earlier than current binary (or lacking timestamps) as a downgrade.
	svc := New(Config{
		Repo:     "org/repo",
		ExecPath: makeFakeExec(t, "current"),
		Current: domain.UpdateBuildInfo{
			Version: "edge",
			Commit:  commitNew,
			BuiltAt: "2026-06-10T12:00:00Z",
			OS:      "linux",
			Arch:    "amd64",
		},
		InitialCheckDelay: -1,
	})
	defer func() { _ = svc.Close() }()

	for _, tc := range []struct {
		name    string
		builtAt string
	}{
		{"older edge release", "2026-06-01T12:00:00Z"},
		{"edge release missing timestamp", ""},
	} {
		rel, err := svc.evaluateAvailability(domain.UpdateChannelEdge, &fetchedRelease{
			release: githubRelease{
				TagName: "edge",
				Assets: []githubAsset{
					{Name: "zavod-linux-amd64"},
					{Name: "SHA256SUMS"},
				},
			},
			info: domain.UpdateRelease{
				Tag:     "edge",
				Version: "edge",
				Commit:  commitOld,
				BuiltAt: tc.builtAt,
			},
		})
		if err != nil {
			t.Fatalf("%s: evaluateAvailability: %v", tc.name, err)
		}
		if rel == nil || !rel.IsDowngrade {
			t.Fatalf("%s: expected IsDowngrade=true, got %+v", tc.name, rel)
		}
	}
}

func TestSetAutoCheckEnabledDisablesScheduleInitialCheckAndAllowsManualCheck(t *testing.T) {
	t.Parallel()

	var checks atomic.Int32
	httpClient, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checks.Add(1)
		switch r.URL.Path {
		case "/repos/org/repo/releases/tags/edge":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "edge",
				Assets: []githubAsset{
					{Name: "release-meta.json", BrowserDownloadURL: "https://example.test/meta"},
					{Name: "zavod-linux-amd64"},
					{Name: "SHA256SUMS"},
				},
			})
		case "/meta":
			_ = json.NewEncoder(w).Encode(releaseMeta{Tag: "edge", Version: "edge", Commit: commitOld})
		default:
			http.NotFound(w, r)
		}
	}))

	var mu sync.Mutex
	now := time.Date(2026, 6, 10, 12, 10, 0, 0, time.UTC)
	svc := New(Config{
		Repo:              "org/repo",
		APIBaseURL:        baseURL,
		ExecPath:          makeFakeExec(t, "current"),
		HTTPClient:        httpClient,
		DownloadClient:    httpClient,
		Current:           domain.UpdateBuildInfo{Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64"},
		Clock:             func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		PollInterval:      10 * time.Millisecond,
		InitialCheckDelay: 15 * time.Millisecond,
	})
	defer func() { _ = svc.Close() }()

	sub, err := svc.SubscribeUpdates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if sub.Initial().NextCheckAt == nil {
		t.Fatal("expected initial NextCheckAt to be scheduled")
	}

	// Disable before Start: NextCheckAt becomes nil, broadcasts, and neither startup nor scheduled ticks run.
	svc.SetAutoCheckEnabled(false)
	select {
	case ev := <-sub.Events():
		if ev.NextCheckAt != nil {
			t.Fatalf("broadcast NextCheckAt = %v, want nil when disabled", ev.NextCheckAt)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for SetAutoCheckEnabled(false) broadcast")
	}

	svc.Start(context.Background())
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()
	time.Sleep(60 * time.Millisecond)
	if checks.Load() != 0 {
		t.Fatalf("expected 0 automatic checks while disabled, got %d", checks.Load())
	}

	// Manual CheckForUpdates still works while auto-check is disabled.
	if _, err := svc.CheckForUpdates(context.Background()); err != nil {
		t.Fatalf("manual CheckForUpdates: %v", err)
	}
	if checks.Load() == 0 {
		t.Fatal("manual CheckForUpdates did not perform request")
	}
	if st := mustStatus(t, svc); st.NextCheckAt != nil {
		t.Fatalf("NextCheckAt after manual check while disabled = %v, want nil", st.NextCheckAt)
	}

	// Re-enabling restores NextCheckAt and broadcasts.
	svc.SetAutoCheckEnabled(true)
	if st := mustStatus(t, svc); st.NextCheckAt == nil {
		t.Fatal("expected NextCheckAt to be restored after SetAutoCheckEnabled(true)")
	}
}

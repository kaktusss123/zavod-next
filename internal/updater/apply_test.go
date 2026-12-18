package updater

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestApplyRetriesIncompletePublications(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		status     int
		wantCalls  int
		wantReason string
	}{
		{"release API unavailable", http.StatusServiceUnavailable, 1, "503"},
		{"missing release metadata asset", http.StatusOK, maxApplyPublishAttempts, "missing release-meta.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client, baseURL := newInProcessHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/repos/org/repo/releases/tags/edge" {
					t.Errorf("unexpected request to %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_ = json.NewEncoder(w).Encode(githubRelease{TagName: "edge", Prerelease: true})
				}
			}))
			svc := New(Config{
				Repo:          "org/repo",
				APIBaseURL:    baseURL,
				HTTPClient:    client,
				ExecPath:      makeFakeExec(t, "old-bin"),
				Current:       domain.UpdateBuildInfo{Version: "edge", Commit: commitOld, OS: "linux", Arch: "amd64"},
				TokenResolver: func(context.Context) string { return "" },
			})
			defer func() { _ = svc.Close() }()
			svc.retryDelay = -1

			target := domain.UpdateRelease{Tag: "edge", Commit: commitNew}
			svc.runApply(domain.UpdateChannelEdge, domain.ApplyUpdateOptions{}, target, "", nil)

			got := mustStatus(t, svc)
			if got.State != domain.UpdateStateError || !strings.Contains(got.LastError, tc.wantReason) {
				t.Fatalf("expected error containing %q, got %s %q", tc.wantReason, got.State, got.LastError)
			}
			if calls != tc.wantCalls {
				t.Fatalf("release requests = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}

package forge

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestReviewRefreshesAccessOnlyOnAuthFailure(t *testing.T) {
	const url = "https://github.com/sample/project/pull/17"
	failure := "HTTP 502: Bad Gateway"
	runner := &fakeRunner{bins: map[string]string{"gh": "gh"}, handler: func(req ExecRequest) ExecResult {
		if len(req.Args) > 0 && req.Args[0] == "api" {
			return ExecResult{ExitCode: 1, Stderr: []byte(failure)}
		}
		return ExecResult{Stdout: []byte("github.com\n  ✓ Logged in to github.com account example (keyring)\n")}
	}}
	client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ProbeStatus(t.Context(), nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReviewSnapshot(t.Context(), url); !errors.Is(err, errReviewUnknown) {
		t.Fatalf("temporary failure: %v", err)
	}
	if _, ok := client.CachedStatus(); !ok {
		t.Fatal("temporary review failure invalidated the status cache")
	}
	failure = "HTTP 401: Bad credentials"
	if _, _, err := client.CheckReview(t.Context(), url); !errors.Is(err, errReviewUnknown) {
		t.Fatalf("auth failure: %v", err)
	}
	if _, ok := client.CachedStatus(); ok {
		t.Fatal("access status is stale after a review authentication failure")
	}
}

func TestGitHubReview(t *testing.T) {
	const target = "https://github.com/sample/project/pull/17"
	const head = "0123456789012345678901234567890123456789"
	const review = `{"author":{"login":"other"},"state":"APPROVED","commit":{"oid":"` + head + `"},"submittedAt":"2026-01-01T00:00:00Z"}`
	for _, c := range []struct {
		nodes         string
		total         int
		want, unknown bool
	}{
		{"", 0, false, false},
		{review, 1, true, false},
		{strings.ReplaceAll(review, `{"oid":"`+head+`"}`, "null"), 1, false, false},
		{strings.ReplaceAll(review, "other", "author"), 1, false, false},
		{strings.ReplaceAll(review, head, "abcdef0123456789012345678901234567890123"), 1, false, false},
		{strings.ReplaceAll(review, "APPROVED", "PENDING"), 1, false, false},
		{"", 101, false, true},
		{"null", 1, false, true},
		{"{}", 1, false, true},
	} {
		runner := &fakeRunner{bins: map[string]string{"gh": "gh"}, handler: func(req ExecRequest) ExecResult {
			if !strings.Contains(strings.Join(req.Args, " "), "api graphql --hostname github.com") {
				t.Fatal(req.Args)
			}
			return ExecResult{Stdout: []byte(fmt.Sprintf(`{"data":{"repository":{"nameWithOwner":"sample/project","pullRequest":{"number":17,"author":{"login":"author"},"headRefOid":"%s","reviews":{"totalCount":%d,"nodes":[%s]}}}}}`, head, c.total, c.nodes))}
		}}
		client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
		if err != nil {
			t.Fatal(err)
		}
		sha, reviewed, err := client.CheckReview(t.Context(), target)
		if (err != nil) != c.unknown || reviewed != c.want || err == nil && sha != head {
			t.Errorf("review %s: got %q %v %v", c.nodes, sha, reviewed, err)
		}
	}
}

func TestReviewSnapshot(t *testing.T) {
	const head = "0123456789012345678901234567890123456789"
	const review = `{"id":"R","author":{"login":"other"},"state":"COMMENTED","commit":{"oid":"` + head + `"},"submittedAt":"2026-01-01T00:00:00Z"}`
	const commit = `"commit":{"oid":"` + head + `"}`
	noAuthor := strings.ReplaceAll(review, `{"login":"other"}`, "null")
	previous := strings.ReplaceAll(strings.ReplaceAll(noAuthor, head, strings.Repeat("a", 40)), `"R"`, `"previous"`)
	unbound := strings.ReplaceAll(strings.ReplaceAll(review, commit, `"commit":null`), `"R"`, `"unbound"`)
	for _, tc := range []struct {
		nodes                      string
		count, published, versions int
		fail                       bool
	}{
		{review, 1, 1, 1, false},
		{previous + "," + unbound, 2, 2, 0, false},
		{previous + "," + unbound + "," + review, 3, 3, 1, false},
		{noAuthor, 1, 0, 0, true},
		{strings.ReplaceAll(review, commit+",", ""), 1, 0, 0, true},
		{strings.ReplaceAll(review, head, "invalid"), 1, 0, 0, true},
		{review, 105, 0, 0, true},
		{strings.ReplaceAll(review, "COMMENTED", "PENDING"), 1, 0, 0, false},
		{strings.ReplaceAll(review, "COMMENTED", "DISMISSED"), 1, 1, 0, false},
		{strings.ReplaceAll(review, "other", "author"), 1, 1, 0, false},
		{strings.ReplaceAll(review, head, strings.Repeat("a", 40)), 1, 1, 0, false},
		{strings.ReplaceAll(review, `"R"`, `""`), 1, 0, 0, true},
		{review + "," + review, 2, 0, 0, true},
		{review + "," + strings.ReplaceAll(review, `"R"`, `"S"`), 2, 2, 2, false},
	} {
		runner := &fakeRunner{bins: map[string]string{"gh": "gh"}, handler: func(req ExecRequest) ExecResult {
			if !strings.Contains(strings.Join(req.Args, " "), "nodes { id ") {
				t.Fatal("query lacks review id")
			}
			return ExecResult{Stdout: []byte(fmt.Sprintf(`{"data":{"repository":{"nameWithOwner":"sample/project","pullRequest":{"number":17,"author":{"login":"author"},"headRefOid":"%s","reviews":{"totalCount":%d,"nodes":[%s]}}}}}`, head, tc.count, tc.nodes))}
		}}
		client, err := NewClient(t.TempDir(), WithRunner(runner), WithHomeDir(func() (string, error) { return t.TempDir(), nil }))
		if err != nil {
			t.Fatal(err)
		}
		snap, err := client.ReviewSnapshot(t.Context(), "https://github.com/sample/project/pull/17")
		if (err != nil) != tc.fail || len(snap.Versions) != tc.versions || len(snap.Published) != tc.published {
			t.Fatalf("%s: %+v %v", tc.nodes, snap, err)
		}
	}
}

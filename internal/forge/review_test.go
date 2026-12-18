package forge

import (
	"fmt"
	"strings"
	"testing"
)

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

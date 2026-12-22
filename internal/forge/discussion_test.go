package forge

import (
	"slices"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const githubDiscussion = `{"data":{"viewer":{"login":"me"},"repo":{"path":"org/app","item":{
 "number":17,"head":"0123456789012345678901234567890123456789","state":"OPEN",
 "comments":{"pageInfo":{"hasNextPage":false},"nodes":[
  {"id":"own","author":{"login":"Me"},"body":"my response","createdAt":"2026-01-01T00:00:00Z"},
  {"id":"general","author":{"login":"sam"},"body":"a question","createdAt":"2026-01-01T00:00:05Z"}]},
 "reviews":{"pageInfo":{"hasNextPage":false},"nodes":[
  {"id":"draft","state":"PENDING"},
  {"id":"review","state":"CHANGES_REQUESTED","author":{"login":"sam"},"body":"please fix","createdAt":"2026-01-01T00:00:02Z"}]},
 "reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[
  {"comments":{"pageInfo":{"hasNextPage":false},"nodes":[
    {"id":"reply","state":"SUBMITTED","author":{"login":"alex"},"body":"see earlier revision","path":"src/main.go","createdAt":"2026-01-01T00:00:04Z"}
  ]}}]}
}}}}`

func TestDiscussionSnapshotGitHub(t *testing.T) {
	target := domain.ChangeRequest{Source: domain.ChangeRequestSourceManual, Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "org/app", Number: 17}
	runner := &fakeRunner{bins: map[string]string{"gh": "gh"}, handler: func(req ExecRequest) ExecResult {
		args := strings.Join(req.Args, " ")
		for _, want := range []string{"api graphql --hostname github.com", "reviewThreads", "comments", "reviews", "number=17"} {
			if !strings.Contains(args, want) {
				t.Fatal(args)
			}
		}
		return ExecResult{Stdout: []byte(githubDiscussion)}
	}}
	c, err := NewClient(t.TempDir(), WithRunner(runner))
	if err != nil {
		t.Fatal(err)
	}
	snap, err := c.DiscussionSnapshot(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Closed || len(snap.Published) != 4 || !slices.Contains(snap.Published, "own") || slices.Contains(snap.Published, "draft") {
		t.Fatalf("wrong cursor: %v", snap.Published)
	}
	if len(snap.Versions) != 3 || len(snap.Text) != 3 || snap.Versions[0].ID != "review" || snap.Versions[1].ID != "reply" || snap.Versions[2].ID != "general" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	for _, s := range []string{"alex", "src/main.go", "see earlier revision"} {
		if !strings.Contains(snap.Text["reply"], s) {
			t.Fatal(snap.Text)
		}
	}
}

const gitlabDiscussion = `{"data":{"viewer":{"login":"me"},"repo":{"path":"org/core/app","item":{
 "iid":"17","head":"0123456789012345678901234567890123456789","state":"opened",
 "comments":{"pageInfo":{"hasNextPage":false},"nodes":[
  {"id":"own","author":{"login":"me"},"body":"mine","system":false,"createdAt":"2026-01-01T00:00:00Z"},
  {"id":"push","author":{"login":"someone"},"system":true,"systemNoteMetadata":{"action":"commit"},"body":"added commit","createdAt":"2026-01-01T00:00:01Z"},
  {"id":"reply","author":{"login":"reviewer"},"system":false,"body":"please fix","position":{"filePath":"main.go"},"createdAt":"2026-01-01T00:00:02Z"},
  {"id":"approved","author":{"login":"sam"},"system":true,"systemNoteMetadata":{"action":"approved"},"body":"approved","createdAt":"2026-01-01T00:00:03Z"}
 ]}
}}}}`

func TestDiscussionSnapshotGitLab(t *testing.T) {
	target := domain.ChangeRequest{Source: domain.ChangeRequestSourceManual, Provider: domain.ForgeProviderGitLab, Host: "git.example", RepoPath: "org/core/app", Number: 17}
	runner := &fakeRunner{bins: map[string]string{"glab": "glab"}, handler: func(req ExecRequest) ExecResult {
		args := strings.Join(req.Args, " ")
		for _, want := range []string{"api graphql --hostname git.example", "notes", "repo=org/core/app", "number=17", "currentUser"} {
			if !strings.Contains(args, want) {
				t.Fatal(args)
			}
		}
		return ExecResult{Stdout: []byte(gitlabDiscussion)}
	}}
	c, err := NewClient(t.TempDir(), WithRunner(runner))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.DiscussionSnapshot(t.Context(), target); err == nil || len(runner.calls) > 0 {
		t.Fatal("untrusted host was accepted")
	}
	c.knownGitLab["git.example"] = struct{}{}
	snap, err := c.DiscussionSnapshot(t.Context(), target)
	if err != nil || snap.Closed || len(snap.Versions) != 2 || snap.Versions[0].ID != "reply" || !strings.Contains(snap.Text["reply"], "main.go") || snap.Versions[1].State != "APPROVED" || len(snap.Published) != 4 {
		t.Fatalf("got %+v %v", snap, err)
	}
}

func TestDiscussionSnapshotClosureAndIncompleteSources(t *testing.T) {
	var reply string
	runner := &fakeRunner{bins: map[string]string{"glab": "glab", "gh": "gh"}, handler: func(ExecRequest) ExecResult { return ExecResult{Stdout: []byte(reply)} }}
	c, err := NewClient(t.TempDir(), WithRunner(runner))
	if err != nil {
		t.Fatal(err)
	}
	gh := domain.ChangeRequest{Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "org/app", Number: 17, Source: domain.ChangeRequestSourceManual}
	gl := domain.ChangeRequest{Provider: domain.ForgeProviderGitLab, Host: "gitlab.com", RepoPath: "org/core/app", Number: 17, Source: domain.ChangeRequestSourceManual}
	last := strings.LastIndex(githubDiscussion, "false")
	for _, tc := range []struct {
		target   domain.ChangeRequest
		response string
		closed   bool
	}{
		{gh, strings.Replace(githubDiscussion, "OPEN", "CLOSED", 1), true},
		{gl, strings.Replace(gitlabDiscussion, "opened", "merged", 1), true},
		{gh, strings.Replace(githubDiscussion, "org/app", "other/app", 1), false},
		{gh, strings.Replace(githubDiscussion, `"viewer":{"login":"me"}`, `"viewer":null`, 1), false},
		{gh, strings.Replace(githubDiscussion, `"reply"`, `"review"`, 1), false},
		{gh, strings.Replace(githubDiscussion, `"data":`, `"errors":[{"message":"private text"}],"data":`, 1), false},
		{gh, githubDiscussion[:last] + strings.Replace(githubDiscussion[last:], "false", "true", 1), false},
		{gl, strings.Replace(gitlabDiscussion, `"iid":"17"`, `"iid":"18"`, 1), false},
		{gl, strings.Replace(gitlabDiscussion, `"hasNextPage":false`, `"hasNextPage":true`, 1), false},
		{gl, strings.Replace(gitlabDiscussion, `"body":"please fix"`, `"body":null`, 1), false},
	} {
		reply = tc.response
		got, err := c.DiscussionSnapshot(t.Context(), tc.target)
		if (err == nil) != tc.closed || got.Closed != tc.closed || len(got.Versions)+len(got.Published)+len(got.Text) != 0 || err != nil && strings.Contains(err.Error(), "private text") {
			t.Fatalf("got %+v %v for %s", got, err, reply)
		}
	}
	gh.Source = domain.ChangeRequestSourceMessage
	before := len(runner.calls)
	if _, err := c.DiscussionSnapshot(t.Context(), gh); err == nil || len(runner.calls) != before {
		t.Fatal("unconfirmed link queried")
	}
}

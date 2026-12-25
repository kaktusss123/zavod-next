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
	target := domain.ChangeRequest{Source: domain.ChangeRequestSourceMessage, Provider: domain.ForgeProviderGitLab, Host: "git.example", RepoPath: "org/core/app", Number: 17}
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
	for _, src := range []domain.ChangeRequestSource{domain.ChangeRequestSourceBranch, domain.ChangeRequestSourceAction} {
		gh.Source = src
		reply = githubDiscussion
		if snap, err := c.DiscussionSnapshot(t.Context(), gh); err != nil || len(snap.Versions) != 3 {
			t.Fatalf("source %q failed: %+v %v", src, snap, err)
		}
		gl.Source = src
		reply = gitlabDiscussion
		if snap, err := c.DiscussionSnapshot(t.Context(), gl); err != nil || len(snap.Versions) != 2 {
			t.Fatalf("gitlab source %q failed: %+v %v", src, snap, err)
		}
	}
	gh.Source = domain.ChangeRequestSourceEvent
	before := len(runner.calls)
	if _, err := c.DiscussionSnapshot(t.Context(), gh); err == nil || len(runner.calls) != before {
		t.Fatal("unconfirmed link queried")
	}
}

func TestDiscussionSnapshotGitHubCI(t *testing.T) {
	target := domain.ChangeRequest{
		Source: domain.ChangeRequestSourceManual, Provider: domain.ForgeProviderGitHub,
		Host: "github.com", RepoPath: "org/app", Number: 17,
	}
	const head = "0123456789012345678901234567890123456789"
	const response = `{"data":{"viewer":{"login":"me"},"repo":{"path":"org/app","item":{
 "number":17,"head":"` + head + `","state":"OPEN",
 "comments":{"pageInfo":{"hasNextPage":false},"nodes":[
  {"id":"c1","author":{"login":"sam"},"body":"check this","createdAt":"2026-01-01T00:00:05Z"}
 ]},
 "reviews":{"pageInfo":{"hasNextPage":false},"nodes":[]},
 "reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[]},
 "commits":{"nodes":[{"commit":{"oid":"` + head + `","statusCheckRollup":{"contexts":{
  "pageInfo":{"hasNextPage":false},
  "nodes":[
   {"__typename":"CheckRun","id":"CR_1","databaseId":101,"name":"unit-tests","status":"COMPLETED","conclusion":"FAILURE","completedAt":"2026-01-01T00:00:03Z"},
   {"__typename":"CheckRun","id":"CR_2","databaseId":0,"name":"e2e","status":"COMPLETED","conclusion":"TIMED_OUT","completedAt":null},
   {"__typename":"CheckRun","id":"CR_8","databaseId":108,"name":"startup","status":"COMPLETED","conclusion":"STARTUP_FAILURE","completedAt":"2026-01-01T00:00:03Z"},
   {"__typename":"CheckRun","id":"CR_9","databaseId":109,"name":"policy","status":"COMPLETED","conclusion":"ACTION_REQUIRED","completedAt":"2026-01-01T00:00:03Z"},
   {"__typename":"CheckRun","id":"CR_3","databaseId":103,"name":"lint","status":"COMPLETED","conclusion":"SUCCESS","completedAt":"2026-01-01T00:00:01Z"},
   {"__typename":"CheckRun","id":"CR_4","databaseId":104,"name":"cancelled-job","status":"COMPLETED","conclusion":"CANCELLED","completedAt":"2026-01-01T00:00:02Z"},
   {"__typename":"CheckRun","id":"CR_5","databaseId":105,"name":"skipped-job","status":"COMPLETED","conclusion":"SKIPPED","completedAt":"2026-01-01T00:00:02Z"},
   {"__typename":"CheckRun","id":"CR_6","databaseId":106,"name":"neutral-job","status":"COMPLETED","conclusion":"NEUTRAL","completedAt":"2026-01-01T00:00:02Z"},
   {"__typename":"CheckRun","id":"CR_7","databaseId":107,"name":"running-job","status":"IN_PROGRESS","conclusion":"FAILURE","completedAt":null},
   {"__typename":"StatusContext","id":"SC_1","context":"ci/build","state":"FAILURE","createdAt":"2026-01-01T00:00:04Z"},
   {"__typename":"StatusContext","id":"SC_2","context":"ci/deploy","state":"ERROR","createdAt":"2026-01-01T00:00:06Z"},
   {"__typename":"StatusContext","id":"SC_3","context":"ci/ok","state":"SUCCESS","createdAt":"2026-01-01T00:00:01Z"}
  ]
 }}}}]}
}}}}`
	var reply string
	runner := &fakeRunner{bins: map[string]string{"gh": "gh"}, handler: func(req ExecRequest) ExecResult {
		if !strings.Contains(strings.Join(req.Args, " "), "statusCheckRollup") {
			t.Fatalf("missing statusCheckRollup in query: %v", req.Args)
		}
		return ExecResult{Stdout: []byte(reply)}
	}}
	c, err := NewClient(t.TempDir(), WithRunner(runner))
	if err != nil {
		t.Fatal(err)
	}

	reply = response
	snap, err := c.DiscussionSnapshot(t.Context(), target)
	if err != nil {
		t.Fatalf("DiscussionSnapshot failed: %v", err)
	}
	wantIDs := []string{
		"ci:gh:check:101",
		"ci:gh:check:108",
		"ci:gh:check:109",
		"ci:gh:status:SC_1",
		"c1",
		"ci:gh:status:SC_2",
		"ci:gh:check:CR_2",
	}
	if len(snap.Versions) != len(wantIDs) {
		t.Fatalf("versions = %+v, want %v", snap.Versions, wantIDs)
	}
	for i, wantID := range wantIDs {
		if snap.Versions[i].ID != wantID {
			t.Fatalf("version[%d] = %+v, want ID %s", i, snap.Versions[i], wantID)
		}
		if !slices.Contains(snap.Published, wantID) {
			t.Fatalf("Published missing %s: %v", wantID, snap.Published)
		}
		if strings.HasPrefix(wantID, "ci:") && snap.Versions[i].State != domain.ScheduleVersionCIFailed {
			t.Fatalf("version[%d].State = %q, want %q", i, snap.Versions[i].State, domain.ScheduleVersionCIFailed)
		}
	}
	if !strings.Contains(snap.Text["ci:gh:check:101"], "unit-tests") || !strings.Contains(snap.Text["ci:gh:check:101"], "FAILURE") {
		t.Fatalf("unexpected check text: %q", snap.Text["ci:gh:check:101"])
	}
	if !strings.Contains(snap.Text["ci:gh:status:SC_1"], "ci/build") || !strings.Contains(snap.Text["ci:gh:status:SC_1"], "FAILURE") {
		t.Fatalf("unexpected status text: %q", snap.Text["ci:gh:status:SC_1"])
	}

	// statusCheckRollup: null is valid and emits no CI failures.
	reply = `{"data":{"viewer":{"login":"me"},"repo":{"path":"org/app","item":{
 "number":17,"head":"` + head + `","state":"OPEN",
 "comments":{"pageInfo":{"hasNextPage":false},"nodes":[]},
 "reviews":{"pageInfo":{"hasNextPage":false},"nodes":[]},
 "reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[]},
 "commits":{"nodes":[{"commit":{"oid":"` + head + `","statusCheckRollup":null}}]}
}}}}`
	snap, err = c.DiscussionSnapshot(t.Context(), target)
	if err != nil || len(snap.Versions) != 0 || len(snap.Published) != 0 {
		t.Fatalf("null rollup got %+v %v", snap, err)
	}

	// Mismatched commit.oid ignores statusCheckRollup completely.
	reply = strings.Replace(response, `"oid":"`+head+`"`, `"oid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`, 1)
	snap, err = c.DiscussionSnapshot(t.Context(), target)
	if err != nil || len(snap.Versions) != 1 || snap.Versions[0].ID != "c1" {
		t.Fatalf("mismatched oid got %+v %v", snap, err)
	}

	// Incomplete contexts page fails closed when oid matches head.
	reply = strings.Replace(response, `"statusCheckRollup":{"contexts":{`+"\n"+`  "pageInfo":{"hasNextPage":false}`, `"statusCheckRollup":{"contexts":{`+"\n"+`  "pageInfo":{"hasNextPage":true}`, 1)
	if _, err := c.DiscussionSnapshot(t.Context(), target); err == nil {
		t.Fatal("expected error for incomplete statusCheckRollup contexts")
	}
}

func TestDiscussionSnapshotGitLabCI(t *testing.T) {
	target := domain.ChangeRequest{
		Source: domain.ChangeRequestSourceMessage, Provider: domain.ForgeProviderGitLab,
		Host: "git.example", RepoPath: "org/core/app", Number: 17,
	}
	const head = "0123456789012345678901234567890123456789"
	makeResp := func(pipelineJSON string) string {
		return `{"data":{"viewer":{"login":"me"},"repo":{"path":"org/core/app","item":{
 "iid":"17","head":"` + head + `","state":"opened",
 "headPipeline":` + pipelineJSON + `,
 "comments":{"pageInfo":{"hasNextPage":false},"nodes":[]}
}}}}`
	}
	var reply string
	runner := &fakeRunner{bins: map[string]string{"glab": "glab"}, handler: func(req ExecRequest) ExecResult {
		if !strings.Contains(strings.Join(req.Args, " "), "headPipeline") {
			t.Fatalf("missing headPipeline in query: %v", req.Args)
		}
		return ExecResult{Stdout: []byte(reply)}
	}}
	c, err := NewClient(t.TempDir(), WithRunner(runner))
	if err != nil {
		t.Fatal(err)
	}
	c.knownGitLab["git.example"] = struct{}{}

	// RUNNING, SUCCESS, and null emit nothing.
	for _, pipeline := range []string{
		`null`,
		`{"id":"gid://gitlab/Ci::Pipeline/10","status":"RUNNING","finishedAt":null}`,
		`{"id":"gid://gitlab/Ci::Pipeline/10","status":"SUCCESS","finishedAt":"2026-01-01T00:01:00Z"}`,
	} {
		reply = makeResp(pipeline)
		snap, err := c.DiscussionSnapshot(t.Context(), target)
		if err != nil || len(snap.Versions) != 0 || len(snap.Published) != 0 {
			t.Fatalf("pipeline %s got %+v %v", pipeline, snap, err)
		}
	}

	// FAILED pipeline (including Merged Results Pipelines / Merge Trains whose merge commit SHA differs from diffHeadSha)
	// emits a stable ID including finishedAt, and a retry updating finishedAt produces a new ID.
	reply = makeResp(`{"id":"gid://gitlab/Ci::Pipeline/10","status":"FAILED","finishedAt":"2026-01-01T00:05:00Z"}`)
	snap1, err := c.DiscussionSnapshot(t.Context(), target)
	if err != nil || len(snap1.Versions) != 1 || len(snap1.Published) != 1 {
		t.Fatalf("failed pipeline got %+v %v", snap1, err)
	}
	want1 := "ci:gl:gid://gitlab/Ci::Pipeline/10:2026-01-01T00:05:00Z"
	if snap1.Versions[0].ID != want1 || snap1.Versions[0].State != domain.ScheduleVersionCIFailed || snap1.Published[0] != want1 {
		t.Fatalf("unexpected failed pipeline version: %+v published=%v", snap1.Versions[0], snap1.Published)
	}
	if snap1.Text[want1] != "CI_FAILED GitLab pipeline gid://gitlab/Ci::Pipeline/10 (FAILED)" {
		t.Fatalf("unexpected text: %q", snap1.Text[want1])
	}

	reply = makeResp(`{"id":"gid://gitlab/Ci::Pipeline/10","status":"FAILED","finishedAt":"2026-01-01T00:12:00Z"}`)
	snap2, err := c.DiscussionSnapshot(t.Context(), target)
	if err != nil || len(snap2.Versions) != 1 || snap2.Versions[0].ID == want1 {
		t.Fatalf("retry pipeline should produce new ID: %+v %v", snap2, err)
	}

	// Nil finishedAt is still accepted safely (and extra sha fields on merged-result pipelines are ignored).
	reply = makeResp(`{"id":"gid://gitlab/Ci::Pipeline/11","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","status":"FAILED","finishedAt":null}`)
	snap3, err := c.DiscussionSnapshot(t.Context(), target)
	if err != nil || len(snap3.Versions) != 1 || snap3.Versions[0].ID != "ci:gl:gid://gitlab/Ci::Pipeline/11" || snap3.Versions[0].SubmittedAt != nil {
		t.Fatalf("merged-result / nil finishedAt got %+v %v", snap3, err)
	}
}

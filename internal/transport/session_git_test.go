package transport_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestSessionGitLocalAndThroughHub(t *testing.T) {
	server, nodes := connectedWorkspaceNodes(t)
	for _, node := range nodes {
		t.Run(node.nodeID, func(t *testing.T) {
			repo := t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
					"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			git("init", "-b", "main")
			git("commit", "--allow-empty", "-m", "release")
			git("branch", "release")
			git("commit", "--allow-empty", "-m", "development")
			root := server.URL + "/api/nodes/" + node.nodeID
			status, headers, raw := httpGetWithHeaders(t, root+"/projects/branches?path="+url.QueryEscape(repo))
			var branches api.ProjectBranches
			if status != http.StatusOK || headers.Get("Cache-Control") != "no-store" || json.Unmarshal(raw, &branches) != nil ||
				branches.Kind != api.ProjectKindRepo || branches.Current != "main" || branches.Upstream != "" ||
				branches.Truncated || !slices.Contains(branches.Branches, "refs/heads/release") {
				t.Fatalf("branches: %d %s", status, raw)
			}
			meta, err := node.store.NodeMeta(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			address := root + "/commands/" + meta.NodeEpoch + "/" + uuid.NewString()
			body := map[string]any{"harness": "codex", "worktreeBranch": "feat/test", "projectPaths": []string{repo}, "syncRepos": true}
			request := map[string]any{"operation": "create_session", "body": body}
			status, raw = httpJSON(t, http.MethodPost, address, nil, request)
			var failure api.ErrorResponse
			if status != http.StatusBadRequest || json.Unmarshal(raw, &failure) != nil ||
				failure.Preparation == nil || failure.Preparation.Path != repo || failure.Preparation.Reason != "no_upstream" {
				t.Fatalf("expected a recoverable upstream error: %d %s", status, raw)
			}
			if status, _, _ := httpGetWithHeaders(t, address); status != http.StatusNotFound {
				t.Fatalf("expected no receipt for unprepared session, got %d", status)
			}
			body["baseByProject"] = map[string]string{repo: "refs/heads/release"}
			receipt := readIntakeResponse(t, address, request)
			if receipt.SessionId == nil || receipt.Replayed || git("rev-parse", "feat/test") != git("rev-parse", "release") {
				t.Fatalf("worktree on wrong base: %+v", receipt)
			}
			if replay := readIntakeResponse(t, address, request); !replay.Replayed || replay.SessionId == nil || *replay.SessionId != *receipt.SessionId {
				t.Fatalf("bad replay: %+v", replay)
			}
			body["worktreeBranch"] = "feat/direct"
			key := map[string]string{"Idempotency-Key": uuid.NewString()}
			status, raw = httpJSON(t, http.MethodPost, root+"/sessions", key, body)
			if status != http.StatusCreated || git("rev-parse", "feat/direct") != git("rev-parse", "release") || git("branch", "--show-current") != "main" {
				t.Fatalf("direct create: %d %s", status, raw)
			}
			delete(body, "baseByProject")
			if status, _ := httpJSON(t, http.MethodPost, root+"/sessions", key, body); status != http.StatusConflict {
				t.Fatalf("changed base reused command key: %d", status)
			}
		})
	}
}

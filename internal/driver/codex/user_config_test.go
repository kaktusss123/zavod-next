package codex

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestParseCodexUserConfig(t *testing.T) {
	input := "\xef\xbb\xbf" + `
# Leading comment
model = "gpt-5.4" # preferred model
model_reasoning_effort = 'xhigh' # literal string
approval_policy = "on-request"

[profiles.fast]
model = "o3"
model_reasoning_effort = "low"
approval_policy = "never"
`
	got := parseCodexUserConfig([]byte(input))
	want := codexUserConfig{
		model:                "gpt-5.4",
		modelReasoningEffort: "xhigh",
		approvalPolicy:       "on-request",
	}
	if got != want {
		t.Fatalf("parseCodexUserConfig = %+v, want %+v", got, want)
	}

	// Hash inside quotes is preserved; structured inline tables and multiline strings are ignored.
	edge := `
model = "custom#model" # trailing comment
approval_policy = { reject = { sandbox_approval = true } }
model_reasoning_effort = """
high
"""
`
	gotEdge := parseCodexUserConfig([]byte(edge))
	if gotEdge.model != "custom#model" || gotEdge.approvalPolicy != "" || gotEdge.modelReasoningEffort != "" {
		t.Fatalf("parseCodexUserConfig edge = %+v", gotEdge)
	}
}

func TestResolveApprovalAndSandboxPreservesNativeConfigWhenEmpty(t *testing.T) {
	wsDir := t.TempDir()
	proj1 := t.TempDir()
	proj2 := t.TempDir()

	t.Run("empty mode workspace only omits overrides", func(t *testing.T) {
		spec := domain.LaunchSpec{WorkspaceDir: wsDir}
		cwd := effectiveCodexCwd(spec)
		ap, sb, reviewer, policy := resolveApprovalAndSandbox(spec.PermissionMode, cwd, spec.WorkspaceDir, spec.Projects)
		if ap != "" || sb != "" || reviewer != "" || policy != nil {
			t.Fatalf("got (%q, %q, %q, %+v), want empty/nil", ap, sb, reviewer, policy)
		}

		params := newTurnStartParams(spec, nil, "thr-1", "msg-1", "gpt-5.4")
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		if _, hasAP := obj["approvalPolicy"]; hasAP {
			t.Fatalf("turn/start unexpectedly included approvalPolicy: %s", raw)
		}
		if _, hasAR := obj["approvalsReviewer"]; hasAR {
			t.Fatalf("turn/start unexpectedly included approvalsReviewer: %s", raw)
		}
		if _, hasSP := obj["sandboxPolicy"]; hasSP {
			t.Fatalf("turn/start unexpectedly included sandboxPolicy: %s", raw)
		}
	})

	t.Run("empty mode single project covered by cwd omits overrides", func(t *testing.T) {
		spec := domain.LaunchSpec{
			WorkspaceDir: wsDir,
			Projects:     []domain.ProjectRef{{CanonicalPath: proj1}},
		}
		cwd := effectiveCodexCwd(spec)
		if cwd != proj1 {
			t.Fatalf("effectiveCodexCwd = %q, want %q", cwd, proj1)
		}
		ap, sb, reviewer, policy := resolveApprovalAndSandbox(spec.PermissionMode, cwd, spec.WorkspaceDir, spec.Projects)
		if ap != "" || sb != "" || reviewer != "" || policy != nil {
			t.Fatalf("got (%q, %q, %q, %+v), want empty/nil", ap, sb, reviewer, policy)
		}
	})

	t.Run("empty mode multiple projects keeps workspaceWrite roots on turn start", func(t *testing.T) {
		spec := domain.LaunchSpec{
			WorkspaceDir: wsDir,
			Projects: []domain.ProjectRef{
				{CanonicalPath: proj1},
				{CanonicalPath: proj2},
			},
		}
		cwd := effectiveCodexCwd(spec)
		ap, sb, reviewer, policy := resolveApprovalAndSandbox(spec.PermissionMode, cwd, spec.WorkspaceDir, spec.Projects)
		if ap != "" || sb != "" || reviewer != "" {
			t.Fatalf("expected empty thread approval/sandbox/reviewer, got (%q, %q, %q)", ap, sb, reviewer)
		}
		wantPolicy := &sandboxPolicy{
			Type:          "workspaceWrite",
			WritableRoots: []string{wsDir, proj1, proj2},
		}
		if !reflect.DeepEqual(policy, wantPolicy) {
			t.Fatalf("sandboxPolicy = %+v, want %+v", policy, wantPolicy)
		}
	})

	t.Run("explicit modes map approvalPolicy, sandbox, and approvalsReviewer", func(t *testing.T) {
		cases := []struct {
			mode         string
			wantAP       string
			wantSB       string
			wantReviewer string
			wantPolicy   string
		}{
			{"read-only", "on-request", "read-only", "user", "readOnly"},
			{"on-request", "on-request", "workspace-write", "user", "workspaceWrite"},
			{"auto", "on-request", "workspace-write", "auto_review", "workspaceWrite"},
			{"never", "never", "danger-full-access", "", "dangerFullAccess"},
			{"untrusted", "untrusted", "workspace-write", "", "workspaceWrite"},
		}
		for _, tc := range cases {
			ap, sb, reviewer, policy := resolveApprovalAndSandbox(tc.mode, wsDir, wsDir, nil)
			if ap != tc.wantAP || sb != tc.wantSB || reviewer != tc.wantReviewer || policy == nil || policy.Type != tc.wantPolicy {
				t.Fatalf("mode %q: got (%q, %q, %q, %+v), want (%q, %q, %q, %q)", tc.mode, ap, sb, reviewer, policy, tc.wantAP, tc.wantSB, tc.wantReviewer, tc.wantPolicy)
			}
		}
	})

	t.Run("linked worktree includes parent common git dir in writable roots", func(t *testing.T) {
		tmp := t.TempDir()
		repoDir := filepath.Join(tmp, "repo")
		wtDir := filepath.Join(tmp, "session", "worktrees", "repo")
		if err := os.MkdirAll(repoDir, 0o755); err != nil {
			t.Fatal(err)
		}
		runGit := func(dir string, args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Test",
				"GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=Test",
				"GIT_COMMITTER_EMAIL=test@example.com",
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		runGit(repoDir, "init", "-b", "main")
		if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(repoDir, "add", "README.md")
		runGit(repoDir, "commit", "-m", "init")
		runGit(repoDir, "worktree", "add", "-b", "feat/wt", wtDir)

		canonicalWT, err := filepath.EvalSymlinks(wtDir)
		if err != nil {
			t.Fatal(err)
		}
		wantCommonGitDir, err := filepath.EvalSymlinks(filepath.Join(repoDir, ".git"))
		if err != nil {
			t.Fatal(err)
		}
		spec := domain.LaunchSpec{
			WorkspaceDir: wsDir,
			Projects:     []domain.ProjectRef{{CanonicalPath: canonicalWT}},
		}
		cwd := effectiveCodexCwd(spec)
		_, _, _, policy := resolveApprovalAndSandbox("", cwd, spec.WorkspaceDir, spec.Projects)
		wantPolicy := &sandboxPolicy{
			Type:          "workspaceWrite",
			WritableRoots: []string{wsDir, canonicalWT, wantCommonGitDir},
		}
		if !reflect.DeepEqual(policy, wantPolicy) {
			t.Fatalf("sandboxPolicy = %+v, want %+v", policy, wantPolicy)
		}
	})
}

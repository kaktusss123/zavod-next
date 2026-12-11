package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func runGitWT(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func TestSessionLinkedWorktreesDiscoveryDiffAndIsolation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "zavod.db")
	st, err := store.Open(ctx, dbPath, store.WithNodeID("node-1"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	insp := workspace.New(filepath.Join(tmp, "sessions"))
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: insp,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}

	// Create a primary repo on `main` plus two linked worktrees (one for session A, one for session B).
	repoDir := filepath.Join(tmp, "repos", "zavod-next")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGitWT(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGitWT(t, repoDir, "add", "README.md")
	runGitWT(t, repoDir, "commit", "-m", "initial")

	wtA := filepath.Join(tmp, "tasks", "WEB-47", "zavod-next")
	wtB := filepath.Join(tmp, "tasks", "OTHER-99", "zavod-next")
	runGitWT(t, repoDir, "worktree", "add", "-b", "feat/WEB-47", wtA)
	runGitWT(t, repoDir, "worktree", "add", "-b", "feat/OTHER-99", wtB)

	// Commit 1 change ahead of main in wtA, plus leave an unstaged edit.
	if err := os.WriteFile(filepath.Join(wtA, "feature.txt"), []byte("committed\n"), 0o600); err != nil {
		t.Fatalf("write feature.txt: %v", err)
	}
	runGitWT(t, wtA, "add", "feature.txt")
	runGitWT(t, wtA, "commit", "-m", "add feature")
	if err := os.WriteFile(filepath.Join(wtA, "README.md"), []byte("hello from wtA\n"), 0o600); err != nil {
		t.Fatalf("edit README in wtA: %v", err)
	}
	// Also dirty wtB to ensure cross-session isolation.
	if err := os.WriteFile(filepath.Join(wtB, "README.md"), []byte("hello from wtB\n"), 0o600); err != nil {
		t.Fatalf("edit README in wtB: %v", err)
	}

	// Create two sessions both attached to the primary repo.
	repoRef, err := insp.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	sessA, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-a",
		Harness:   "agy",
		Projects:  []domain.ProjectRef{repoRef},
	})
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	sessB, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-b",
		Harness:   "agy",
		Projects:  []domain.ProjectRef{repoRef},
	})
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}

	// Before any tool calls mention wtA, InspectWorkspace must not attach foreign worktrees.
	viewBefore, err := eng.InspectWorkspace(ctx, sessA.Session.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace before tool call: %v", err)
	}
	if len(viewBefore.Projects) != 1 || len(viewBefore.Projects[0].Worktrees) != 0 {
		t.Fatalf("expected 0 worktrees before tool calls, got %+v", viewBefore.Projects)
	}

	// Emit a tool_call in session A mimicking `agent-kit task ensure` output (BEFORE any edit/write!).
	canonicalWTA, err := filepath.EvalSymlinks(wtA)
	if err != nil {
		t.Fatalf("EvalSymlinks wtA: %v", err)
	}
	tcPayload, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "tc-ensure",
		Name:       "run_command",
		Category:   domain.ToolCallCategoryBash,
		Status:     domain.ToolCallStatusCompleted,
		Output:     `{"status":"created","worktree":"` + canonicalWTA + `","branch":"feat/WEB-47"}`,
	})
	if _, err := st.AppendEvents(ctx, sessA.Session.ID, []domain.NewStreamEvent{{
		StreamID:    "root",
		TurnID:      "turn-1",
		Kind:        domain.StreamEventKindToolCall,
		PayloadJSON: tcPayload,
	}}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	// Session A now discovers ONLY wtA (not wtB) with branch, aheadCount=1, dirty=true, taskRef=WEB-47.
	viewA, err := eng.InspectWorkspace(ctx, sessA.Session.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace A: %v", err)
	}
	if len(viewA.Projects) != 1 || len(viewA.Projects[0].Worktrees) != 1 {
		t.Fatalf("expected 1 nested worktree for session A, got %+v", viewA.Projects)
	}
	gotWT := viewA.Projects[0].Worktrees[0]
	if gotWT.Branch != "feat/WEB-47" || gotWT.AheadCount != 1 || gotWT.BaseBranch != "main" || !gotWT.Dirty || gotWT.AgentKitTaskRef != "WEB-47" {
		t.Fatalf("unexpected worktree status: %+v", gotWT)
	}
	if strings.Contains(gotWT.Name, "/") {
		t.Fatalf("worktree filter name must be a single path segment, got %q", gotWT.Name)
	}

	// Session B still sees 0 worktrees (no cross-session leakage!).
	viewB, err := eng.InspectWorkspace(ctx, sessB.Session.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace B: %v", err)
	}
	if len(viewB.Projects) != 1 || len(viewB.Projects[0].Worktrees) != 0 {
		t.Fatalf("session B must not see session A's worktree, got %+v", viewB.Projects)
	}

	// LocalDiff for session A includes wtA's edit, filterable by gotWT.Name.
	diffA, err := eng.LocalDiff(ctx, sessA.Session.ID, domain.DiffOpts{Project: gotWT.Name})
	if err != nil {
		t.Fatalf("LocalDiff wtA: %v", err)
	}
	if len(diffA.Files) != 1 || diffA.Files[0].ProjectName != gotWT.Name || diffA.Files[0].Path != "README.md" {
		t.Fatalf("unexpected wtA diff: %+v", diffA.Files)
	}

	// ReadFile works for files inside wtA (both relative `<wtName>/README.md` and absolute path).
	fcRel, err := eng.ReadFile(ctx, sessA.Session.ID, gotWT.Name+"/README.md")
	if err != nil || !strings.Contains(fcRel.Content, "hello from wtA") {
		t.Fatalf("ReadFile relative wtA = (%+v, %v)", fcRel, err)
	}
	fcAbs, err := eng.ReadFile(ctx, sessA.Session.ID, filepath.Join(canonicalWTA, "feature.txt"))
	if err != nil || !strings.Contains(fcAbs.Content, "committed") {
		t.Fatalf("ReadFile abs wtA = (%+v, %v)", fcAbs, err)
	}

	// Detaching parent repo revokes access to its linked worktree.
	if err := eng.DetachProject(ctx, sessA.Session.ID, viewA.Projects[0].Project.Name); err != nil {
		t.Fatalf("DetachProject: %v", err)
	}
	if _, err := eng.ReadFile(ctx, sessA.Session.ID, filepath.Join(canonicalWTA, "feature.txt")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden after parent detach, got %v", err)
	}
}

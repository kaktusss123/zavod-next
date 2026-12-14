package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	ensureArgs, _ := json.Marshal(map[string]string{
		"CommandLine": `agent-kit task ensure '{"repo":"` + repoRef.CanonicalPath + `","branch":"feat/WEB-47"}'`,
	})
	tcPayload, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-ensure",
		Name:         "run_command",
		Category:     domain.ToolCallCategoryBash,
		Status:       domain.ToolCallStatusCompleted,
		RawArguments: string(ensureArgs),
		Output:       `{"status":"created","worktree":"` + canonicalWTA + `","branch":"feat/WEB-47"}`,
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

	// Detaching parent repo removes relative linked worktree resolution while absolute local reads remain available.
	if err := eng.DetachProject(ctx, sessA.Session.ID, viewA.Projects[0].Project.Name); err != nil {
		t.Fatalf("DetachProject: %v", err)
	}
	if _, err := eng.ReadFile(ctx, sessA.Session.ID, gotWT.Name+"/README.md"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for relative worktree path after parent detach, got %v", err)
	}
	if fcAfter, err := eng.ReadFile(ctx, sessA.Session.ID, filepath.Join(canonicalWTA, "feature.txt")); err != nil || !strings.Contains(fcAfter.Content, "committed") {
		t.Fatalf("ReadFile abs wtA after parent detach = (%+v, %v), want committed content", fcAfter, err)
	}
}

func TestSessionLinkedWorktreesIgnoreStatusListingsAndOldOutput(t *testing.T) {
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

	oldWT1 := filepath.Join(tmp, "tasks", "OLD-1", "zavod-next")
	oldWT2 := filepath.Join(tmp, "tasks", "OLD-2", "zavod-next")
	runGitWT(t, repoDir, "worktree", "add", "-b", "feat/OLD-1", oldWT1)
	runGitWT(t, repoDir, "worktree", "add", "-b", "feat/OLD-2", oldWT2)

	// Backdate .git pointer files so both predate the session.
	oldTime := time.Now().Add(-1 * time.Hour)
	for _, wt := range []string{oldWT1, oldWT2} {
		if err := os.Chtimes(filepath.Join(wt, ".git"), oldTime, oldTime); err != nil {
			t.Fatalf("Chtimes %s/.git: %v", wt, err)
		}
	}

	repoRef, err := insp.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}
	sess, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-status-check",
		Harness:   "agy",
		Projects:  []domain.ProjectRef{repoRef},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	canonOld1, err := filepath.EvalSymlinks(oldWT1)
	if err != nil {
		t.Fatalf("EvalSymlinks oldWT1: %v", err)
	}
	canonOld2, err := filepath.EvalSymlinks(oldWT2)
	if err != nil {
		t.Fatalf("EvalSymlinks oldWT2: %v", err)
	}

	// 1. Multi-worktree stdout listing (like `agent-kit task status` / `git worktree list`) must attach 0 worktrees.
	statusOut, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "tc-status",
		Name:       "run_command",
		Category:   domain.ToolCallCategoryBash,
		Status:     domain.ToolCallStatusCompleted,
		Summary:    "agent-kit task status '{}'",
		Output:     `{"worktrees":["` + canonOld1 + `","` + canonOld2 + `"]}`,
	})
	// 2. Single old worktree mentioned ONLY in stdout must also attach 0 worktrees (pre-dates session).
	singleOldOut, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "tc-old-out",
		Name:       "run_command",
		Category:   domain.ToolCallCategoryBash,
		Status:     domain.ToolCallStatusCompleted,
		Summary:    "git worktree list",
		Output:     canonOld1 + " abc123 [feat/OLD-1]\n",
	})
	if _, err := st.AppendEvents(ctx, sess.Session.ID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindToolCall, PayloadJSON: statusOut},
		{StreamID: "root", TurnID: "turn-1", Kind: domain.StreamEventKindToolCall, PayloadJSON: singleOldOut},
	}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	view, err := eng.InspectWorkspace(ctx, sess.Session.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace after listings: %v", err)
	}
	if len(view.Projects) != 1 || len(view.Projects[0].Worktrees) != 0 {
		t.Fatalf("expected 0 worktrees after status listings and old stdout, got %+v", view.Projects[0].Worktrees)
	}

	// 3. A brand-new worktree created during the session attaches immediately via single-match stdout.
	newWT := filepath.Join(tmp, "tasks", "NEW-3", "zavod-next")
	runGitWT(t, repoDir, "worktree", "add", "-b", "feat/NEW-3", newWT)
	canonNew, err := filepath.EvalSymlinks(newWT)
	if err != nil {
		t.Fatalf("EvalSymlinks newWT: %v", err)
	}
	createdOut, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:       domain.StreamEventKindToolCall,
		ToolCallID: "tc-create",
		Name:       "run_command",
		Category:   domain.ToolCallCategoryBash,
		Status:     domain.ToolCallStatusCompleted,
		Output:     "Preparing worktree (new branch 'feat/NEW-3')\n" + canonNew + "\n",
	})
	if _, err := st.AppendEvents(ctx, sess.Session.ID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "turn-2", Kind: domain.StreamEventKindToolCall, PayloadJSON: createdOut},
	}); err != nil {
		t.Fatalf("AppendEvents createdOut: %v", err)
	}

	view, err = eng.InspectWorkspace(ctx, sess.Session.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace after new worktree: %v", err)
	}
	if len(view.Projects[0].Worktrees) != 1 || view.Projects[0].Worktrees[0].Path != canonNew {
		t.Fatalf("expected only newWT (%s), got %+v", canonNew, view.Projects[0].Worktrees)
	}

	// 4. Passive reads, subagent prompts, read-only bash/git inspection, and writing another file
	//    whose body quotes an old worktree path must NOT attach that foreign worktree.
	passiveRead, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-read-old",
		Name:         "read_file",
		Category:     domain.ToolCallCategoryRead,
		Status:       domain.ToolCallStatusCompleted,
		RawArguments: `{"Path":"` + filepath.Join(canonOld2, "README.md") + `"}`,
		Output:       "transcript mentioning " + canonOld2,
	})
	passiveSubagent, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-subagent-quote",
		Name:         "invoke_subagent",
		Category:     domain.ToolCallCategorySubagent,
		Status:       domain.ToolCallStatusCompleted,
		RawArguments: `{"Prompt":"Inspect example session in ` + canonOld2 + `"}`,
	})
	passiveWriteOther, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-write-notes",
		Name:         "write_file",
		Category:     domain.ToolCallCategoryWrite,
		Status:       domain.ToolCallStatusCompleted,
		RawArguments: `{"Path":"` + filepath.Join(repoRef.CanonicalPath, "notes.md") + `","Content":"See ` + canonOld2 + `/README.md"}`,
	})
	passiveGitLog, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-git-log-old",
		Name:         "run_command",
		Category:     domain.ToolCallCategoryBash,
		Status:       domain.ToolCallStatusCompleted,
		RawArguments: `{"CommandLine":"git -C ` + canonOld2 + ` log -n 3 --oneline"}`,
		Output:       "abc123 initial\n",
	})
	if _, err := st.AppendEvents(ctx, sess.Session.ID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "turn-3", Kind: domain.StreamEventKindToolCall, PayloadJSON: passiveRead},
		{StreamID: "root", TurnID: "turn-3", Kind: domain.StreamEventKindToolCall, PayloadJSON: passiveSubagent},
		{StreamID: "root", TurnID: "turn-3", Kind: domain.StreamEventKindToolCall, PayloadJSON: passiveWriteOther},
		{StreamID: "root", TurnID: "turn-3", Kind: domain.StreamEventKindToolCall, PayloadJSON: passiveGitLog},
	}); err != nil {
		t.Fatalf("AppendEvents passive checks: %v", err)
	}

	view, err = eng.InspectWorkspace(ctx, sess.Session.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace after passive mentions: %v", err)
	}
	if len(view.Projects[0].Worktrees) != 1 || view.Projects[0].Worktrees[0].Path != canonNew {
		t.Fatalf("passive mentions must not attach oldWT2, got %+v", view.Projects[0].Worktrees)
	}

	// 5. Actively editing a file inside an existing old worktree attaches it cleanly.
	activeOldEdit, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind:         domain.StreamEventKindToolCall,
		ToolCallID:   "tc-edit-old",
		Name:         "edit_file",
		Category:     domain.ToolCallCategoryEdit,
		Status:       domain.ToolCallStatusCompleted,
		RawArguments: `{"Path":"` + filepath.Join(canonOld2, "README.md") + `","Target":"hello","Replacement":"updated"}`,
	})
	if _, err := st.AppendEvents(ctx, sess.Session.ID, []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "turn-4", Kind: domain.StreamEventKindToolCall, PayloadJSON: activeOldEdit},
	}); err != nil {
		t.Fatalf("AppendEvents activeOldEdit: %v", err)
	}

	view, err = eng.InspectWorkspace(ctx, sess.Session.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace after active old edit: %v", err)
	}
	if len(view.Projects[0].Worktrees) != 2 {
		t.Fatalf("expected 2 worktrees (newWT + edited oldWT2), got %+v", view.Projects[0].Worktrees)
	}
}

func TestCreateSessionMultiRepoWorktreesAndAtomicRollback(t *testing.T) {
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

	initRepo := func(name string) string {
		dir := filepath.Join(tmp, "repos", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		runGitWT(t, dir, "init", "-b", "main")
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(name+"\n"), 0o600); err != nil {
			t.Fatalf("write README in %s: %v", name, err)
		}
		runGitWT(t, dir, "add", "README.md")
		runGitWT(t, dir, "commit", "-m", "initial")
		return dir
	}

	repoA := initRepo("repo-a")
	repoB := initRepo("repo-b")
	notesDir := filepath.Join(tmp, "repos", "notes")
	if err := os.MkdirAll(notesDir, 0o755); err != nil {
		t.Fatalf("mkdir notes: %v", err)
	}
	if err := os.WriteFile(filepath.Join(notesDir, "todo.md"), []byte("keep\n"), 0o600); err != nil {
		t.Fatalf("write todo.md: %v", err)
	}

	// Pre-create a free local branch in repoB so CreateSession reuses it while creating a new branch in repoA.
	runGitWT(t, repoB, "branch", "feat/shared-task")

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:      "cmd-multi-wt",
		Harness:        "agy",
		ProjectPaths:   []string{repoA, repoB, notesDir},
		WorktreeBranch: "feat/shared-task",
	})
	if err != nil {
		t.Fatalf("CreateSession with worktreeBranch: %v", err)
	}

	view, err := eng.InspectWorkspace(ctx, created.Session.ID)
	if err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	if len(view.Projects) != 3 {
		t.Fatalf("expected 3 attached projects, got %+v", view.Projects)
	}

	wantWTDir := filepath.Join(created.Session.WorkspaceDir, "worktrees")
	canonWTDir, err := filepath.EvalSymlinks(wantWTDir)
	if err != nil {
		t.Fatalf("EvalSymlinks worktrees dir: %v", err)
	}
	canonNotes, err := filepath.EvalSymlinks(notesDir)
	if err != nil {
		t.Fatalf("EvalSymlinks notes: %v", err)
	}

	byName := make(map[string]domain.WorkspaceProjectStatus, len(view.Projects))
	for _, p := range view.Projects {
		byName[p.Project.Name] = p
	}
	for _, name := range []string{"repo-a", "repo-b"} {
		ps, ok := byName[name]
		if !ok {
			t.Fatalf("missing project %q in %+v", name, view.Projects)
		}
		if ps.Project.Kind != domain.ProjectKindWorktree {
			t.Fatalf("%s kind = %q, want worktree", name, ps.Project.Kind)
		}
		if ps.Branch != "feat/shared-task" {
			t.Fatalf("%s branch = %q, want feat/shared-task", name, ps.Branch)
		}
		wantPath := filepath.Join(canonWTDir, name)
		if ps.Project.CanonicalPath != wantPath {
			t.Fatalf("%s path = %q, want %q", name, ps.Project.CanonicalPath, wantPath)
		}
	}
	if notes := byName["notes"]; notes.Project.Kind != domain.ProjectKindDir || notes.Project.CanonicalPath != canonNotes {
		t.Fatalf("notes project = %+v, want dir at %s", notes.Project, canonNotes)
	}

	// Verify LocalDiff and ReadFile work directly on the created session worktrees.
	wtAReadme := filepath.Join(byName["repo-a"].Project.CanonicalPath, "README.md")
	if err := os.WriteFile(wtAReadme, []byte("edited in session wt\n"), 0o600); err != nil {
		t.Fatalf("edit repo-a worktree README: %v", err)
	}
	diff, err := eng.LocalDiff(ctx, created.Session.ID, domain.DiffOpts{Project: "repo-a"})
	if err != nil {
		t.Fatalf("LocalDiff repo-a: %v", err)
	}
	if len(diff.Files) != 1 || diff.Files[0].ProjectName != "repo-a" || diff.Files[0].Path != "README.md" {
		t.Fatalf("unexpected diff: %+v", diff.Files)
	}
	fc, err := eng.ReadFile(ctx, created.Session.ID, "repo-a/README.md")
	if err != nil || !strings.Contains(fc.Content, "edited in session wt") {
		t.Fatalf("ReadFile repo-a/README.md = (%+v, %v)", fc, err)
	}

	// Atomic rollback: branch already checked out in repoB must fail with ErrConflict
	// and remove both the partial worktree and the newly created branch in repoA.
	busyWT := filepath.Join(tmp, "other-wt-busy")
	runGitWT(t, repoB, "worktree", "add", "-b", "feat/busy", busyWT)

	_, err = eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:      "cmd-rollback",
		Harness:        "agy",
		ProjectPaths:   []string{repoA, repoB},
		WorktreeBranch: "feat/busy",
	})
	if !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonWorktreeBranchBusy {
		t.Fatalf("expected ErrConflict(worktree_branch_busy) for busy branch, got %v (reason=%q)", err, domain.ConflictReasonOf(err))
	}
	if checkBranch := exec.Command("git", "-C", repoA, "show-ref", "--verify", "--quiet", "refs/heads/feat/busy").Run(); checkBranch == nil {
		t.Fatalf("expected rollback to delete newly created branch feat/busy in repo-a")
	}

	// Rollback must preserve a pre-existing local branch in repoA when repoB fails.
	runGitWT(t, repoA, "branch", "feat/preexisting")
	busyWT2 := filepath.Join(tmp, "other-wt-preexisting")
	runGitWT(t, repoB, "worktree", "add", "-b", "feat/preexisting", busyWT2)
	_, err = eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:      "cmd-rollback-preserve",
		Harness:        "agy",
		ProjectPaths:   []string{repoA, repoB},
		WorktreeBranch: "feat/preexisting",
	})
	if !errors.Is(err, domain.ErrConflict) || domain.ConflictReasonOf(err) != domain.ConflictReasonWorktreeBranchBusy {
		t.Fatalf("expected ErrConflict(worktree_branch_busy) for preexisting branch conflict, got %v (reason=%q)", err, domain.ConflictReasonOf(err))
	}
	if checkBranch := exec.Command("git", "-C", repoA, "show-ref", "--verify", "--quiet", "refs/heads/feat/preexisting").Run(); checkBranch != nil {
		t.Fatalf("expected rollback to preserve pre-existing branch feat/preexisting in repo-a")
	}

	// Protected branch, revision shorthands, and non-git-only sessions must be rejected with ErrBadRequest.
	for idx, badBranch := range []string{"main", "@{-1}", "@"} {
		if _, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
			CommandID:      fmt.Sprintf("cmd-bad-branch-%d", idx),
			Harness:        "agy",
			ProjectPaths:   []string{repoA},
			WorktreeBranch: badBranch,
		}); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("expected ErrBadRequest for branch %q, got %v", badBranch, err)
		}
	}
	if _, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID:      "cmd-non-git",
		Harness:        "agy",
		ProjectPaths:   []string{notesDir},
		WorktreeBranch: "feat/notes",
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest when no Git repo is attached, got %v", err)
	}
}

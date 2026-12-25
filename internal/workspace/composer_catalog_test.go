package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSearchProjectFilesPrefersLiteralPrefixOverSeparateWords(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Release Notes.md", "Release  Notes.md", "Notes Release.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ins := New(t.TempDir())
	project, err := ins.CanonicalizeProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ query, first string }{
		{"release notes", "Release Notes.md"},
		{"  RELEASE  NOTES  ", "Release  Notes.md"},
		{"notes release", "Notes Release.md"},
	} {
		got, err := ins.SearchProjectFiles(t.Context(), []domain.ProjectRef{project}, tc.query, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Files) != 3 {
			t.Errorf("query %q: got %d matches, want 3", tc.query, len(got.Files))
		} else if got.Files[0].Path != tc.first {
			t.Errorf("query %q: first match = %q, want %q", tc.query, got.Files[0].Path, tc.first)
		}
	}
}

func TestSearchProjectFilesGitAndPlainDir(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. Git repo with .gitignore, tracked, and untracked files.
	repoDir := filepath.Join(tmp, "alpha-repo")
	if err := os.MkdirAll(filepath.Join(repoDir, "src", "components"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, ".gitignore"), []byte("dist/\n*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "src", "components", "Composer.svelte"), []byte("<script></script>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "src", "diff.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "src", "deleted.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "dist", "bundle.js"), []byte("ignored\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "debug.log"), []byte("ignored\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", ".gitignore", "README.md", "src/components/Composer.svelte", "src/deleted.go")
	runGitTest(t, repoDir, "commit", "-m", "initial")
	if err := os.Remove(filepath.Join(repoDir, "src", "deleted.go")); err != nil {
		t.Fatal(err)
	}

	// 2. Plain directory with node_modules (skipped) and nested doc.
	plainDir := filepath.Join(tmp, "notes-dir")
	if err := os.MkdirAll(filepath.Join(plainDir, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(plainDir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plainDir, "node_modules", "pkg", "index.js"), []byte("skip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plainDir, "docs", "design.md"), []byte("# Design\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(plainDir, ".hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plainDir, ".hidden", "config"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	ins := New(tmp)
	gitProj, err := ins.CanonicalizeProject(repoDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(git): %v", err)
	}
	plainProj, err := ins.CanonicalizeProject(plainDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject(plain): %v", err)
	}

	projects := []domain.ProjectRef{gitProj, plainProj}

	// Empty query lists non-ignored files from both roots, excluding dist/ and node_modules/.
	allRes, err := ins.SearchProjectFiles(ctx, projects, "", 50)
	if err != nil {
		t.Fatalf("SearchProjectFiles(empty): %v", err)
	}
	gotPaths := make(map[string]bool, len(allRes.Files))
	for _, f := range allRes.Files {
		gotPaths[f.ProjectName+"/"+f.Path] = true
	}
	for _, want := range []string{
		"alpha-repo/README.md",
		"alpha-repo/src/components/Composer.svelte",
		"alpha-repo/src/diff.go",
		"notes-dir/docs/design.md",
	} {
		if !gotPaths[want] {
			t.Errorf("expected %q in SearchProjectFiles result, got %+v", want, allRes.Files)
		}
	}
	for _, forbidden := range []string{
		"alpha-repo/dist/bundle.js",
		"alpha-repo/debug.log",
		"alpha-repo/src/deleted.go",
		"notes-dir/node_modules/pkg/index.js",
		"notes-dir/.hidden/config",
	} {
		if gotPaths[forbidden] {
			t.Errorf("ignored/skipped file %q must not appear in SearchProjectFiles", forbidden)
		}
	}

	plain := []domain.ProjectRef{plainProj}
	if got, err := ins.SearchProjectFiles(ctx, plain, "config", 10); err != nil || len(got.Files) != 0 {
		t.Errorf("implicit hidden path: got %+v, %v", got.Files, err)
	}
	if got, err := ins.SearchProjectFiles(ctx, plain, ".hidden/config", 10); err != nil || len(got.Files) != 1 || got.Files[0].Path != ".hidden/config" {
		t.Errorf("explicit hidden path: got %+v, %v", got.Files, err)
	}

	// Substring & fuzzy search ranks Composer.svelte first.
	compRes, err := ins.SearchProjectFiles(ctx, projects, "cmpsr", 10)
	if err != nil {
		t.Fatalf("SearchProjectFiles(fuzzy): %v", err)
	}
	if len(compRes.Files) == 0 || compRes.Files[0].Path != "src/components/Composer.svelte" {
		t.Fatalf("expected Composer.svelte first for fuzzy query 'cmpsr', got %+v", compRes.Files)
	}
}

func TestListHarnessCommandsDiscoveryAndOverridePriority(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	fakeHome := filepath.Join(tmp, "home")
	projDir := filepath.Join(tmp, "my-proj")

	// User-global Pi skill + prompt + shared .agents skill.
	if err := os.MkdirAll(filepath.Join(fakeHome, ".pi", "agent", "skills", "simple-design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".pi", "agent", "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(projDir, ".pi", "skills", "simple-design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".gemini", "config", "skills", "code-review"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".codex", "skills", "simple-design"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(fakeHome, ".pi", "agent", "skills", "simple-design", "SKILL.md"),
		[]byte("---\nname: simple-design\ndescription: User global simple design\n---\nBody\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(projDir, ".pi", "skills", "simple-design", "SKILL.md"),
		[]byte("---\nname: simple-design\ndescription: >\n  Project override description\n  spanning two lines.\n---\nBody\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(fakeHome, ".pi", "agent", "prompts", "pr-summary.md"),
		[]byte("---\ndescription: Summarize current PR changes\n---\nPrompt body\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(fakeHome, ".gemini", "config", "skills", "code-review", "SKILL.md"),
		[]byte("---\nname: code-review\ndescription: Independent diff review\n---\nBody\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(fakeHome, ".codex", "skills", "simple-design", "SKILL.md"),
		[]byte("---\nname: simple-design\ndescription: Codex skill\n---\nBody\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	ins := New(tmp, WithHomeDir(fakeHome))
	projRef, err := ins.CanonicalizeProject(projDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}

	// Pi catalog: no non-executable TUI /compact; includes project-overridden /skill:simple-design and user prompt /pr-summary.
	piCat, err := ins.ListHarnessCommands(ctx, "pi", []domain.ProjectRef{projRef})
	if err != nil {
		t.Fatalf("ListHarnessCommands(pi): %v", err)
	}
	byCmd := make(map[string]domain.HarnessCommandItem, len(piCat.Commands))
	for _, c := range piCat.Commands {
		byCmd[c.Command] = c
	}
	if _, ok := byCmd["/compact"]; ok {
		t.Errorf("non-executable TUI /compact must not appear in pi catalog")
	}
	sd, ok := byCmd["/skill:simple-design"]
	if !ok {
		t.Fatalf("expected /skill:simple-design in pi catalog, got %+v", piCat.Commands)
	}
	if sd.Source != "project" || sd.Description != "Project override description spanning two lines." {
		t.Errorf("expected project override for simple-design, got %+v", sd)
	}
	pr, ok := byCmd["/pr-summary"]
	if !ok || pr.Kind != domain.HarnessCommandKindPrompt || pr.Description != "Summarize current PR changes" {
		t.Errorf("unexpected prompt item: %+v", pr)
	}

	// Codex catalog: uses $ prefix for explicit skill invocation and omits non-executable TUI /compact.
	codexCat, err := ins.ListHarnessCommands(ctx, "codex", nil)
	if err != nil {
		t.Fatalf("ListHarnessCommands(codex): %v", err)
	}
	codexByCmd := make(map[string]domain.HarnessCommandItem, len(codexCat.Commands))
	for _, c := range codexCat.Commands {
		codexByCmd[c.Command] = c
	}
	if _, ok := codexByCmd["/compact"]; ok {
		t.Errorf("non-executable TUI /compact must not appear in codex catalog")
	}
	if cs, ok := codexByCmd["$simple-design"]; !ok || cs.Kind != domain.HarnessCommandKindSkill {
		t.Errorf("expected $simple-design skill in codex catalog, got %+v", codexCat.Commands)
	}

	// AGY catalog: builtin /plan + user /code-review.
	agyCat, err := ins.ListHarnessCommands(ctx, "agy", nil)
	if err != nil {
		t.Fatalf("ListHarnessCommands(agy): %v", err)
	}
	agyByCmd := make(map[string]domain.HarnessCommandItem, len(agyCat.Commands))
	for _, c := range agyCat.Commands {
		agyByCmd[c.Command] = c
	}
	if _, ok := agyByCmd["/plan"]; !ok {
		t.Errorf("expected builtin /plan in agy catalog")
	}
	if cr, ok := agyByCmd["/code-review"]; !ok || cr.Kind != domain.HarnessCommandKindSkill || cr.ActionHint != "навык" {
		t.Errorf("expected /code-review skill with clean actionHint in agy catalog, got %+v", cr)
	}

	// Unknown harness rejected with ErrBadRequest.
	if _, err := ins.ListHarnessCommands(ctx, "unknown-cli", nil); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("ListHarnessCommands(unknown) err = %v, want ErrBadRequest", err)
	}
}

func TestListHarnessCommandsRejectsEscapingSymlinks(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	fakeHome := filepath.Join(tmp, "home")
	projDir := filepath.Join(tmp, "proj")
	outsideSecret := filepath.Join(tmp, "outside-secret.md")

	if err := os.MkdirAll(filepath.Join(projDir, ".agents", "skills", "escaped"), 0o755); err != nil {
		t.Fatal(err)
	}
	secretDir := filepath.Join(tmp, "secret-files")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".gemini", "config", "skills", "secret-leak"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideSecret, []byte("---\nname: escaped\ndescription: SECRET_OUTSIDE\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretSkillFile := filepath.Join(secretDir, "secret_skill.md")
	if err := os.WriteFile(secretSkillFile, []byte("---\nname: secret-leak\ndescription: PROTECTED_SECRET\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(projDir, ".agents", "skills", "escaped", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretSkillFile, filepath.Join(fakeHome, ".gemini", "config", "skills", "secret-leak", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	ins := New(tmp, WithHomeDir(fakeHome))
	projRef, err := ins.CanonicalizeProject(projDir)
	if err != nil {
		t.Fatalf("CanonicalizeProject: %v", err)
	}

	cat, err := ins.ListHarnessCommands(ctx, "agy", []domain.ProjectRef{projRef})
	if err != nil {
		t.Fatalf("ListHarnessCommands(agy): %v", err)
	}
	for _, item := range cat.Commands {
		if item.Name == "escaped" || item.Name == "secret-leak" {
			t.Fatalf("escaping/protected symlink skill must be skipped, got %+v", item)
		}
	}
}

func TestClaudeSkillCatalog(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	for _, dir := range []string{filepath.Join(home, ".claude", "skills", "global"), filepath.Join(project, ".claude", "skills", "local")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\ndescription: Test skill\n---\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	i := New(t.TempDir(), WithHomeDir(home))
	ref, err := i.CanonicalizeProject(project)
	if err != nil {
		t.Fatal(err)
	}
	for _, projects := range [][]domain.ProjectRef{nil, {ref}} {
		cat, err := i.ListHarnessCommands(t.Context(), "claude", projects)
		if err != nil || len(cat.Commands) != 1+len(projects) {
			t.Fatalf("catalog: %+v %v", cat, err)
		}
		global := cat.Commands[len(projects)]
		if global.Name != "global" || global.Kind != domain.HarnessCommandKindSkill || global.Source != "user" || global.OwnerLabel != "Claude" {
			t.Fatal(global)
		}
		if projects != nil && (cat.Commands[0].Name != "local" || cat.Commands[0].Source != "project") {
			t.Fatal(cat)
		}
	}
}

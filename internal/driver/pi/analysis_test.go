package pi

import (
	"encoding/json"
	"errors"
	"github.com/kaktusss123/zavod-next/internal/domain"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalysisProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "pi")
	if err := os.WriteFile(bin, []byte("trusted"), 0700); err != nil {
		t.Fatal(err)
	}
	const endpoint = "http://127.0.0.1:9180/v1"
	t.Setenv("ZAVOD_ANALYSIS_PI", bin)
	t.Setenv("ZAVOD_ANALYSIS_URL", endpoint)
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	t.Setenv("OPENCODE_API_KEY", "fixture-secret")
	const source = `{"providers":{"desktop":{"baseUrl":"http://127.0.0.1:9180/v1","api":"openai-completions","apiKey":"fixture-secret","headers":{"private":"fixture-secret"},"models":[{"id":"primary","name":"fixture-secret"},{"id":"other"}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	d := New(Config{BinaryPath: bin})
	root, folder, err := sessionDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "old.jsonl")
	data := `{"type":"session","id":"existing"}
{"type":"model_change","provider":"desktop","modelId":"primary"}
`
	if err = os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	session := domain.Session{WorkspaceDir: root, NativeSessionID: path, ModelID: "desktop/primary"}
	target, err := d.AnalysisTarget(session)
	if err != nil || target.Endpoint != endpoint || target.HistoryID != "existing" {
		t.Fatalf("target %+v %v", target, err)
	}
	spec := domain.LaunchSpec{Analysis: &target, WorkspaceDir: root, NativeSessionID: path, ModelID: session.ModelID}
	cfg, cleanup, err := d.analysisConfig(spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	encoded, _ := json.Marshal([]any{cfg.Env, cfg.Args, target})
	private, err := os.ReadFile(filepath.Join(filepath.Dir(cfg.Dir), "profile", "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded)+string(private), "fixture-secret") || strings.Contains(string(private), "other") || strings.Contains(string(private), "headers") {
		t.Fatal("copied unapproved configuration")
	}
	for _, model := range []string{"desktop/other", "--bad/primary", "desktop/../primary", hostedModel} {
		changed := session
		changed.ModelID = model
		if _, err = d.AnalysisTarget(changed); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("accepted %q", model)
		}
	}
	for _, url := range []string{"https://example.invalid", "http://127.0.0.1:9180/v1?key=x", "http://user@127.0.0.1:9180/v1", "http://127.0.0.1:7777/v1"} {
		t.Setenv("ZAVOD_ANALYSIS_URL", url)
		if d.checkTarget(spec) == nil {
			t.Fatal("accepted a changed endpoint")
		}
	}
	t.Setenv("ZAVOD_ANALYSIS_URL", endpoint)
	if err := os.WriteFile(bin, []byte("updated Pi"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := d.checkTarget(spec); !errors.Is(err, domain.ErrForbidden) || !errors.Is(err, domain.ErrAnalysisTargetChanged) {
		t.Fatalf("a replacement must be distinguishable from an unavailable installation: %v", err)
	}
	t.Setenv("ZAVOD_ANALYSIS_PI", "")
	if err := d.checkTarget(spec); !errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrAnalysisTargetChanged) {
		t.Fatalf("invalid configuration is not a verified replacement: %v", err)
	}
}

func TestFreshAnalysisRestart(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "pi")
	if err := os.WriteFile(bin, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZAVOD_ANALYSIS_PI", bin)
	t.Setenv("OPENCODE_API_KEY", "synthetic")
	d := New(Config{BinaryPath: bin, AnalysisRoot: filepath.Join(root, "analysis")})
	target, err := d.NewAnalysisTarget(domain.Session{ModelID: hostedModel, ThinkingLevel: "high"})
	if err != nil {
		t.Fatal(err)
	}
	spec := domain.LaunchSpec{Analysis: &target, ModelID: target.ModelID, ThinkingLevel: target.ThinkingLevel}
	start := func(id string) (string, string, func()) {
		t.Helper()
		spec.SessionID = id
		cfg, cleanup, err := d.analysisConfig(spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		for _, item := range cfg.Env {
			if home, ok := strings.CutPrefix(item, "HOME="); ok {
				return cfg.Dir, home, cleanup
			}
		}
		t.Fatal("missing isolated home")
		return "", "", nil
	}
	first, home, closeFirst := start("first")
	second, _, _ := start("second")
	if first == second {
		t.Fatal("two histories share a working directory")
	}
	closeFirst()
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("retained launch profile: %v", err)
	}
	if err := os.Remove(first); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// Pi stores the original cwd in its history and checks it on every resume.
	again, newHome, _ := start("first")
	if first != again || home == newHome {
		t.Fatalf("expected the same working directory and a fresh profile, got %s and %s", again, newHome)
	}
	if files, err := os.ReadDir(first); err != nil || len(files) != 0 {
		t.Fatalf("expected the recorded working directory to exist and be empty: %v %v", files, err)
	}
}

func TestFreshAnalysisRequiresPrivateEmptyDir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "analysis")
	dir, err := freshAnalysisDir(root, "session")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "note"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	other, err := freshAnalysisDir(root, "other")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"session", "alias", "", ".", "..", "nested/other"} {
		if _, err := freshAnalysisDir(root, id); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("unexpected working directory for %q: %v", id, err)
		}
	}
}

func TestAnalysisHostedIdentity(t *testing.T) {
	d := New(Config{})
	t.Setenv("OPENCODE_API_KEY", "")
	if _, err := d.analysisProvider(hostedModel); err == nil {
		t.Fatal("accepted a missing key")
	}
	t.Setenv("OPENCODE_API_KEY", "synthetic")
	if p, err := d.analysisProvider(hostedModel); err != nil || p.BaseURL != hostedEndpoint {
		t.Fatalf("hosted target: %+v %v", p, err)
	}
	if _, err := d.analysisProvider("opencode-go/other"); err == nil {
		t.Fatal("accepted a different hosted model")
	}
}

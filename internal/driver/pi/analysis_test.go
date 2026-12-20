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
	for _, launch := range []domain.HarnessLaunchSpec{
		{Command: []string{bin}},
		{Env: map[string]string{"PI_TEST": "private"}},
	} {
		d.ApplyLaunchSpec(launch)
		if _, err := d.NewAnalysisTarget(session); !errors.Is(err, domain.ErrAnalysisLaunchOverride) || !errors.Is(err, domain.ErrAnalysisInstallation) {
			t.Fatalf("expected a launch override, got %v", err)
		}
	}
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{})
	t.Setenv("ZAVOD_ANALYSIS_PI", bin+".other")
	if _, err := d.NewAnalysisTarget(session); !errors.Is(err, domain.ErrAnalysisPathMismatch) || !errors.Is(err, domain.ErrAnalysisInstallation) {
		t.Fatalf("expected a different executable path, got %v", err)
	}
	t.Setenv("ZAVOD_ANALYSIS_PI", "")
	if _, err := d.NewAnalysisTarget(session); !errors.Is(err, domain.ErrAnalysisInstallation) || !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("missing launcher should explain the unavailable offer: %v", err)
	}
	if err := d.checkTarget(spec); !errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrAnalysisTargetChanged) {
		t.Fatalf("invalid configuration is not a verified replacement: %v", err)
	}
}

func TestSeparateAnalysisForOtherHarnesses(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "pi")
	if err := os.WriteFile(bin, []byte("test Pi"), 0700); err != nil {
		t.Fatal(err)
	}
	const endpoint = "http://127.0.0.1:9180/v1"
	const models = `{"providers":{"local":{"baseUrl":"http://127.0.0.1:9180/v1","api":"openai-completions","models":[{"id":"fixture"}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(models), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	t.Setenv("ZAVOD_ANALYSIS_PI", bin)
	t.Setenv("OPENCODE_API_KEY", "test-only")
	d := New(Config{BinaryPath: bin})
	for _, harness := range []string{"agy", "codex"} {
		owner := domain.Session{Harness: harness, ModelID: "work", ServiceTier: "fast", ThinkingLevel: "xhigh", NativeSessionID: "work-thread"}
		t.Setenv("ZAVOD_ANALYSIS_MODEL", "")
		t.Setenv("ZAVOD_ANALYSIS_URL", "")
		if _, err := d.NewAnalysisTarget(owner); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("%s implicitly selected a model for separate analysis: %v", harness, err)
		}
		t.Setenv("ZAVOD_ANALYSIS_MODEL", hostedModel)
		target, err := d.NewAnalysisTarget(owner)
		if err != nil || !target.Fresh || target.HistoryID != "" || target.Endpoint != hostedEndpoint ||
			target.ModelID != hostedModel || target.ThinkingLevel != "high" {
			t.Fatalf("independent offer for %s: %+v, %v", harness, target, err)
		}
		t.Setenv("ZAVOD_ANALYSIS_URL", endpoint)
		for _, name := range []string{"", "local/absent", hostedModel} {
			t.Setenv("ZAVOD_ANALYSIS_MODEL", name)
			if _, err = d.NewAnalysisTarget(owner); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("local setting %q reached a different provider: %v", name, err)
			}
		}
		t.Setenv("ZAVOD_ANALYSIS_MODEL", "local/fixture")
		target, err = d.NewAnalysisTarget(owner)
		if err != nil || target.ModelID != "local/fixture" || target.Endpoint != endpoint || target.ThinkingLevel != "off" {
			t.Fatalf("local offer for %s: %+v, %v", harness, target, err)
		}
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
	second, _, closeSecond := start("second")
	if first == second {
		t.Fatal("two histories share a working directory")
	}
	closeFirst()
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("retained launch profile: %v", err)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("retained empty working directory: %v", err)
	}
	// Never remove a file that appeared in a working directory.
	note := filepath.Join(second, "note")
	if err := os.WriteFile(note, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	closeSecond()
	if got, err := os.ReadFile(note); err != nil || string(got) != "keep" {
		t.Fatalf("removed note during cleanup: %q %v", got, err)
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
	dir := t.TempDir()
	bin := filepath.Join(dir, "pi")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const localEndpoint = "http://127.0.0.1:8080/v1"
	const models = `{"providers":{"local":{"baseUrl":"` + localEndpoint + `","api":"openai-completions","models":[{"id":"qwen","reasoning":false}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(models), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	t.Setenv("ZAVOD_ANALYSIS_PI", bin)
	d := New(Config{BinaryPath: bin})

	t.Setenv("ZAVOD_ANALYSIS_URL", "")
	t.Setenv("ZAVOD_ANALYSIS_MODEL", "")
	t.Setenv("OPENCODE_API_KEY", "")
	if _, err := d.analysisProvider(hostedModel); err == nil {
		t.Fatal("accepted a missing key")
	}
	t.Setenv("OPENCODE_API_KEY", "synthetic")
	if p, err := d.analysisProvider(hostedModel); err != nil || p.BaseURL != hostedEndpoint {
		t.Fatalf("hosted target: %+v %v", p, err)
	}
	if _, err := d.NewAnalysisTarget(domain.Session{Harness: "pi", ModelID: hostedModel, ThinkingLevel: "high"}); err != nil {
		t.Fatalf("hosted working Pi target: %v", err)
	}
	if _, err := d.analysisProvider("opencode-go/other"); err == nil {
		t.Fatal("accepted a different hosted model")
	}

	// Negative controls: explicit local analysis env vars must reject hosted opencode-go to prevent unintended external calls.
	for _, tc := range []struct{ name, url, model string }{
		{"url only", localEndpoint, ""},
		{"model only", "", "local/qwen"},
		{"both local vars", localEndpoint, "local/qwen"},
	} {
		t.Run("reject hosted with "+tc.name, func(t *testing.T) {
			t.Setenv("OPENCODE_API_KEY", "synthetic")
			t.Setenv("ZAVOD_ANALYSIS_URL", tc.url)
			t.Setenv("ZAVOD_ANALYSIS_MODEL", tc.model)
			if _, err := d.analysisProvider(hostedModel); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("analysisProvider(%s) = %v, want ErrForbidden", tc.name, err)
			}
			if _, err := d.NewAnalysisTarget(domain.Session{Harness: "pi", ModelID: hostedModel, ThinkingLevel: "high"}); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("NewAnalysisTarget(%s) = %v, want ErrForbidden", tc.name, err)
			}
		})
	}

	// Positive control: local Pi with valid local provider keeps working even when OPENCODE_API_KEY and ZAVOD_ANALYSIS_MODEL are set.
	t.Setenv("OPENCODE_API_KEY", "synthetic")
	t.Setenv("ZAVOD_ANALYSIS_URL", localEndpoint)
	t.Setenv("ZAVOD_ANALYSIS_MODEL", "local/qwen")
	if p, err := d.analysisProvider("local/qwen"); err != nil || p.BaseURL != localEndpoint {
		t.Fatalf("local Pi provider: %+v %v", p, err)
	}
	if target, err := d.NewAnalysisTarget(domain.Session{Harness: "pi", ModelID: "local/qwen", ThinkingLevel: "off"}); err != nil || target.Endpoint != localEndpoint {
		t.Fatalf("local working Pi target: %+v %v", target, err)
	}
}

func writeFakeAnalysisPi(t *testing.T, dir, argsLog string) string {
	t.Helper()
	bin := filepath.Join(dir, "fake-pi")
	script := `#!/bin/sh
set -eu
sess_dir=""
for arg in "$@"; do
  printf '%s\n' "$arg" >> ` + `"` + argsLog + `"` + `
done
prev=""
for arg in "$@"; do
  if [ "$prev" = "--session-dir" ]; then
    sess_dir="$arg"
  fi
  prev="$arg"
done
sid="fresh-$$"
sfile="${sess_dir}/2026-12-19_${sid}.jsonl"
printf '{"type":"extension_ui_request","id":"st1","method":"setStatus","statusKey":"analysis-v1","statusText":"ready"}\n'
while IFS= read -r line; do
  req_id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  case "$line" in
    *'"type":"get_state"'*)
      printf '{"type":"response","id":"%s","command":"get_state","success":true,"data":{"sessionFile":"%s","sessionId":"%s","model":{"provider":"opencode-go","id":"deepseek-v4.1-flash","baseUrl":"https://opencode.ai/inference/go/openai/v1","api":"openai-completions"},"thinkingLevel":"high","autoCompactionEnabled":false,"isStreaming":false,"isCompacting":false,"pendingMessageCount":0,"messageCount":0}}\n' "$req_id" "$sfile" "$sid"
      ;;
    *'"type":"prompt"'*)
      printf '{"type":"session","id":"%s"}\n' "$sid" > "$sfile"
      printf '{"type":"response","id":"%s","command":"prompt","success":true,"data":{}}\n' "$req_id"
      printf '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop"}]}\n'
      ;;
  esac
done
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestFreshAnalysisReplacesMissingUnwrittenNativeSession(t *testing.T) {
	root := t.TempDir()
	argsLog := filepath.Join(root, "args.log")
	bin := writeFakeAnalysisPi(t, root, argsLog)
	t.Setenv("ZAVOD_ANALYSIS_PI", bin)
	t.Setenv("OPENCODE_API_KEY", "synthetic")
	d := New(Config{BinaryPath: bin, AnalysisRoot: filepath.Join(root, "analysis")})
	target, err := d.NewAnalysisTarget(domain.Session{ModelID: hostedModel, ThinkingLevel: "high"})
	if err != nil {
		t.Fatal(err)
	}

	workspace := t.TempDir()
	cwd, piDir, err := sessionDirectory(workspace)
	if err != nil {
		t.Fatal(err)
	}
	missingFile := filepath.Join(piDir, "2026-12-19_unwritten.jsonl")

	// Allowed replacement: Fresh analysis with missing native file and empty pi-sessions.
	spec := domain.LaunchSpec{
		SessionID:                 "bg-fresh",
		LaunchAttemptID:           1,
		Harness:                   HarnessName,
		WorkspaceDir:              cwd,
		ModelID:                   target.ModelID,
		ThinkingLevel:             target.ThinkingLevel,
		NativeSessionID:           missingFile,
		AllowMissingNativeSession: true,
		Analysis:                  &target,
	}
	ds, err := d.Start(t.Context(), spec, nil, newTestSink())
	if err != nil {
		t.Fatalf("expected fresh analysis recovery when history was never written: %v", err)
	}
	t.Cleanup(func() { closeSession(t, ds) })
	if got := ds.NativeSessionID(); got == "" || got == missingFile || filepath.Dir(got) != piDir {
		t.Fatalf("unexpected replacement NativeSessionID: %q", got)
	}
	loggedArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(loggedArgs), "--session\n") || !strings.Contains(string(loggedArgs), "--no-tools\n") {
		t.Fatalf("unexpected Pi launch args:\n%s", string(loggedArgs))
	}
	outcome := ds.SendInput(t.Context(), domain.TurnInput{TurnID: "manual-1", Text: "continue"}, domain.DeliveryGuard{})
	if outcome.State != domain.DeliveryStateDelivered || outcome.Err != nil {
		t.Fatalf("manual SendInput after recovery = %+v, want delivered", outcome)
	}

	// Disallowed when a delivery or uncertain write already occurred (AllowMissingNativeSession=false).
	noReplace := spec
	noReplace.SessionID = "bg-delivered"
	noReplace.AllowMissingNativeSession = false
	if _, err := d.Start(t.Context(), noReplace, nil, newTestSink()); !errors.Is(err, domain.ErrNativeSessionNotFound) {
		t.Fatalf("AllowMissingNativeSession=false err = %v, want ErrNativeSessionNotFound", err)
	}

	// Disallowed when pi-sessions directory is non-empty.
	nonEmptyWS := t.TempDir()
	nonEmptyCwd, nonEmptyPiDir, err := sessionDirectory(nonEmptyWS)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyPiDir, "2026-12-19_other.jsonl"), []byte(`{"type":"session","id":"other"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nonEmptySpec := spec
	nonEmptySpec.SessionID = "bg-nonempty"
	nonEmptySpec.WorkspaceDir = nonEmptyCwd
	nonEmptySpec.NativeSessionID = filepath.Join(nonEmptyPiDir, "2026-12-19_unwritten.jsonl")
	if _, err := d.Start(t.Context(), nonEmptySpec, nil, newTestSink()); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("non-empty pi-sessions err = %v, want ErrForbidden", err)
	}

	// Disallowed for non-fresh analysis sessions even with AllowMissingNativeSession=true.
	existingTarget := target
	existingTarget.Fresh = false
	nonFresh := spec
	nonFresh.SessionID = "non-fresh"
	nonFresh.Analysis = &existingTarget
	if _, err := d.Start(t.Context(), nonFresh, nil, newTestSink()); !errors.Is(err, domain.ErrNativeSessionNotFound) {
		t.Fatalf("Fresh=false err = %v, want ErrNativeSessionNotFound", err)
	}
}

func TestAnalysisMultiPartInterleavedAndMultiBlockReply(t *testing.T) {
	runTurn := func(t *testing.T, events []string) []domain.MessageEventPayload {
		t.Helper()
		sink := newTestSink()
		s := &Session{
			spec: domain.LaunchSpec{
				SessionID: "bg",
				Harness:   HarnessName,
				Analysis:  &domain.AnalysisTarget{Fresh: true, ModelID: "local/fixture"},
			},
			sink: sink,
		}
		turn := &activeTurn{id: "turn-1", ref: &rpcTurn{}}
		s.turn = turn
		for _, raw := range events {
			var frame struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(raw), &frame); err != nil {
				t.Fatal(err)
			}
			if err := s.handleEvent(frame.Type, json.RawMessage(raw)); err != nil {
				t.Fatalf("handleEvent(%s): %v", frame.Type, err)
			}
		}
		var out []domain.MessageEventPayload
		for {
			select {
			case ev := <-sink.events:
				if ev.Kind == domain.StreamEventKindMessage {
					out = append(out, decode[domain.MessageEventPayload](t, ev.PayloadJSON))
				}
			default:
				return out
			}
		}
	}

	mustJSON := func(t *testing.T, v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	interleaved := func(t *testing.T, chunks []string) []string {
		t.Helper()
		full := strings.Join(chunks, "")
		seq := []string{
			`{"type":"agent_start"}`,
			`{"type":"message_start","message":{"role":"assistant"}}`,
			`{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":0}}`,
		}
		for i, ch := range chunks {
			if i > 0 {
				seq = append(seq,
					`{"type":"message_update","assistantMessageEvent":{"type":"thinking_start","contentIndex":1}}`,
					mustJSON(t, map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "thinking_delta", "contentIndex": 1, "delta": "think"}}),
					`{"type":"message_update","assistantMessageEvent":{"type":"thinking_end","contentIndex":1,"content":"think"}}`,
				)
			}
			seq = append(seq, mustJSON(t, map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": ch}}))
		}
		seq = append(seq,
			mustJSON(t, map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_end", "contentIndex": 0, "content": full}}),
			mustJSON(t, map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "stop", "content": []map[string]any{{"type": "text", "text": full}}}}),
			`{"type":"agent_end","messages":[{"role":"assistant","stopReason":"stop"}]}`,
		)
		return seq
	}

	for _, tc := range []struct {
		name   string
		events []string
		want   string
		deltas int
	}{
		{"before", interleaved(t, []string{"Учтён срок. ", "Сумма верна."}), "Учтён срок. Сумма верна.", 2},
		{"repeat", interleaved(t, []string{"Товар А", "Товар А"}), "Товар АТовар А", 2},
		{"many", interleaved(t, []string{"Лот1.", "Лот2.", "Лот3.", "Лот4.", "Лот5.", "Лот6.", "Лот7."}), "Лот1.Лот2.Лот3.Лот4.Лот5.Лот6.Лот7.", 7},
		{
			name: "multi-block content",
			events: []string{
				`{"type":"agent_start"}`,
				`{"type":"message_start","message":{"role":"assistant"}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":0}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"Первая часть."}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":0,"content":"Первая часть."}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"thinking_start","contentIndex":1}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":1,"delta":"step"}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"thinking_end","contentIndex":1,"content":"step"}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":2}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":2,"delta":"Вторая часть."}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":2,"content":"Вторая часть."}}`,
				`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Первая часть."},{"type":"thinking","thinking":"step"},{"type":"text","text":"Вторая часть."}]}}`,
				`{"type":"agent_end","messages":[{"role":"assistant","stopReason":"stop"}]}`,
			},
			want:   "Первая часть.\n\nВторая часть.",
			deltas: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := runTurn(t, tc.events)
			var finals []domain.MessageEventPayload
			deltas := 0
			for _, m := range msgs {
				if m.MessageID != "analysis-1" {
					t.Fatalf("unexpected MessageID %q in %+v", m.MessageID, m)
				}
				if m.Delta {
					deltas++
				} else {
					finals = append(finals, m)
				}
			}
			if deltas != tc.deltas {
				t.Fatalf("delta count = %d, want %d (msgs=%+v)", deltas, tc.deltas, msgs)
			}
			if len(finals) != 1 || finals[0].Text != tc.want {
				t.Fatalf("finals = %+v, want single %q", finals, tc.want)
			}
		})
	}
}

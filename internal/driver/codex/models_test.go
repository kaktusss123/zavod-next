package codex_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func dynamicFakeDriver(scenario string, extraEnv map[string]string, mutate func(*codex.Config)) *codex.Driver {
	env := map[string]string{
		"ZAVOD_CODEX_HELPER_SCENARIO": scenario,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	cfg := codex.Config{
		BinaryPath:               os.Args[0],
		BaseArgs:                 []string{"-test.run=^TestHelperCodexProcess$"},
		ExtraEnv:                 env,
		CloseGrace:               100 * time.Millisecond,
		ModelListTimeout:         3 * time.Second,
		ModelListCacheTTL:        time.Minute,
		ModelListFailureCooldown: time.Minute,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return codex.New(cfg)
}

func countLogOccurrences(t *testing.T, logPath, substr string) int {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read log %s: %v", logPath, err)
	}
	return strings.Count(string(raw), substr)
}

func TestCapabilitiesAccountRead(t *testing.T) {
	for _, tc := range []struct{ name, account, want string }{
		{"configured", `{"requiresOpenaiAuth":true,"account":{"type":"chatgpt"}}`, domain.HarnessReady},
		{"signed out", `{"requiresOpenaiAuth":true,"account":null}`, domain.HarnessAuthRequired},
		{"external provider", `{"requiresOpenaiAuth":false,"account":null}`, domain.HarnessUnverified},
		{"legacy", "unsupported", domain.HarnessUnverified},
		{"invalid", `{}`, domain.HarnessUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "log")
			d := dynamicFakeDriver("model_list_paginated", map[string]string{
				"ZAVOD_CODEX_LOG_FILE": path, "ZAVOD_CODEX_ACCOUNT": tc.account,
			}, nil)
			for range 2 {
				caps, err := d.Capabilities(t.Context())
				if err != nil || caps.Availability != tc.want {
					t.Fatalf("availability = %q, want %q (err=%v)", caps.Availability, tc.want, err)
				}
			}
			if countLogOccurrences(t, path, `"method":"account/read","params":{"refreshToken":false}`) != 1 {
				t.Fatal("expected one read-only account probe")
			}
		})
	}
}

func TestCapabilitiesBinaryLookup(t *testing.T) {
	dir := t.TempDir()
	d := codex.New(codex.Config{BinaryPath: "test-codex"})
	for _, tc := range []struct {
		mode os.FileMode
		want string
	}{
		{0, domain.HarnessMissing},
		{0o600, domain.HarnessUnavailable},
		{0o700, domain.HarnessUnavailable},
	} {
		path := filepath.Join(dir, "test-codex")
		if tc.mode != 0 {
			if err := os.WriteFile(path, []byte("#!/missing/interpreter\n"), tc.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
		}
		d.ApplyLaunchSpec(domain.HarnessLaunchSpec{Env: map[string]string{"PATH": dir}})
		if got, err := d.Capabilities(t.Context()); err != nil || got.Availability != tc.want {
			t.Fatalf("mode %o availability = %q, want %q (err=%v)", tc.mode, got.Availability, tc.want, err)
		}
	}
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{Command: []string{filepath.Join(dir, "missing-wrapper")}})
	if got, err := d.Capabilities(t.Context()); err != nil || got.Availability != domain.HarnessMissing {
		t.Fatalf("missing wrapper: %q (err=%v)", got.Availability, err)
	}
}

func TestCapabilitiesDynamicModelListPaginatedAndFiltered(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "model_list.log")
	d := dynamicFakeDriver("model_list_paginated", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	}, nil)

	caps, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities failed: %v", err)
	}

	want := []domain.ModelInfo{
		{
			ID:             "gpt-6.2-sol",
			DisplayName:    "GPT-6.2-Sol",
			ThinkingLevels: []string{"low", "medium", "xhigh"},
		},
		{
			ID:             "gpt-6.2-astra",
			DisplayName:    "GPT-6.2-Astra",
			ThinkingLevels: []string{"low", "high"},
		},
		{
			ID:             "fallback-model-id",
			DisplayName:    "fallback-model-id",
			ThinkingLevels: []string{"medium"},
		},
	}
	if !reflect.DeepEqual(caps.Models, want) {
		t.Fatalf("Models = %+v, want %+v", caps.Models, want)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("initialize count = %d, want 1", got)
	}
	if got := countLogOccurrences(t, logPath, `"method":"model/list"`); got != 2 {
		t.Fatalf("model/list count = %d, want 2 (paginated)", got)
	}
}

func TestCapabilitiesModelListCacheDefensiveCopyAndDeduplication(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "dedup.log")
	releasePath := filepath.Join(dir, "release")

	d := dynamicFakeDriver("model_list_paginated", map[string]string{
		"ZAVOD_CODEX_LOG_FILE":     logPath,
		"ZAVOD_CODEX_RELEASE_FILE": releasePath,
	}, nil)

	const callers = 5
	results := make([]domain.Capabilities, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := range callers {
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = d.Capabilities(context.Background())
		}(i)
	}

	// Wait until the single leader process receives the first model/list call, then release.
	waitUntil(t, 3*time.Second, func() bool {
		return countLogOccurrences(t, logPath, `"method":"model/list"`) >= 1
	})
	if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
		t.Fatalf("write release file: %v", err)
	}
	wg.Wait()

	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("caller %d failed: %v", i, errs[i])
		}
		if len(results[i].Models) != 3 || results[i].Models[0].ID != "gpt-6.2-sol" {
			t.Fatalf("caller %d unexpected models: %+v", i, results[i].Models)
		}
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("expected concurrent Capabilities calls to spawn once, got %d initializes", got)
	}

	// Mutate returned slices and confirm subsequent cache hit is uncorrupted and does not re-spawn.
	results[0].Models[0].ID = "mutated-id"
	results[0].Models[0].ThinkingLevels[0] = "mutated-level"

	cached, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("cached Capabilities failed: %v", err)
	}
	if cached.Models[0].ID != "gpt-6.2-sol" || cached.Models[0].ThinkingLevels[0] != "low" {
		t.Fatalf("cache was mutated by caller: %+v", cached.Models[0])
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("cache hit unexpectedly re-spawned CLI (initialize count = %d)", got)
	}
}

func TestCapabilitiesModelListFallbacks(t *testing.T) {
	wantDefault := codex.DefaultModels()

	t.Run("rpc_error", func(t *testing.T) {
		d := dynamicFakeDriver("model_list_error", nil, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if !reflect.DeepEqual(caps.Models, wantDefault) {
			t.Fatalf("Models = %+v, want default %+v", caps.Models, wantDefault)
		}
	})

	t.Run("all_hidden", func(t *testing.T) {
		d := dynamicFakeDriver("model_list_all_hidden", nil, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if !reflect.DeepEqual(caps.Models, wantDefault) {
			t.Fatalf("Models = %+v, want default %+v", caps.Models, wantDefault)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		d := dynamicFakeDriver("model_list_hang", nil, func(cfg *codex.Config) {
			cfg.ModelListTimeout = 150 * time.Millisecond
		})
		start := time.Now()
		caps, err := d.Capabilities(context.Background())
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if !reflect.DeepEqual(caps.Models, wantDefault) {
			t.Fatalf("Models = %+v, want default %+v", caps.Models, wantDefault)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("Capabilities timeout fallback took too long: %v", elapsed)
		}
	})

	t.Run("unavailable_binary", func(t *testing.T) {
		d := codex.New(codex.Config{
			BinaryPath:       filepath.Join(t.TempDir(), "nonexistent-codex"),
			ModelListTimeout: 500 * time.Millisecond,
		})
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if !reflect.DeepEqual(caps.Models, wantDefault) {
			t.Fatalf("Models = %+v, want default %+v", caps.Models, wantDefault)
		}
	})
}

func TestCapabilitiesModelListFailureCooldownAndRecovery(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "recover.log")
	releasePath := filepath.Join(dir, "ready")

	d := dynamicFakeDriver("model_list_recover", map[string]string{
		"ZAVOD_CODEX_LOG_FILE":     logPath,
		"ZAVOD_CODEX_RELEASE_FILE": releasePath,
	}, func(cfg *codex.Config) {
		cfg.ModelListFailureCooldown = 150 * time.Millisecond
	})

	// First call fails and caches fallback for cooldown.
	caps1, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("first Capabilities failed: %v", err)
	}
	if !reflect.DeepEqual(caps1.Models, codex.DefaultModels()) {
		t.Fatalf("first call Models = %+v, want default", caps1.Models)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("initialize count after failure = %d, want 1", got)
	}

	// Second call within cooldown must not re-spawn.
	caps2, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("second Capabilities failed: %v", err)
	}
	if !reflect.DeepEqual(caps2.Models, codex.DefaultModels()) {
		t.Fatalf("cooldown call Models = %+v, want default", caps2.Models)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("cooldown call unexpectedly re-spawned CLI (initialize count = %d)", got)
	}

	// Enable recovery and wait for cooldown to expire.
	if err := os.WriteFile(releasePath, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write release file: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		caps, err := d.Capabilities(context.Background())
		return err == nil && len(caps.Models) == 1 && caps.Models[0].ID == "gpt-6.2-recovered"
	})
}

func TestCapabilitiesStaticModelsOverrideSkipsSpawnAndDeepCopies(t *testing.T) {
	d := codex.New(codex.Config{
		BinaryPath: filepath.Join(t.TempDir(), "must-not-spawn"),
		Models: []domain.ModelInfo{
			{ID: "custom-model", DisplayName: "Custom", ThinkingLevels: []string{"low", "high"}},
		},
	})

	caps1, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities failed: %v", err)
	}
	if len(caps1.Models) != 1 || caps1.Models[0].ID != "custom-model" {
		t.Fatalf("unexpected static models: %+v", caps1.Models)
	}

	caps1.Models[0].ThinkingLevels[0] = "tampered"

	caps2, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("second Capabilities failed: %v", err)
	}
	if caps2.Models[0].ThinkingLevels[0] != "low" {
		t.Fatalf("static Models ThinkingLevels was mutated: %+v", caps2.Models[0].ThinkingLevels)
	}
}

func TestCapabilitiesStaleWhileErrorPreservesCache(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	dir := t.TempDir()
	logPath := filepath.Join(dir, "stale.log")
	controlPath := filepath.Join(dir, "state")
	if err := os.WriteFile(controlPath, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}

	d := dynamicFakeDriver("model_list_control", map[string]string{
		"ZAVOD_CODEX_LOG_FILE":     logPath,
		"ZAVOD_CODEX_RELEASE_FILE": controlPath,
	}, func(cfg *codex.Config) {
		cfg.ModelListCacheTTL = 120 * time.Millisecond
		cfg.ModelListFailureCooldown = 200 * time.Millisecond
	})

	// 1. Populate cache.
	caps1, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("initial Capabilities failed: %v", err)
	}
	if len(caps1.Models) != 1 || caps1.Models[0].ID != "gpt-6.2-sol" ||
		caps1.DefaultModelID != "gpt-6.2-sol" || caps1.DefaultThinkingLevel != "low" {
		t.Fatalf("unexpected initial capabilities: %+v", caps1)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("initial initialize count = %d, want 1", got)
	}

	// 2. Expire TTL and fail refresh -> previously cached models and defaults survive during cooldown.
	if err := os.WriteFile(controlPath, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)

	caps2, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("stale-while-error Capabilities failed: %v", err)
	}
	if caps2.Availability != domain.HarnessUnavailable || len(caps2.Models) != 1 || caps2.Models[0].ID != "gpt-6.2-sol" ||
		caps2.DefaultModelID != "gpt-6.2-sol" || caps2.DefaultThinkingLevel != "low" {
		t.Fatalf("expected stale cached capabilities on error, got %+v", caps2)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 2 {
		t.Fatalf("initialize count after failed refresh = %d, want 2", got)
	}

	// Call during cooldown must not re-spawn and must keep preserved models.
	caps3, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("cooldown Capabilities failed: %v", err)
	}
	if caps3.Availability != domain.HarnessUnavailable || len(caps3.Models) != 1 || caps3.Models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("expected preserved models during cooldown, got %+v", caps3.Models)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 2 {
		t.Fatalf("cooldown call unexpectedly re-spawned CLI (initialize count = %d)", got)
	}

	// 3. Empty model/list also preserves stale cache.
	if err := os.WriteFile(controlPath, []byte("empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(230 * time.Millisecond)
	capsEmpty, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("empty refresh Capabilities failed: %v", err)
	}
	if len(capsEmpty.Models) != 1 || capsEmpty.Models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("expected preserved models on empty refresh, got %+v", capsEmpty.Models)
	}

	// 4. Subsequent refresh succeeds and updates cache.
	if err := os.WriteFile(controlPath, []byte("updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		caps, err := d.Capabilities(context.Background())
		return err == nil && len(caps.Models) == 1 && caps.Models[0].ID == "gpt-7.0-next" &&
			caps.DefaultModelID == "gpt-7.0-next" && caps.DefaultThinkingLevel == "high"
	})

	// 5. ApplyLaunchSpec invalidates cache so a failure falls back to DefaultModels instead of old models.
	if err := os.WriteFile(controlPath, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Env: map[string]string{"ZAVOD_CODEX_RELEASE_FILE": controlPath},
	})
	capsAfterApply, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities after ApplyLaunchSpec failed: %v", err)
	}
	if !reflect.DeepEqual(capsAfterApply.Models, codex.DefaultModels()) {
		t.Fatalf("ApplyLaunchSpec must clear stale models, got %+v", capsAfterApply.Models)
	}
}

func TestCapabilitiesDefaultsFromUserConfigAndModelList(t *testing.T) {
	t.Run("user config overrides model list defaults when valid", func(t *testing.T) {
		codexHome := t.TempDir()
		toml := strings.Join([]string{
			`# comment`,
			`model = "gpt-6.2-astra" # inline comment`,
			`model_reasoning_effort = 'high'`,
			`approval_policy = "untrusted"`,
			`[profiles.other]`,
			`model = "fallback-model-id"`,
			`approval_policy = "never"`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)

		d := dynamicFakeDriver("model_list_paginated", nil, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if caps.DefaultModelID != "gpt-6.2-astra" || caps.DefaultThinkingLevel != "high" || caps.DefaultPermissionMode != "untrusted" {
			t.Fatalf("unexpected defaults: model=%q effort=%q mode=%q", caps.DefaultModelID, caps.DefaultThinkingLevel, caps.DefaultPermissionMode)
		}
	})

	t.Run("falls back to model list isDefault and defaultReasoningEffort", func(t *testing.T) {
		t.Setenv("CODEX_HOME", t.TempDir())
		d := dynamicFakeDriver("model_list_paginated", nil, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if caps.DefaultModelID != "gpt-6.2-sol" || caps.DefaultThinkingLevel != "low" || caps.DefaultPermissionMode != "" {
			t.Fatalf("unexpected fallback defaults: model=%q effort=%q mode=%q", caps.DefaultModelID, caps.DefaultThinkingLevel, caps.DefaultPermissionMode)
		}
	})

	t.Run("invalid user config falls back cleanly", func(t *testing.T) {
		codexHome := t.TempDir()
		toml := strings.Join([]string{
			`model = "unknown-model"`,
			`model_reasoning_effort = "unsupported"`,
			`approval_policy = { reject = { sandbox_approval = true } }`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)

		d := dynamicFakeDriver("model_list_paginated", nil, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if caps.DefaultModelID != "gpt-6.2-sol" || caps.DefaultThinkingLevel != "low" || caps.DefaultPermissionMode != "" {
			t.Fatalf("unexpected defaults with invalid config: model=%q effort=%q mode=%q", caps.DefaultModelID, caps.DefaultThinkingLevel, caps.DefaultPermissionMode)
		}
	})
}

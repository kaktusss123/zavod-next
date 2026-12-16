package codex_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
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
	assertEmptyCatalog := func(t *testing.T, caps domain.Capabilities, wantAvail string) {
		t.Helper()
		if caps.Availability != wantAvail {
			t.Fatalf("Availability = %q, want %q", caps.Availability, wantAvail)
		}
		if len(caps.Models) != 0 || len(caps.PermissionModes) != 0 || len(caps.PermissionModeKinds) != 0 ||
			caps.DefaultModelID != "" || caps.DefaultThinkingLevel != "" || caps.DefaultPermissionMode != "" {
			t.Fatalf("expected completely empty catalog on failure, got %+v", caps)
		}
	}

	t.Run("rpc_error", func(t *testing.T) {
		d := dynamicFakeDriver("model_list_error", nil, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		assertEmptyCatalog(t, caps, domain.HarnessUnavailable)
	})

	t.Run("all_hidden", func(t *testing.T) {
		d := dynamicFakeDriver("model_list_all_hidden", nil, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		assertEmptyCatalog(t, caps, domain.HarnessUnavailable)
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
		assertEmptyCatalog(t, caps, domain.HarnessUnavailable)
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
		assertEmptyCatalog(t, caps, domain.HarnessMissing)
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
		cfg.ModelListFailureCooldown = 120 * time.Millisecond
	})
	defer d.Close()

	// First call fails and caches honest empty catalog for cooldown.
	caps1, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("first Capabilities failed: %v", err)
	}
	if caps1.Availability != domain.HarnessUnavailable || len(caps1.Models) != 0 || len(caps1.PermissionModes) != 0 {
		t.Fatalf("first call = %+v, want unavailable + empty models/modes", caps1)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("initialize count after failure = %d, want 1", got)
	}

	// Second call within cooldown must not re-spawn.
	caps2, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("second Capabilities failed: %v", err)
	}
	if caps2.Availability != domain.HarnessUnavailable || len(caps2.Models) != 0 {
		t.Fatalf("cooldown call = %+v, want unavailable + empty", caps2)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("cooldown call unexpectedly re-spawned CLI (initialize count = %d)", got)
	}

	// Enable recovery and wait for SWR cooldown expiry + background probe to recover.
	if err := os.WriteFile(releasePath, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write release file: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		caps, err := d.Capabilities(context.Background())
		return err == nil && caps.Availability == domain.HarnessReady &&
			len(caps.Models) == 1 && caps.Models[0].ID == "gpt-6.2-recovered" &&
			len(caps.PermissionModes) > 0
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

func TestCapabilitiesTwoFailureFlakeFilterAndHonestClear(t *testing.T) {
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
		cfg.ModelListFailureCooldown = 150 * time.Millisecond
	})
	defer d.Close()

	// 1. Populate cache.
	caps1, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("initial Capabilities failed: %v", err)
	}
	if len(caps1.Models) != 1 || caps1.Models[0].ID != "gpt-6.2-sol" ||
		caps1.DefaultModelID != "gpt-6.2-sol" || caps1.DefaultThinkingLevel != "low" ||
		len(caps1.PermissionModes) == 0 {
		t.Fatalf("unexpected initial capabilities: %+v", caps1)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("initial initialize count = %d, want 1", got)
	}

	// 2. 1st transient failure preserves previously verified lastGood briefly.
	if err := os.WriteFile(controlPath, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	caps2, err := d.RefreshCapabilities(context.Background())
	if err != nil {
		t.Fatalf("1st RefreshCapabilities failed: %v", err)
	}
	if caps2.Availability != domain.HarnessReady || len(caps2.Models) != 1 || caps2.Models[0].ID != "gpt-6.2-sol" ||
		caps2.DefaultModelID != "gpt-6.2-sol" || caps2.DefaultThinkingLevel != "low" || len(caps2.PermissionModes) == 0 {
		t.Fatalf("1st transient failure must preserve lastGood, got %+v", caps2)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 2 {
		t.Fatalf("initialize count after 1st failure = %d, want 2", got)
	}

	// Call during cooldown must not re-spawn and keeps preserved models.
	caps3, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("cooldown Capabilities failed: %v", err)
	}
	if len(caps3.Models) != 1 || caps3.Models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("expected preserved models during cooldown, got %+v", caps3.Models)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 2 {
		t.Fatalf("cooldown call unexpectedly re-spawned CLI (initialize count = %d)", got)
	}

	// 3. 2nd consecutive transient failure (empty model/list) clears models, modes, and defaults honestly.
	if err := os.WriteFile(controlPath, []byte("empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	capsCleared, err := d.RefreshCapabilities(context.Background())
	if err != nil {
		t.Fatalf("2nd RefreshCapabilities failed: %v", err)
	}
	if capsCleared.Availability != domain.HarnessUnavailable || len(capsCleared.Models) != 0 ||
		len(capsCleared.PermissionModes) != 0 || len(capsCleared.PermissionModeKinds) != 0 ||
		capsCleared.DefaultModelID != "" || capsCleared.DefaultPermissionMode != "" {
		t.Fatalf("2nd consecutive transient failure must clear catalog honestly, got %+v", capsCleared)
	}

	// 4. Subsequent refresh succeeds and restores models/modes.
	if err := os.WriteFile(controlPath, []byte("updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	capsRecovered, err := d.RefreshCapabilities(context.Background())
	if err != nil {
		t.Fatalf("recovery RefreshCapabilities failed: %v", err)
	}
	if capsRecovered.Availability != domain.HarnessReady || len(capsRecovered.Models) != 1 || capsRecovered.Models[0].ID != "gpt-7.0-next" ||
		capsRecovered.DefaultModelID != "gpt-7.0-next" || capsRecovered.DefaultThinkingLevel != "high" || len(capsRecovered.PermissionModes) == 0 {
		t.Fatalf("expected updated catalog after recovery, got %+v", capsRecovered)
	}

	// 5. ApplyLaunchSpec invalidates cache immediately so a subsequent failure returns an empty catalog.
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
	if capsAfterApply.Availability != domain.HarnessUnavailable || len(capsAfterApply.Models) != 0 || len(capsAfterApply.PermissionModes) != 0 {
		t.Fatalf("ApplyLaunchSpec must clear stale models/modes, got %+v", capsAfterApply)
	}
}

func TestCapabilitiesDynamicPermissionModesAndConfigRead(t *testing.T) {
	t.Run("filters modes by permissionProfile/list and configRequirements/read", func(t *testing.T) {
		t.Setenv("CODEX_HOME", t.TempDir())
		d := dynamicFakeDriver("model_list_paginated", map[string]string{
			"ZAVOD_CODEX_PERMISSION_PROFILES": `{"data":[{"id":":read-only","allowed":true},{"id":":workspace","allowed":true},{"id":":danger-full-access","allowed":false}],"nextCursor":null}`,
			"ZAVOD_CODEX_CONFIG_REQUIREMENTS": `{"requirements":{"allowedApprovalPolicies":["on-request"],"allowedSandboxModes":["workspace-write"]}}`,
			"ZAVOD_CODEX_CONFIG_READ":         `{"config":{"model":"gpt-6.2-astra","model_reasoning_effort":"high","approval_policy":"on-request","sandbox_mode":"workspace-write","approvals_reviewer":"auto_review"}}`,
		}, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		wantModes := []string{"on-request", "auto"}
		if !reflect.DeepEqual(caps.PermissionModes, wantModes) {
			t.Fatalf("PermissionModes = %v, want %v", caps.PermissionModes, wantModes)
		}
		if caps.DefaultModelID != "gpt-6.2-astra" || caps.DefaultThinkingLevel != "high" || caps.DefaultPermissionMode != "auto" {
			t.Fatalf("unexpected config/read defaults: model=%q effort=%q mode=%q", caps.DefaultModelID, caps.DefaultThinkingLevel, caps.DefaultPermissionMode)
		}
		if _, hasUntrusted := caps.PermissionModeKinds["untrusted"]; hasUntrusted {
			t.Fatalf("untrusted must never be advertised in PermissionModeKinds: %+v", caps.PermissionModeKinds)
		}
	})

	t.Run("omits auto when not OpenAI-authenticated and honors -32601 fallbacks", func(t *testing.T) {
		t.Setenv("CODEX_HOME", t.TempDir())
		d := dynamicFakeDriver("model_list_paginated", map[string]string{
			"ZAVOD_CODEX_ACCOUNT":             `{"requiresOpenaiAuth":false,"account":null}`,
			"ZAVOD_CODEX_PERMISSION_PROFILES": "unsupported",
			"ZAVOD_CODEX_CONFIG_REQUIREMENTS": "unsupported",
			"ZAVOD_CODEX_CONFIG_READ":         "unsupported",
		}, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if caps.Availability != domain.HarnessUnverified {
			t.Fatalf("Availability = %q, want %q", caps.Availability, domain.HarnessUnverified)
		}
		wantModes := []string{"read-only", "on-request", "never"}
		if !reflect.DeepEqual(caps.PermissionModes, wantModes) {
			t.Fatalf("PermissionModes = %v, want %v (auto must be omitted when unverified)", caps.PermissionModes, wantModes)
		}
	})

	t.Run("config/read default mode resolution matrix", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			config string
			want   string
		}{
			{"never via approval_policy", `{"config":{"approval_policy":"never"}}`, "never"},
			{"never via sandbox_mode", `{"config":{"sandbox_mode":"danger-full-access"}}`, "never"},
			{"read-only via sandbox_mode", `{"config":{"sandbox_mode":"read-only","approval_policy":"on-request"}}`, "read-only"},
			{"auto via guardian_subagent", `{"config":{"approval_policy":"on-request","approvals_reviewer":"guardian_subagent"}}`, "auto"},
			{"on-request", `{"config":{"approval_policy":"on-request","approvals_reviewer":"user"}}`, "on-request"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := dynamicFakeDriver("model_list_paginated", map[string]string{
					"ZAVOD_CODEX_CONFIG_READ": tc.config,
				}, nil)
				caps, err := d.Capabilities(context.Background())
				if err != nil {
					t.Fatalf("Capabilities failed: %v", err)
				}
				if caps.DefaultPermissionMode != tc.want {
					t.Fatalf("DefaultPermissionMode = %q, want %q", caps.DefaultPermissionMode, tc.want)
				}
			})
		}
	})
}

func TestCapabilitiesDefaultsFromUserConfigAndModelList(t *testing.T) {
	t.Run("user config overrides model list defaults when valid", func(t *testing.T) {
		codexHome := t.TempDir()
		toml := strings.Join([]string{
			`# comment`,
			`model = "gpt-6.2-astra" # inline comment`,
			`model_reasoning_effort = 'high'`,
			`approval_policy = "on-request"`,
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
		if caps.DefaultModelID != "gpt-6.2-astra" || caps.DefaultThinkingLevel != "high" || caps.DefaultPermissionMode != "on-request" {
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

func TestCapabilitiesServiceTiersDiscoveryAndCacheChangeDetection(t *testing.T) {
	t.Run("parses per-model serviceTiers and resolves config/read service_tier", func(t *testing.T) {
		t.Setenv("CODEX_HOME", t.TempDir())
		d := dynamicFakeDriver("model_list_service_tiers", map[string]string{
			"ZAVOD_CODEX_CONFIG_READ": `{"config":{"model":"gpt-6.2-sol","service_tier":"ultrafast"}}`,
		}, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if caps.DefaultServiceTier != "ultrafast" {
			t.Fatalf("DefaultServiceTier = %q, want %q", caps.DefaultServiceTier, "ultrafast")
		}
		if len(caps.Models) != 3 {
			t.Fatalf("len(Models) = %d, want 3", len(caps.Models))
		}
		wantSolTiers := []domain.ServiceTierOption{
			{ID: "priority", Name: "Fast", Description: "2x speed, increased usage"},
			{ID: "ultrafast", Name: "Ultrafast", Description: "The fastest available responses"},
		}
		if !reflect.DeepEqual(caps.Models[0].ServiceTiers, wantSolTiers) {
			t.Fatalf("sol ServiceTiers = %+v, want %+v", caps.Models[0].ServiceTiers, wantSolTiers)
		}
		if caps.Models[0].DefaultServiceTier != "default" {
			t.Fatalf("sol DefaultServiceTier = %q, want %q", caps.Models[0].DefaultServiceTier, "default")
		}
		if len(caps.Models[1].ServiceTiers) != 1 || caps.Models[1].ServiceTiers[0].ID != "priority" || caps.Models[1].DefaultServiceTier != "priority" {
			t.Fatalf("astra service tiers = %+v default=%q", caps.Models[1].ServiceTiers, caps.Models[1].DefaultServiceTier)
		}
		if len(caps.Models[2].ServiceTiers) != 0 || caps.Models[2].DefaultServiceTier != "" {
			t.Fatalf("mini must not have hardcoded service tiers: %+v default=%q", caps.Models[2].ServiceTiers, caps.Models[2].DefaultServiceTier)
		}

		// Mutating returned ServiceTiers slice must not corrupt cached catalog.
		caps.Models[0].ServiceTiers[0].Name = "Tampered"
		cached, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("cached Capabilities failed: %v", err)
		}
		if cached.Models[0].ServiceTiers[0].Name != "Fast" {
			t.Fatalf("cached ServiceTiers was mutated: %+v", cached.Models[0].ServiceTiers)
		}
	})

	t.Run("honors explicit default and ignores invalid service_tier across config/read and config.toml fallback", func(t *testing.T) {
		codexHome := t.TempDir()
		toml := "model = \"gpt-6.3-astra\"\nservice_tier = \"default\"\n"
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)

		d := dynamicFakeDriver("model_list_service_tiers", map[string]string{
			"ZAVOD_CODEX_CONFIG_READ": "unsupported",
		}, nil)
		caps, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities failed: %v", err)
		}
		if caps.DefaultModelID != "gpt-6.3-astra" || caps.DefaultServiceTier != "default" {
			t.Fatalf("fallback TOML defaults: model=%q tier=%q, want gpt-6.3-astra/default", caps.DefaultModelID, caps.DefaultServiceTier)
		}

		// Invalid service_tier for selected model falls back to model's advertised defaultServiceTier.
		dInvalid := dynamicFakeDriver("model_list_service_tiers", map[string]string{
			"ZAVOD_CODEX_CONFIG_READ": `{"config":{"model":"gpt-6.3-astra","service_tier":"ultrafast"}}`,
		}, nil)
		capsInvalid, err := dInvalid.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities invalid tier failed: %v", err)
		}
		if capsInvalid.DefaultServiceTier != "priority" {
			t.Fatalf("DefaultServiceTier with unsupported config tier = %q, want %q", capsInvalid.DefaultServiceTier, "priority")
		}

		// Model without serviceTiers never advertises DefaultServiceTier even if config sets one.
		dNoTiers := dynamicFakeDriver("model_list_service_tiers", map[string]string{
			"ZAVOD_CODEX_CONFIG_READ": `{"config":{"model":"gpt-5.3-mini","service_tier":"default"}}`,
		}, nil)
		capsNoTiers, err := dNoTiers.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities no tiers failed: %v", err)
		}
		if capsNoTiers.DefaultServiceTier != "" {
			t.Fatalf("DefaultServiceTier for model without serviceTiers = %q, want empty", capsNoTiers.DefaultServiceTier)
		}
	})

	t.Run("CatalogCache detects serviceTiers and defaultServiceTier changes", func(t *testing.T) {
		t.Setenv("CODEX_HOME", t.TempDir())
		controlPath := filepath.Join(t.TempDir(), "tiers-control")
		if err := os.WriteFile(controlPath, []byte("v1"), 0o600); err != nil {
			t.Fatal(err)
		}
		d := dynamicFakeDriver("model_list_service_tiers", map[string]string{
			"ZAVOD_CODEX_RELEASE_FILE": controlPath,
		}, nil)
		var changes atomic.Int32
		d.SetCapabilitiesObserver(func() {
			changes.Add(1)
		})

		caps1, err := d.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("initial Capabilities failed: %v", err)
		}
		if len(caps1.Models[0].ServiceTiers) != 2 || caps1.DefaultServiceTier != "default" {
			t.Fatalf("unexpected v1 tiers: %+v default=%q", caps1.Models[0].ServiceTiers, caps1.DefaultServiceTier)
		}
		before := changes.Load()

		if err := os.WriteFile(controlPath, []byte("tiers_v2"), 0o600); err != nil {
			t.Fatal(err)
		}
		caps2, err := d.RefreshCapabilities(context.Background())
		if err != nil {
			t.Fatalf("RefreshCapabilities failed: %v", err)
		}
		if len(caps2.Models[0].ServiceTiers) != 1 || caps2.Models[0].DefaultServiceTier != "priority" || caps2.DefaultServiceTier != "priority" {
			t.Fatalf("unexpected v2 tiers: %+v modelDefault=%q capDefault=%q", caps2.Models[0].ServiceTiers, caps2.Models[0].DefaultServiceTier, caps2.DefaultServiceTier)
		}
		if changes.Load() <= before {
			t.Fatalf("expected CatalogCache observer to fire on serviceTiers/defaultServiceTier change (before=%d after=%d)", before, changes.Load())
		}
	})
}

func TestCodexServiceTierWirePropagation(t *testing.T) {
	t.Parallel()

	readRPCParams := func(t *testing.T, logPath, method string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log %s: %v", logPath, err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var msg struct {
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				continue
			}
			if msg.Method == method {
				return msg.Params
			}
		}
		t.Fatalf("method %q not found in %s:\n%s", method, logPath, string(raw))
		return nil
	}

	cases := []struct {
		name         string
		serviceTier  string
		resumeThread string
		wantPresent  bool
		wantValue    string
	}{
		{
			name:        "empty omits serviceTier",
			serviceTier: "",
			wantPresent: false,
		},
		{
			name:        "explicit default sends standard tier",
			serviceTier: "default",
			wantPresent: true,
			wantValue:   "default",
		},
		{
			name:        "ultrafast propagates on thread/start and turn/start",
			serviceTier: "ultrafast",
			wantPresent: true,
			wantValue:   "ultrafast",
		},
		{
			name:         "priority propagates on thread/resume and turn/start",
			serviceTier:  "priority",
			resumeThread: "thr-existing",
			wantPresent:  true,
			wantValue:    "priority",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dir := t.TempDir()
			logPath := filepath.Join(dir, "rpc.log")
			d := fakeDriver("basic", map[string]string{
				"ZAVOD_CODEX_LOG_FILE": logPath,
			})
			sink := &recordingSink{}
			sess, err := d.Start(ctx, domain.LaunchSpec{
				SessionID:       "sess-" + tc.serviceTier,
				WorkspaceDir:    dir,
				ModelID:         "gpt-6.2-sol",
				ThinkingLevel:   "high",
				ServiceTier:     tc.serviceTier,
				NativeSessionID: tc.resumeThread,
			}, nil, sink)
			if err != nil {
				t.Fatalf("Start failed: %v", err)
			}
			t.Cleanup(func() { _ = sess.Close(context.Background()) })

			res := sess.SendInput(ctx, domain.TurnInput{TurnID: "turn-1", Text: "hello"}, domain.DeliveryGuard{})
			if res.Err != nil {
				t.Fatalf("SendInput failed: %v", res.Err)
			}

			openMethod := "thread/start"
			if tc.resumeThread != "" {
				openMethod = "thread/resume"
			}
			for _, method := range []string{openMethod, "turn/start"} {
				params := readRPCParams(t, logPath, method)
				got, present := params["serviceTier"]
				if present != tc.wantPresent {
					t.Fatalf("%s serviceTier present=%t, want %t (params=%v)", method, present, tc.wantPresent, params)
				}
				if tc.wantPresent && got != tc.wantValue {
					t.Fatalf("%s serviceTier = %v, want %q", method, got, tc.wantValue)
				}
			}
		})
	}
}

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

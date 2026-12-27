package pi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/drivertest"
)

func TestApplyLaunchSpecCapabilitiesStartAndCacheInvalidation(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	cfg.ModelListCacheTTL = time.Minute
	d := New(cfg)

	if got := d.DefaultBinary(); got != cfg.BinaryPath {
		t.Fatalf("DefaultBinary() = %q, want %q", got, cfg.BinaryPath)
	}

	// Prime the catalog cache via default binary.
	caps1, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatalf("initial Capabilities failed: %v", err)
	}
	if len(caps1.Models) == 0 || caps1.Models[0].ID != "example/mapped" {
		t.Fatalf("unexpected initial models: %+v", caps1.Models)
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 1 {
		t.Fatalf("initial get_available_models count = %d, want 1", got)
	}

	// Second call hits cache.
	if _, err := d.Capabilities(t.Context()); err != nil {
		t.Fatalf("cached Capabilities failed: %v", err)
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 1 {
		t.Fatalf("cached get_available_models count = %d, want 1", got)
	}

	wrapperLog := filepath.Join(t.TempDir(), "wrapper.log")
	wrapperPath := drivertest.WriteLaunchWrapper(t, wrapperLog)

	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Command: []string{wrapperPath, "--corp-flag", cfg.BinaryPath},
		Env: map[string]string{
			"HTTPS_PROXY":     "http://proxy.corp:8443",
			"CUSTOM_CORP_VAR": "pi-corp",
		},
	})

	// Capabilities invalidates cache and probes through wrapper with custom env.
	caps2, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatalf("wrapped Capabilities failed: %v", err)
	}
	if len(caps2.Models) == 0 || caps2.Models[0].ID != "example/mapped" {
		t.Fatalf("unexpected wrapped models: %+v", caps2.Models)
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 2 {
		t.Fatalf("re-probed get_available_models count = %d, want 2", got)
	}
	lines := drivertest.ReadWrapperLines(t, wrapperLog)
	if len(lines) != 1 {
		t.Fatalf("wrapper invocations after Capabilities = %d, want 1 (%v)", len(lines), lines)
	}
	wantCapsPrefix := "flag=--corp-flag|proxy=http://proxy.corp:8443|custom=pi-corp|args=" + cfg.BinaryPath + " --mode rpc --no-session"
	if lines[0] != wantCapsPrefix {
		t.Fatalf("Capabilities wrapper line = %q, want %q", lines[0], wantCapsPrefix)
	}

	// Start also runs through wrapper with custom env and Pi RPC flags after prefix.
	sess, err := d.Start(t.Context(), launchSpec(t), nil, nil)
	if err != nil {
		t.Fatalf("Start with wrapper failed: %v", err)
	}
	closeSession(t, sess)

	lines = drivertest.ReadWrapperLines(t, wrapperLog)
	if len(lines) != 2 {
		t.Fatalf("wrapper invocations after Start = %d, want 2 (%v)", len(lines), lines)
	}
	wantStartPrefix := "flag=--corp-flag|proxy=http://proxy.corp:8443|custom=pi-corp|args=" + cfg.BinaryPath + " --mode rpc --session-dir "
	if !strings.HasPrefix(lines[1], wantStartPrefix) {
		t.Fatalf("Start wrapper line = %q, want prefix %q", lines[1], wantStartPrefix)
	}

	// Clearing launch spec restores default binary and invalidates cache.
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{})
	if got := d.DefaultBinary(); got != cfg.BinaryPath {
		t.Fatalf("DefaultBinary() after clear = %q, want %q", got, cfg.BinaryPath)
	}
	caps3, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatalf("cleared Capabilities failed: %v", err)
	}
	if len(caps3.Models) == 0 || caps3.Models[0].ID != "example/mapped" {
		t.Fatalf("unexpected cleared models: %+v", caps3.Models)
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 3 {
		t.Fatalf("get_available_models count after clear = %d, want 3", got)
	}
	if lines := drivertest.ReadWrapperLines(t, wrapperLog); len(lines) != 2 {
		t.Fatalf("cleared launch spec unexpectedly invoked wrapper (%d lines)", len(lines))
	}

	sess2, err := d.Start(t.Context(), launchSpec(t), nil, nil)
	if err != nil {
		t.Fatalf("Start after clearing launch spec failed: %v", err)
	}
	closeSession(t, sess2)
	if lines := drivertest.ReadWrapperLines(t, wrapperLog); len(lines) != 2 {
		t.Fatalf("Start after clear unexpectedly invoked wrapper (%d lines)", len(lines))
	}
}

func TestApplyLaunchSpecStaleInflightDoesNotPoisonCache(t *testing.T) {
	workingCfg, _ := fakeConfig(t, "")
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	blockedBin := filepath.Join(dir, "blocked-pi.sh")
	script := "#!/bin/sh\n" +
		": > " + drivertest.ShellQuote(marker) + "\n" +
		"i=0\n" +
		"while [ ! -f " + drivertest.ShellQuote(release) + " ] && [ $i -lt 300 ]; do\n" +
		"  sleep 0.01\n" +
		"  i=$((i + 1))\n" +
		"done\n" +
		"exit 1\n"
	if err := os.WriteFile(blockedBin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	d := New(Config{
		BinaryPath:               blockedBin,
		CloseGrace:               50 * time.Millisecond,
		ModelListTimeout:         4 * time.Second,
		ModelListCacheTTL:        time.Minute,
		ModelListFailureCooldown: time.Minute,
	})

	staleDone := make(chan domain.Capabilities, 1)
	go func() {
		caps, _ := d.Capabilities(context.Background())
		staleDone <- caps
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("blocked probe did not start: %v", err)
	}

	// Reconfigure while gen=0 probe is still blocked; gen=1 probe must run immediately.
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Command: []string{workingCfg.BinaryPath},
	})
	capsNew, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatalf("reconfigured Capabilities failed: %v", err)
	}
	if len(capsNew.Models) == 0 || capsNew.Models[0].ID != "example/mapped" {
		t.Fatalf("reconfigured models = %+v, want example/mapped", capsNew.Models)
	}

	// Release stale failing probe and wait for goroutine to finish.
	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-staleDone:
	case <-time.After(3 * time.Second):
		t.Fatal("stale probe did not finish")
	}

	// Cache must retain the gen=1 models, not the stale nil failure result.
	capsAfter, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatalf("post-stale Capabilities failed: %v", err)
	}
	if len(capsAfter.Models) == 0 || capsAfter.Models[0].ID != "example/mapped" {
		t.Fatalf("cache poisoned by stale probe: %+v", capsAfter.Models)
	}
}

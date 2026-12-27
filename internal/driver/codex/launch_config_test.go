package codex_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/drivertest"
)

func TestApplyLaunchSpecCapabilitiesStartAndCacheInvalidation(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "codex.log")
	d := dynamicFakeDriver("model_list_paginated", map[string]string{
		"ZAVOD_CODEX_LOG_FILE": logPath,
	}, nil)

	if got := d.DefaultBinary(); got != os.Args[0] {
		t.Fatalf("DefaultBinary() = %q, want %q", got, os.Args[0])
	}

	// Prime the model cache via default binary.
	caps1, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("initial Capabilities failed: %v", err)
	}
	if len(caps1.Models) != 3 || caps1.Models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("unexpected initial models: %+v", caps1.Models)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("initial initialize count = %d, want 1", got)
	}

	// Second call hits cache.
	if _, err := d.Capabilities(context.Background()); err != nil {
		t.Fatalf("cached Capabilities failed: %v", err)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 1 {
		t.Fatalf("cached initialize count = %d, want 1", got)
	}

	wrapperLog := filepath.Join(t.TempDir(), "wrapper.log")
	wrapperPath := drivertest.WriteLaunchWrapper(t, wrapperLog)

	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Command: []string{wrapperPath, "--corp-flag", os.Args[0]},
		Env: map[string]string{
			"HTTPS_PROXY":     "http://proxy.corp:8443",
			"CUSTOM_CORP_VAR": "codex-corp",
		},
	})

	// Capabilities invalidates cache and runs through wrapper with custom env.
	caps2, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("wrapped Capabilities failed: %v", err)
	}
	if len(caps2.Models) != 3 || caps2.Models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("unexpected wrapped models: %+v", caps2.Models)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 2 {
		t.Fatalf("re-probed initialize count = %d, want 2", got)
	}
	lines := drivertest.ReadWrapperLines(t, wrapperLog)
	if len(lines) != 1 {
		t.Fatalf("wrapper invocations after Capabilities = %d, want 1 (%v)", len(lines), lines)
	}
	wantLine := "flag=--corp-flag|proxy=http://proxy.corp:8443|custom=codex-corp|args=" + os.Args[0] + " -test.run=^TestHelperCodexProcess$"
	if lines[0] != wantLine {
		t.Fatalf("Capabilities wrapper line = %q, want %q", lines[0], wantLine)
	}

	// Start also runs through wrapper with custom env and driver args after prefix.
	sess, err := d.Start(context.Background(), domain.LaunchSpec{
		SessionID:       "s-codex-wrapped",
		LaunchAttemptID: 1,
		WorkspaceDir:    t.TempDir(),
	}, nil, nil)
	if err != nil {
		t.Fatalf("Start with wrapper failed: %v", err)
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := sess.Close(closeCtx); err != nil {
		t.Fatalf("Close wrapped session failed: %v", err)
	}
	lines = drivertest.ReadWrapperLines(t, wrapperLog)
	if len(lines) != 2 {
		t.Fatalf("wrapper invocations after Start = %d, want 2 (%v)", len(lines), lines)
	}
	if lines[1] != wantLine {
		t.Fatalf("Start wrapper line = %q, want %q", lines[1], wantLine)
	}

	// Clearing launch spec restores default binary and invalidates cache.
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{})
	if got := d.DefaultBinary(); got != os.Args[0] {
		t.Fatalf("DefaultBinary() after clear = %q, want %q", got, os.Args[0])
	}
	caps3, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("cleared Capabilities failed: %v", err)
	}
	if len(caps3.Models) != 3 || caps3.Models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("unexpected cleared models: %+v", caps3.Models)
	}
	if got := countLogOccurrences(t, logPath, `"method":"initialize"`); got != 4 {
		t.Fatalf("initialize count after clear = %d, want 4", got)
	}
	if lines := drivertest.ReadWrapperLines(t, wrapperLog); len(lines) != 2 {
		t.Fatalf("cleared launch spec unexpectedly invoked wrapper (%d lines)", len(lines))
	}
}

func TestApplyLaunchSpecStaleInflightDoesNotPoisonCache(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	blockedBin := filepath.Join(dir, "blocked-codex.sh")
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

	d := codex.New(codex.Config{
		BinaryPath:               blockedBin,
		BaseArgs:                 []string{"-test.run=^TestHelperCodexProcess$"},
		ExtraEnv:                 map[string]string{"ZAVOD_CODEX_HELPER_SCENARIO": "model_list_paginated"},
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

	waitUntil(t, 3*time.Second, func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})

	// Reconfigure to working fake binary while gen=0 probe is still blocked.
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Command: []string{os.Args[0]},
	})
	capsNew, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("reconfigured Capabilities failed: %v", err)
	}
	if len(capsNew.Models) != 3 || capsNew.Models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("reconfigured models = %+v, want gpt-6.2-sol list", capsNew.Models)
	}

	// Release stale failing probe and wait for it to finish.
	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-staleDone:
	case <-time.After(3 * time.Second):
		t.Fatal("stale probe did not finish")
	}

	// Cache must retain the gen=1 models, not the stale failure fallback.
	capsAfter, err := d.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("post-stale Capabilities failed: %v", err)
	}
	if len(capsAfter.Models) != 3 || capsAfter.Models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("cache poisoned by stale probe: %+v", capsAfter.Models)
	}
}

package agy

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

func countMethod(frames []fakeFrame, method string) int {
	n := 0
	for _, f := range frames {
		if f.Method == method {
			n++
		}
	}
	return n
}

func TestApplyLaunchSpecCapabilitiesStartAndCacheInvalidation(t *testing.T) {
	cfg, frameLog := fakeConfig(t, "ok")
	cfg.ModelListCacheTTL = time.Minute
	d := New(cfg)

	if got := d.DefaultBinary(); got != cfg.BinaryPath {
		t.Fatalf("DefaultBinary() = %q, want %q", got, cfg.BinaryPath)
	}

	// Prime the catalog cache using the default binary.
	checkCatalog(t, d)
	if got := countMethod(readFrames(t, frameLog), "initialize"); got != 1 {
		t.Fatalf("initial initialize count = %d, want 1", got)
	}
	// Second call hits cache without spawning again.
	checkCatalog(t, d)
	if got := countMethod(readFrames(t, frameLog), "initialize"); got != 1 {
		t.Fatalf("cached initialize count = %d, want 1", got)
	}

	wrapperLog := filepath.Join(t.TempDir(), "wrapper.log")
	wrapperPath := drivertest.WriteLaunchWrapper(t, wrapperLog)

	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Command: []string{wrapperPath, "--corp-flag", cfg.BinaryPath},
		Env: map[string]string{
			"HTTPS_PROXY":     "http://proxy.corp:8443",
			"CUSTOM_CORP_VAR": "agy-corp",
		},
	})

	// Capabilities must invalidate cache and probe through the wrapper with custom env.
	checkCatalog(t, d)
	if got := countMethod(readFrames(t, frameLog), "initialize"); got != 2 {
		t.Fatalf("re-probed initialize count = %d, want 2", got)
	}
	lines := drivertest.ReadWrapperLines(t, wrapperLog)
	if len(lines) != 1 {
		t.Fatalf("wrapper invocations after Capabilities = %d, want 1 (%v)", len(lines), lines)
	}
	wantPrefix := "flag=--corp-flag|proxy=http://proxy.corp:8443|custom=agy-corp|args=" + cfg.BinaryPath + " acp"
	if !strings.HasPrefix(lines[0], wantPrefix) {
		t.Fatalf("Capabilities wrapper line = %q, want prefix %q", lines[0], wantPrefix)
	}

	// Start must also run through the wrapper with custom env and driver protocol args after prefix.
	wsDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := d.Start(t.Context(), domain.LaunchSpec{
		SessionID:       "s-launch-wrapped",
		LaunchAttemptID: 1,
		WorkspaceDir:    wsDir,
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
	if !strings.HasPrefix(lines[1], wantPrefix) {
		t.Fatalf("Start wrapper line = %q, want prefix %q", lines[1], wantPrefix)
	}

	// Clearing the launch spec restores DefaultBinary and invalidates cache.
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{})
	if got := d.DefaultBinary(); got != cfg.BinaryPath {
		t.Fatalf("DefaultBinary() after clear = %q, want %q", got, cfg.BinaryPath)
	}
	checkCatalog(t, d)
	if got := countMethod(readFrames(t, frameLog), "initialize"); got != 4 {
		t.Fatalf("initialize count after clear = %d, want 4", got)
	}
	if lines := drivertest.ReadWrapperLines(t, wrapperLog); len(lines) != 2 {
		t.Fatalf("cleared launch spec unexpectedly invoked wrapper (%d lines)", len(lines))
	}

	sess2, err := d.Start(t.Context(), domain.LaunchSpec{
		SessionID:       "s-launch-default",
		LaunchAttemptID: 2,
		WorkspaceDir:    wsDir,
	}, nil, nil)
	if err != nil {
		t.Fatalf("Start after clearing launch spec failed: %v", err)
	}
	closeCtx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()
	if err := sess2.Close(closeCtx2); err != nil {
		t.Fatalf("Close default session failed: %v", err)
	}
	if lines := drivertest.ReadWrapperLines(t, wrapperLog); len(lines) != 2 {
		t.Fatalf("Start after clear unexpectedly invoked wrapper (%d lines)", len(lines))
	}
}

func TestApplyLaunchSpecStaleInflightDoesNotPoisonCache(t *testing.T) {
	workingCfg, _ := fakeConfig(t, "ok")
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	blockedBin := filepath.Join(dir, "blocked-agy.sh")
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
		AppDataDir:               workingCfg.AppDataDir,
		CloseGrace:               25 * time.Millisecond,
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
	checkCatalog(t, d)

	// Release the stale failing gen=0 probe and wait for it to finish.
	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-staleDone:
	case <-time.After(3 * time.Second):
		t.Fatal("stale probe did not finish")
	}

	// Cache must still hold the gen=1 catalog, not the stale failure fallback.
	checkCatalog(t, d)
}

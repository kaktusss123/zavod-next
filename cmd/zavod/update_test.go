package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/updater"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestServeExposesNodeUpdateEndpointAndSupportsUpdates(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	dataDir := t.TempDir()
	ready := make(chan string, 1)
	done := make(chan error, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		done <- serve(ctx, serveOptions{
			listen:     "127.0.0.1:0",
			dataDir:    dataDir,
			name:       "cli-update-node",
			role:       domain.NodeRoleLocal,
			codexBin:   "codex",
			agyBin:     "agy",
			piBin:      "pi",
			updateRepo: "example/zavod-next",
		}, &stdout, &stderr, func(addr string) {
			ready <- addr
		})
	}()

	var addr string
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("serve exited before ready: %v (stderr=%s)", err, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for serve ready")
	}

	resp, err := http.Get("http://" + addr + "/api/nodes/local/update")
	if err != nil {
		t.Fatalf("GET /api/nodes/local/update: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/nodes/local/update status = %d", resp.StatusCode)
	}
	var status api.NodeUpdateStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode update status: %v", err)
	}
	if status.Channel != api.UpdateChannelDev || status.CanSelfUpdate || status.DisabledReason == nil || *status.DisabledReason != "dev_build" {
		t.Fatalf("unexpected dev build update status: %+v", status)
	}
	if status.Activity.ResumableSessions == nil || *status.Activity.ResumableSessions != 0 {
		t.Fatalf("expected Engine.CountUpdateActivity wired with resumableSessions=0, got %+v", status.Activity)
	}

	nodesResp, err := http.Get("http://" + addr + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer func() { _ = nodesResp.Body.Close() }()
	var nodes api.ListNodesResponse
	if err := json.NewDecoder(nodesResp.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode /api/nodes: %v", err)
	}
	if len(nodes.Nodes) != 1 || nodes.Nodes[0].SupportsUpdates == nil || !*nodes.Nodes[0].SupportsUpdates {
		t.Fatalf("/api/nodes = %+v, want SupportsUpdates=true", nodes.Nodes)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve shutdown error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for serve shutdown")
	}
}

func TestServeStaysLiveWhenPrepareUpdateRestartFailsAndSucceedsOnRetry(t *testing.T) {
	assetName, ok := updater.PlatformAssetName(runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Skipf("unsupported test platform %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	dataDir := t.TempDir()
	execDir := t.TempDir()
	execPath := filepath.Join(execDir, "zavod-next")
	if err := os.WriteFile(execPath, []byte("current-bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	const (
		oldCommit = "1111111111111111111111111111111111111111"
		newCommit = "2222222222222222222222222222222222222222"
	)
	stagedBin := []byte(fmt.Sprintf(
		"#!/bin/sh\nif [ \"$1\" = \"version\" ] && [ \"$2\" = \"--json\" ] && [ \"$3\" = \"--schema\" ]; then\n  printf '{\"version\":\"edge\",\"commit\":\"%s\",\"builtAt\":\"2026-06-02T00:00:00Z\",\"schemaVersion\":999}\\n'\n  exit 0\nfi\nexit 1\n",
		newCommit,
	))
	sum := sha256.Sum256(stagedBin)
	stagedSHA := hex.EncodeToString(sum[:])

	const apiBase = "https://api.example.test"
	ghHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/zavod-next/releases/tags/edge":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":   "edge",
				"prerelease": true,
				"assets": []map[string]any{
					{"name": "release-meta.json", "browser_download_url": apiBase + "/meta"},
					{"name": "SHA256SUMS", "browser_download_url": apiBase + "/sums"},
					{"name": assetName, "browser_download_url": apiBase + "/bin", "size": len(stagedBin)},
				},
			})
		case "/meta":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag":     "edge",
				"version": "edge",
				"commit":  newCommit,
				"builtAt": "2026-06-02T00:00:00Z",
			})
		case "/sums":
			_, _ = fmt.Fprintf(w, "%s  %s\n", stagedSHA, assetName)
		case "/bin":
			_, _ = w.Write(stagedBin)
		default:
			http.NotFound(w, r)
		}
	})
	inProcessClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			ghHandler.ServeHTTP(rec, req)
			resp := rec.Result()
			resp.Request = req
			return resp, nil
		}),
	}

	// Block stale-plan removal inside PrepareUpdateRestart by placing a non-empty directory at update-resume.json.
	blocker := filepath.Join(dataDir, "update-resume.json")
	if err := os.MkdirAll(filepath.Join(blocker, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	ready := make(chan string, 1)
	done := make(chan error, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		done <- serve(ctx, serveOptions{
			listen:     "127.0.0.1:0",
			dataDir:    dataDir,
			name:       "cli-update-prep-fail",
			role:       domain.NodeRoleLocal,
			codexBin:   "codex",
			agyBin:     "agy",
			piBin:      "pi",
			updateRepo: "example/zavod-next",
			execPath:   execPath,
			updaterConfig: func(cfg *updater.Config) {
				cfg.APIBaseURL = apiBase
				cfg.HTTPClient = inProcessClient
				cfg.DownloadClient = inProcessClient
				cfg.TokenResolver = func(context.Context) string { return "" }
				cfg.InitialCheckDelay = -1
				cfg.RestartNotifyDelay = -1
				cfg.Current = domain.UpdateBuildInfo{
					Version: "edge",
					Commit:  oldCommit,
					BuiltAt: "2026-06-01T00:00:00Z",
					OS:      runtime.GOOS,
					Arch:    runtime.GOARCH,
				}
			},
		}, &stdout, &stderr, func(addr string) {
			ready <- addr
		})
	}()

	var addr string
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("serve exited before ready: %v (stderr=%s)", err, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for serve ready")
	}

	baseURL := "http://" + addr

	// 1. Check finds available update.
	checkResp, err := http.Post(baseURL+"/api/nodes/local/update/check", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /update/check: %v", err)
	}
	_ = checkResp.Body.Close()
	if checkResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /update/check status = %d", checkResp.StatusCode)
	}

	// 2. Apply triggers PrepareUpdateRestart failure; server MUST NOT shut down.
	applyResp, err := http.Post(baseURL+"/api/nodes/local/update/apply", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("POST /update/apply: %v", err)
	}
	_ = applyResp.Body.Close()
	if applyResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /update/apply status = %d", applyResp.StatusCode)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("serve must stay alive when PrepareUpdateRestart fails, exited with: %v", err)
		default:
		}
		resp, err := http.Get(baseURL + "/api/nodes/local/update")
		if err != nil {
			t.Fatalf("GET /update while server should stay live: %v", err)
		}
		var st api.NodeUpdateStatus
		decErr := json.NewDecoder(resp.Body).Decode(&st)
		_ = resp.Body.Close()
		if decErr != nil {
			t.Fatal(decErr)
		}
		if st.State == api.UpdateStateError {
			if st.LastError == nil || !strings.Contains(*st.LastError, "remove stale update resume plan") {
				t.Fatalf("unexpected LastError after prepare failure: %v", st.LastError)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for UpdateStateError, last status=%+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Server still serves health and accepts normal commands, and binary on disk is untouched.
	healthResp, err := http.Get(baseURL + "/api/health")
	if err != nil || healthResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/health after prepare failure = (%v, %v), want 200", healthResp, err)
	}
	_ = healthResp.Body.Close()
	if rawBin, err := os.ReadFile(execPath); err != nil || string(rawBin) != "current-bin" {
		t.Fatalf("execPath after prepare failure = (%q, %v), want untouched current-bin", rawBin, err)
	}

	// 3. Remove blocker and retry apply -> PrepareUpdateRestart succeeds and serve returns restartForUpdateError.
	if err := os.RemoveAll(blocker); err != nil {
		t.Fatal(err)
	}
	retryResp, err := http.Post(baseURL+"/api/nodes/local/update/apply", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("retry POST /update/apply: %v", err)
	}
	_ = retryResp.Body.Close()
	if retryResp.StatusCode != http.StatusOK {
		t.Fatalf("retry POST /update/apply status = %d", retryResp.StatusCode)
	}

	select {
	case err := <-done:
		var restartErr *restartForUpdateError
		if !errors.As(err, &restartErr) || restartErr.plan == nil {
			t.Fatalf("expected restartForUpdateError with plan on retry, got %v", err)
		}
		restartErr.plan.Cleanup()
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for serve restart after retry")
	}
}

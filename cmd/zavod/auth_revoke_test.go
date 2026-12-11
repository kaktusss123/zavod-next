package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAuthRevokeNotifiesOnlyMatchingLocalRuntime(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	lock, err := acquireDataDirLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	st, err := openStore(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	session, err := st.CreateAuthSession(ctx, "phone", "live")
	if err != nil {
		t.Fatal(err)
	}
	revoke := func() error {
		return runAuthRevoke(ctx, []string{"--data-dir", dir, session.ID}, io.Discard, io.Discard)
	}
	if err := revoke(); err == nil || !strings.Contains(err.Error(), "revoked in SQLite") {
		t.Fatalf("missing runtime must report a partial revoke: %v", err)
	}
	if active, err := st.AuthSessionActive(ctx, session.ID); active || err != nil {
		t.Fatalf("revoke did not persist: active=%v err=%v", active, err)
	}
	var calls atomic.Int32
	var mismatch atomic.Bool
	mismatch.Store(true)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/health" {
			id := meta.NodeID
			if mismatch.Load() {
				id = "stale"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"nodeId": id})
			return
		}
		calls.Add(1)
		if r.Method != http.MethodDelete || r.URL.Path != "/api/auth/devices/"+meta.NodeID+"/"+session.ID ||
			r.Header.Get("X-Zavod-Devices") != "1" || r.Header.Get("Origin") != "http://"+r.Host {
			t.Errorf("wrong revoke request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()
	if _, err := saveRuntimeInfo(dir, runtimeInfo{BaseURL: ts.URL, ListenAddr: ts.Listener.Addr().String()}); err != nil {
		t.Fatal(err)
	}
	if err := revoke(); err == nil || calls.Load() != 0 {
		t.Fatalf("must reject mismatched node: %v", err)
	}
	mismatch.Store(false)
	if err := revoke(); err != nil || calls.Load() != 1 {
		t.Fatalf("expected one notification, got %d: %v", calls.Load(), err)
	}
}

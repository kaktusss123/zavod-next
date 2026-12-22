package codex_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func writeFakeCodexForkBinary(t *testing.T, failRollback bool, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-codex.py")
	failFlag := "False"
	if failRollback {
		failFlag = "True"
	}
	script := `#!/usr/bin/env python3
import json, sys
log_path = ` + `"` + logPath + `"` + `
fail_rollback = ` + failFlag + `
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    with open(log_path, "a") as lf:
        lf.write(json.dumps(msg) + "\n")
    method = msg.get("method")
    req_id = msg.get("id")
    if req_id is None:
        continue
    if method == "initialize":
        resp = {"jsonrpc":"2.0","id":req_id,"result":{"userAgent":"fake-codex"}}
    elif method == "thread/fork":
        src = msg.get("params", {}).get("threadId", "")
        resp = {"jsonrpc":"2.0","id":req_id,"result":{"thread":{"id":"forked-" + src}}}
    elif method == "thread/rollback":
        if fail_rollback:
            resp = {"jsonrpc":"2.0","id":req_id,"error":{"code":-32603,"message":"paginated threads do not support thread/rollback"}}
        else:
            resp = {"jsonrpc":"2.0","id":req_id,"result":{}}
    else:
        resp = {"jsonrpc":"2.0","id":req_id,"error":{"code":-32601,"message":"not found"}}
    sys.stdout.write(json.dumps(resp) + "\n")
    sys.stdout.flush()
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake codex binary: %v", err)
	}
	return bin
}

func TestCodexForkNativeSession(t *testing.T) {
	t.Run("rejects mid-turn fork without spawning", func(t *testing.T) {
		d := codex.New(codex.Config{BinaryPath: "/nonexistent/codex"})
		_, err := d.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: "thr-1",
			TargetWorkspaceDir:    t.TempDir(),
			IsTip:                 false,
			CanNativeTurnFork:     false,
		})
		if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("err = %v, want ErrUnsupportedCapability", err)
		}
	})

	t.Run("forks tip thread directly via thread/fork", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
		bin := writeFakeCodexForkBinary(t, false, logPath)
		d := codex.New(codex.Config{BinaryPath: bin, InitTimeout: 5 * time.Second, CloseGrace: 200 * time.Millisecond})

		res, err := d.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: "thr-99",
			TargetWorkspaceDir:    t.TempDir(),
			IsTip:                 true,
			CanNativeTurnFork:     true,
		})
		if err != nil {
			t.Fatalf("ForkNativeSession(tip): %v", err)
		}
		if res.NativeSessionID != "forked-thr-99" {
			t.Fatalf("NativeSessionID = %q, want forked-thr-99", res.NativeSessionID)
		}
		raw, _ := os.ReadFile(logPath)
		if strings.Contains(string(raw), "thread/rollback") {
			t.Fatalf("did not expect thread/rollback on tip fork:\n%s", string(raw))
		}
	})

	t.Run("forks earlier turn boundary via thread/fork plus thread/rollback on child", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
		bin := writeFakeCodexForkBinary(t, false, logPath)
		d := codex.New(codex.Config{BinaryPath: bin, InitTimeout: 5 * time.Second, CloseGrace: 200 * time.Millisecond})

		res, err := d.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: "thr-99",
			TargetWorkspaceDir:    t.TempDir(),
			IsTip:                 false,
			CanNativeTurnFork:     true,
			DropTurnsFromEnd:      2,
		})
		if err != nil {
			t.Fatalf("ForkNativeSession(rollback): %v", err)
		}
		if res.NativeSessionID != "forked-thr-99" {
			t.Fatalf("NativeSessionID = %q, want forked-thr-99", res.NativeSessionID)
		}
		raw, _ := os.ReadFile(logPath)
		if !strings.Contains(string(raw), `"method": "thread/rollback"`) || !strings.Contains(string(raw), `"threadId": "forked-thr-99"`) || !strings.Contains(string(raw), `"numTurns": 2`) {
			t.Fatalf("expected thread/rollback on child thread with numTurns=2:\n%s", string(raw))
		}
	})

	t.Run("returns error when thread/rollback fails so engine falls back to handoff", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
		bin := writeFakeCodexForkBinary(t, true, logPath)
		d := codex.New(codex.Config{BinaryPath: bin, InitTimeout: 5 * time.Second, CloseGrace: 200 * time.Millisecond})

		_, err := d.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: "thr-99",
			TargetWorkspaceDir:    t.TempDir(),
			IsTip:                 false,
			CanNativeTurnFork:     true,
			DropTurnsFromEnd:      1,
		})
		if err == nil {
			t.Fatalf("expected error when rollback fails")
		}
	})
}

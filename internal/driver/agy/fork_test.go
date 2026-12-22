package agy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func writeFakeAgyForkBinary(t *testing.T, advertiseFork bool, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-agy.py")
	forkCap := `"fork":{}`
	if !advertiseFork {
		forkCap = ``
	}
	script := `#!/usr/bin/env python3
import json, sys
log_path = ` + `"` + logPath + `"` + `
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    with open(log_path, "a") as lf:
        lf.write(json.dumps(msg) + "\n")
    method = msg.get("method")
    req_id = msg.get("id")
    if method == "initialize":
        resp = {"jsonrpc":"2.0","id":req_id,"result":{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{` + forkCap + `}}}}
    elif method == "session/fork":
        src = msg.get("params", {}).get("sessionId", "")
        resp = {"jsonrpc":"2.0","id":req_id,"result":{"sessionId":"forked-" + src}}
    elif method == "session/close":
        resp = {"jsonrpc":"2.0","id":req_id,"result":{}}
    else:
        resp = {"jsonrpc":"2.0","id":req_id,"error":{"code":-32601,"message":"not found"}}
    sys.stdout.write(json.dumps(resp) + "\n")
    sys.stdout.flush()
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake agy binary: %v", err)
	}
	return bin
}

func TestAgyForkNativeSession(t *testing.T) {
	t.Run("rejects non-tip fork without spawning process", func(t *testing.T) {
		d := New(Config{BinaryPath: "/nonexistent/agy"})
		_, err := d.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: "conv-1",
			TargetWorkspaceDir:    t.TempDir(),
			IsTip:                 false,
		})
		if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("err = %v, want ErrUnsupportedCapability", err)
		}
	})

	t.Run("forks tip session via ACP session/fork", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
		bin := writeFakeAgyForkBinary(t, true, logPath)
		d := New(Config{BinaryPath: bin, InitTimeout: 5 * time.Second, CloseGrace: 200 * time.Millisecond})

		res, err := d.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: "conv-42",
			TargetWorkspaceDir:    t.TempDir(),
			IsTip:                 true,
		})
		if err != nil {
			t.Fatalf("ForkNativeSession: %v", err)
		}
		if res.NativeSessionID != "forked-conv-42" {
			t.Fatalf("NativeSessionID = %q, want forked-conv-42", res.NativeSessionID)
		}
		rawLog, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read rpc log: %v", err)
		}
		if !strings.Contains(string(rawLog), `"method": "session/fork"`) {
			t.Fatalf("expected session/fork call in log:\n%s", string(rawLog))
		}
	})

	t.Run("returns ErrUnsupportedCapability when server omits fork capability", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "rpc.jsonl")
		bin := writeFakeAgyForkBinary(t, false, logPath)
		d := New(Config{BinaryPath: bin, InitTimeout: 5 * time.Second, CloseGrace: 200 * time.Millisecond})

		_, err := d.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: "conv-42",
			TargetWorkspaceDir:    t.TempDir(),
			IsTip:                 true,
		})
		if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("err = %v, want ErrUnsupportedCapability", err)
		}
	})
}

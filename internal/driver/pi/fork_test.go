package pi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func writeTestPiJSONL(t *testing.T, wsDir string, entries []map[string]any) string {
	t.Helper()
	_, dir, err := sessionDirectory(wsDir)
	if err != nil {
		t.Fatalf("sessionDirectory: %v", err)
	}
	path := filepath.Join(dir, "source.jsonl")
	var sb strings.Builder
	for _, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("marshal entry: %v", err)
		}
		sb.Write(raw)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatalf("write jsonl: %v", err)
	}
	return path
}

func TestPiForkNativeSession(t *testing.T) {
	srcWS := t.TempDir()
	dstWS := t.TempDir()

	srcFile := writeTestPiJSONL(t, srcWS, []map[string]any{
		{"type": "session", "version": 3, "id": "sess-src", "timestamp": "2026-12-22T10:00:00Z", "cwd": srcWS},
		{"type": "message", "id": "u1", "parentId": nil, "timestamp": "2026-12-22T10:00:01Z", "message": map[string]any{"role": "user", "content": "First prompt"}},
		{"type": "message", "id": "a1", "parentId": "u1", "timestamp": "2026-12-22T10:00:02Z", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "First reply"}}}},
		{"type": "message", "id": "u2", "parentId": "a1", "timestamp": "2026-12-22T10:00:03Z", "message": map[string]any{"role": "user", "content": "Second prompt"}},
		{"type": "message", "id": "a2", "parentId": "u2", "timestamp": "2026-12-22T10:00:04Z", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "Second reply"}}}},
	})

	drv := New(Config{})

	t.Run("fork before second user message keeps u1 and a1", func(t *testing.T) {
		res, err := drv.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: srcFile,
			SourceWorkspaceDir:    srcWS,
			TargetWorkspaceDir:    dstWS,
			PiCutBeforeUserIndex:  1,
			PiCutBeforeUserText:   "Second prompt",
			PiCutAfterAsstIndex:   -1,
		})
		if err != nil {
			t.Fatalf("ForkNativeSession: %v", err)
		}
		if res.NativeSessionID == "" {
			t.Fatalf("expected non-empty forked JSONL path")
		}
		raw, err := os.ReadFile(res.NativeSessionID)
		if err != nil {
			t.Fatalf("read forked file: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 3 {
			t.Fatalf("line count = %d, want 3 (header + u1 + a1):\n%s", len(lines), string(raw))
		}
		var header piSessionHeader
		if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
			t.Fatalf("unmarshal header: %v", err)
		}
		if header.Type != "session" || header.Version != 3 || header.ParentSession != srcFile {
			t.Fatalf("unexpected header: %+v", header)
		}
		if !strings.Contains(lines[2], `"id":"a1"`) {
			t.Fatalf("expected last line to be a1, got %s", lines[2])
		}
	})

	t.Run("fork after first assistant message keeps u1 and a1", func(t *testing.T) {
		res, err := drv.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: srcFile,
			SourceWorkspaceDir:    srcWS,
			TargetWorkspaceDir:    dstWS,
			PiCutBeforeUserIndex:  -1,
			PiCutAfterAsstIndex:   0,
			PiCutAfterAsstText:    "First reply",
		})
		if err != nil {
			t.Fatalf("ForkNativeSession: %v", err)
		}
		entries, err := readPiSessionEntries(res.NativeSessionID)
		if err != nil {
			t.Fatalf("readPiSessionEntries: %v", err)
		}
		if len(entries) != 2 || entries[1].ID != "a1" {
			t.Fatalf("unexpected entries: %+v", entries)
		}
	})

	t.Run("fork before first user message returns empty native session", func(t *testing.T) {
		res, err := drv.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: srcFile,
			SourceWorkspaceDir:    srcWS,
			TargetWorkspaceDir:    dstWS,
			PiCutBeforeUserIndex:  0,
			PiCutBeforeUserText:   "First prompt",
			PiCutAfterAsstIndex:   -1,
		})
		if err != nil {
			t.Fatalf("ForkNativeSession: %v", err)
		}
		if res.NativeSessionID != "" {
			t.Fatalf("expected empty NativeSessionID, got %q", res.NativeSessionID)
		}
	})

	t.Run("fork at tip keeps full active branch", func(t *testing.T) {
		res, err := drv.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: srcFile,
			SourceWorkspaceDir:    srcWS,
			TargetWorkspaceDir:    dstWS,
			IsTip:                 true,
			PiCutBeforeUserIndex:  -1,
			PiCutAfterAsstIndex:   -1,
		})
		if err != nil {
			t.Fatalf("ForkNativeSession(tip): %v", err)
		}
		entries, err := readPiSessionEntries(res.NativeSessionID)
		if err != nil {
			t.Fatalf("readPiSessionEntries: %v", err)
		}
		if len(entries) != 4 || entries[3].ID != "a2" {
			t.Fatalf("expected 4 entries ending at a2, got %d", len(entries))
		}
	})

	t.Run("rejects assistant leaf with unresolved toolCall so engine falls back", func(t *testing.T) {
		toolWS := t.TempDir()
		toolFile := writeTestPiJSONL(t, toolWS, []map[string]any{
			{"type": "session", "version": 3, "id": "sess-tool", "timestamp": "2026-12-22T10:00:00Z", "cwd": toolWS},
			{"type": "message", "id": "u1", "parentId": nil, "message": map[string]any{"role": "user", "content": "Run cmd"}},
			{"type": "message", "id": "a1", "parentId": "u1", "message": map[string]any{"role": "assistant", "content": []map[string]any{
				{"type": "text", "text": "Running tool"},
				{"type": "toolCall", "id": "tc1", "name": "bash"},
			}}},
		})
		_, err := drv.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: toolFile,
			SourceWorkspaceDir:    toolWS,
			TargetWorkspaceDir:    dstWS,
			PiCutBeforeUserIndex:  -1,
			PiCutAfterAsstIndex:   0,
			PiCutAfterAsstText:    "Running tool",
		})
		if err == nil {
			t.Fatalf("expected error for unresolved toolCall leaf")
		}
	})

	t.Run("rejects anchor text mismatch with ErrUnsupportedCapability", func(t *testing.T) {
		_, err := drv.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: srcFile,
			SourceWorkspaceDir:    srcWS,
			TargetWorkspaceDir:    dstWS,
			PiCutBeforeUserIndex:  1,
			PiCutBeforeUserText:   "Different text",
			PiCutAfterAsstIndex:   -1,
		})
		if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("err = %v, want ErrUnsupportedCapability", err)
		}
	})

	t.Run("rejects empty anchor text and accepts Attached file suffix", func(t *testing.T) {
		_, err := drv.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: srcFile,
			SourceWorkspaceDir:    srcWS,
			TargetWorkspaceDir:    dstWS,
			PiCutBeforeUserIndex:  1,
			PiCutBeforeUserText:   "",
			PiCutAfterAsstIndex:   -1,
		})
		if !errors.Is(err, domain.ErrUnsupportedCapability) {
			t.Fatalf("empty text anchor err = %v, want ErrUnsupportedCapability", err)
		}

		attWS := t.TempDir()
		attFile := writeTestPiJSONL(t, attWS, []map[string]any{
			{"type": "session", "version": 3, "id": "sess-att", "timestamp": "2026-12-22T10:00:00Z", "cwd": attWS},
			{"type": "message", "id": "u1", "parentId": nil, "message": map[string]any{"role": "user", "content": "Hello"}},
			{"type": "message", "id": "a1", "parentId": "u1", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "Hi"}}}},
			{"type": "message", "id": "u2", "parentId": "a1", "message": map[string]any{"role": "user", "content": "Check this\nAttached file: uploads/spec.txt"}},
		})
		res, err := drv.ForkNativeSession(context.Background(), domain.NativeForkRequest{
			SourceNativeSessionID: attFile,
			SourceWorkspaceDir:    attWS,
			TargetWorkspaceDir:    dstWS,
			PiCutBeforeUserIndex:  1,
			PiCutBeforeUserText:   "Check this",
			PiCutAfterAsstIndex:   -1,
		})
		if err != nil || res.NativeSessionID == "" {
			t.Fatalf("ForkNativeSession(attached suffix) = (%+v, %v), want native forked file", res, err)
		}
	})
}

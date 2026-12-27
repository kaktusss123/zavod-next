package drivertest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func WriteLaunchWrapper(t *testing.T, logPath string) string {
	t.Helper()
	wrapperPath := filepath.Join(t.TempDir(), "wrapper.sh")
	script := "#!/bin/sh\n" +
		"flag=\"$1\"\n" +
		"shift\n" +
		"printf 'flag=%s|proxy=%s|custom=%s|args=%s\\n' \"$flag\" \"$HTTPS_PROXY\" \"$CUSTOM_CORP_VAR\" \"$*\" >> " + ShellQuote(logPath) + "\n" +
		"exec \"$@\"\n"
	if err := os.WriteFile(wrapperPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write wrapper script: %v", err)
	}
	return wrapperPath
}

func ReadWrapperLines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

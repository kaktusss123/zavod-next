package codex

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type codexUserConfig struct {
	model                string
	modelReasoningEffort string
	approvalPolicy       string
	sandboxMode          string
	approvalsReviewer    string
	serviceTier          string
}

func (d *Driver) codexConfigPath() string {
	spec := d.currentLaunchSpec()
	codexHome := strings.TrimSpace(spec.Env["CODEX_HOME"])
	if codexHome == "" {
		codexHome = strings.TrimSpace(d.cfg.ExtraEnv["CODEX_HOME"])
	}
	if codexHome == "" {
		codexHome = strings.TrimSpace(os.Getenv("CODEX_HOME"))
	}
	if codexHome == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		codexHome = filepath.Join(home, ".codex")
	}
	return filepath.Join(codexHome, "config.toml")
}

func (d *Driver) readUserConfig() codexUserConfig {
	path := d.codexConfigPath()
	if path == "" {
		return codexUserConfig{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return codexUserConfig{}
	}
	return parseCodexUserConfig(data)
}

// parseCodexUserConfig extracts top-level string keys from Codex config.toml
// before the first [section] header. Non-string values (such as structured
// approval_policy tables) and malformed lines are ignored.
func parseCodexUserConfig(data []byte) codexUserConfig {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var cfg codexUserConfig
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break
		}
		key, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		switch key {
		case "model", "model_reasoning_effort", "approval_policy", "sandbox_mode", "approvals_reviewer", "service_tier":
		default:
			continue
		}
		val, ok := parseTOMLStringValue(rawVal)
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch key {
		case "model":
			cfg.model = val
		case "model_reasoning_effort":
			cfg.modelReasoningEffort = val
		case "approval_policy":
			cfg.approvalPolicy = val
		case "sandbox_mode":
			cfg.sandboxMode = val
		case "approvals_reviewer":
			cfg.approvalsReviewer = val
		case "service_tier":
			cfg.serviceTier = val
		}
	}
	return cfg
}

func parseTOMLStringValue(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	switch raw[0] {
	case '"':
		if strings.HasPrefix(raw, `"""`) {
			return "", false
		}
		escaped := false
		for i := 1; i < len(raw); i++ {
			if escaped {
				escaped = false
				continue
			}
			if raw[i] == '\\' {
				escaped = true
				continue
			}
			if raw[i] == '"' {
				rest := strings.TrimSpace(raw[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") {
					return "", false
				}
				unquoted, err := strconv.Unquote(raw[:i+1])
				if err != nil {
					return "", false
				}
				return unquoted, true
			}
		}
		return "", false
	case '\'':
		if strings.HasPrefix(raw, "'''") {
			return "", false
		}
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", false
		}
		rest := strings.TrimSpace(raw[end+2:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", false
		}
		return raw[1 : end+1], true
	default:
		return "", false
	}
}

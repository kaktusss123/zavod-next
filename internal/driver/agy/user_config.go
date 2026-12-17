package agy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type agyUserConfig struct {
	exists         bool
	hasAgentMode   bool
	agentMode      string
	toolPermission string
}

func (d *Driver) agySettingsPath(launchEnv map[string]string) string {
	dir := resolveAppDataDir(d.cfg, launchEnv)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "settings.json")
}

func (d *Driver) readUserConfig(launchEnv map[string]string) agyUserConfig {
	path := d.agySettingsPath(launchEnv)
	if path == "" {
		return agyUserConfig{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return agyUserConfig{}
	}
	return parseAgyUserConfig(data)
}

// parseAgyUserConfig extracts global CLI execution mode settings from
// Antigravity CLI settings.json. Malformed or non-string fields are ignored.
func parseAgyUserConfig(data []byte) agyUserConfig {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return agyUserConfig{}
	}
	cfg := agyUserConfig{exists: true}
	if modeRaw, ok := raw["agentMode"]; ok {
		var mode string
		if err := json.Unmarshal(modeRaw, &mode); err == nil {
			cfg.hasAgentMode = true
			cfg.agentMode = strings.TrimSpace(mode)
		}
	}
	if permRaw, ok := raw["toolPermission"]; ok {
		var perm string
		if err := json.Unmarshal(permRaw, &perm); err == nil {
			cfg.toolPermission = strings.TrimSpace(perm)
		}
	}
	return cfg
}

// resolveDefaultPermissionMode combines ACP session metadata with global
// Antigravity CLI settings.json. ACP session/new currently always reports
// "default", whereas the CLI persists agentMode ("" for explicit Default,
// "accept-edits", "auto", "plan") and defaults to "auto" when agentMode is
// omitted and toolPermission is not "strict".
func resolveDefaultPermissionMode(modes []string, acpDefault string, cfg agyUserConfig) string {
	acpDefault = strings.TrimSpace(acpDefault)
	if acpDefault != "" && !slices.Contains(modes, acpDefault) {
		acpDefault = ""
	}
	if !cfg.exists {
		return acpDefault
	}
	if strings.EqualFold(cfg.toolPermission, "strict") {
		if slices.Contains(modes, "default") {
			return "default"
		}
		return acpDefault
	}
	if cfg.hasAgentMode {
		if cfg.agentMode == "" {
			if slices.Contains(modes, "default") {
				return "default"
			}
			return acpDefault
		}
		if slices.Contains(modes, cfg.agentMode) {
			return cfg.agentMode
		}
		return acpDefault
	}
	if (acpDefault == "" || acpDefault == "default") && slices.Contains(modes, "auto") {
		return "auto"
	}
	return acpDefault
}

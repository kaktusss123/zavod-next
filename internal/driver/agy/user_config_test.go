package agy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestParseAgyUserConfig(t *testing.T) {
	t.Run("bom and explicit agentMode", func(t *testing.T) {
		raw := append([]byte("\xef\xbb\xbf"), []byte(`{"agentMode":"accept-edits","toolPermission":"proceed-in-sandbox","other":123}`)...)
		got := parseAgyUserConfig(raw)
		want := agyUserConfig{
			exists:         true,
			hasAgentMode:   true,
			agentMode:      "accept-edits",
			toolPermission: "proceed-in-sandbox",
		}
		if got != want {
			t.Fatalf("parseAgyUserConfig = %+v, want %+v", got, want)
		}
	})

	t.Run("explicit empty agentMode distinguishes default from absent", func(t *testing.T) {
		got := parseAgyUserConfig([]byte(`{"agentMode":""}`))
		if !got.exists || !got.hasAgentMode || got.agentMode != "" {
			t.Fatalf("parseAgyUserConfig = %+v, want explicit empty agentMode", got)
		}

		absent := parseAgyUserConfig([]byte(`{"permissions":{"allow":["write_file(*)"]}}`))
		if !absent.exists || absent.hasAgentMode || absent.agentMode != "" {
			t.Fatalf("parseAgyUserConfig(absent) = %+v, want exists=true hasAgentMode=false", absent)
		}
	})

	t.Run("invalid json or non-string fields ignored", func(t *testing.T) {
		if got := parseAgyUserConfig([]byte(`{not-json`)); got != (agyUserConfig{}) {
			t.Fatalf("invalid json = %+v, want zero", got)
		}
		got := parseAgyUserConfig([]byte(`{"agentMode":123,"toolPermission":true}`))
		if !got.exists || got.hasAgentMode || got.toolPermission != "" {
			t.Fatalf("non-string fields = %+v, want ignored", got)
		}
	})
}

func TestResolveDefaultPermissionMode(t *testing.T) {
	modes := []string{"default", "accept-edits", "auto", "plan"}

	tests := []struct {
		name       string
		modes      []string
		acpDefault string
		cfg        agyUserConfig
		want       string
	}{
		{
			name:       "no settings.json keeps acp default",
			modes:      modes,
			acpDefault: "default",
			cfg:        agyUserConfig{},
			want:       "default",
		},
		{
			name:       "explicit accept-edits overrides acp default",
			modes:      modes,
			acpDefault: "default",
			cfg:        agyUserConfig{exists: true, hasAgentMode: true, agentMode: "accept-edits"},
			want:       "accept-edits",
		},
		{
			name:       "explicit empty agentMode forces default",
			modes:      modes,
			acpDefault: "auto",
			cfg:        agyUserConfig{exists: true, hasAgentMode: true, agentMode: ""},
			want:       "default",
		},
		{
			name:       "strict toolPermission overrides auto and accept-edits",
			modes:      modes,
			acpDefault: "auto",
			cfg:        agyUserConfig{exists: true, hasAgentMode: true, agentMode: "accept-edits", toolPermission: "strict"},
			want:       "default",
		},
		{
			name:       "absent agentMode in real settings.json prefers auto when acp reports default",
			modes:      modes,
			acpDefault: "default",
			cfg:        agyUserConfig{exists: true},
			want:       "auto",
		},
		{
			name:       "absent agentMode keeps non-default acp mode",
			modes:      modes,
			acpDefault: "plan",
			cfg:        agyUserConfig{exists: true},
			want:       "plan",
		},
		{
			name:       "unknown agentMode falls back to acp default",
			modes:      modes,
			acpDefault: "default",
			cfg:        agyUserConfig{exists: true, hasAgentMode: true, agentMode: "ghost-mode"},
			want:       "default",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveDefaultPermissionMode(tc.modes, tc.acpDefault, tc.cfg); got != tc.want {
				t.Fatalf("resolveDefaultPermissionMode = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCapabilitiesUsesGlobalSettingsDefaultMode(t *testing.T) {
	cfg, _ := fakeConfig(t, "ok")
	if err := os.WriteFile(filepath.Join(cfg.AppDataDir, "settings.json"), []byte(`{"agentMode":"accept-edits"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d := New(cfg)
	caps, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatalf("Capabilities failed: %v", err)
	}
	if caps.DefaultPermissionMode != "accept-edits" {
		t.Fatalf("DefaultPermissionMode = %q, want accept-edits", caps.DefaultPermissionMode)
	}
	if caps.PermissionModeKinds["accept-edits"] != domain.PermissionModeKindAcceptEdits {
		t.Fatalf("PermissionModeKinds[accept-edits] = %q, want %q", caps.PermissionModeKinds["accept-edits"], domain.PermissionModeKindAcceptEdits)
	}

	// Launch spec env override takes precedence over cfg.AppDataDir.
	overrideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(overrideDir, "settings.json"), []byte(`{"agentMode":"auto"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Env: map[string]string{"ANTIGRAVITY_APP_DATA_DIR": overrideDir},
	})
	caps2, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatalf("Capabilities after ApplyLaunchSpec failed: %v", err)
	}
	if caps2.DefaultPermissionMode != "auto" {
		t.Fatalf("DefaultPermissionMode after env override = %q, want auto", caps2.DefaultPermissionMode)
	}
}

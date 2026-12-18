package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidateAndNormalizeNodeSettingsIdentityAppearance(t *testing.T) {
	t.Run("accepts legacy and extended icons and palette colors", func(t *testing.T) {
		for _, icon := range []string{"apple", "box", "server-cog", "gamepad", "flask", "building", "shield", " Rocket "} {
			got, err := ValidateAndNormalizeNodeSettings(NodeSettings{NodeIcon: icon})
			if err != nil {
				t.Fatalf("nodeIcon %q: %v", icon, err)
			}
			if got.NodeIcon != strings.ToLower(strings.TrimSpace(icon)) {
				t.Fatalf("nodeIcon %q normalized to %q", icon, got.NodeIcon)
			}
		}
		for _, color := range []string{"", "blue", "cyan", "green", "lime", "amber", "orange", "red", "pink", " Violet "} {
			got, err := ValidateAndNormalizeNodeSettings(NodeSettings{NodeColor: color})
			if err != nil {
				t.Fatalf("nodeColor %q: %v", color, err)
			}
			if got.NodeColor != strings.ToLower(strings.TrimSpace(color)) {
				t.Fatalf("nodeColor %q normalized to %q", color, got.NodeColor)
			}
		}
	})

	t.Run("rejects unknown icons and colors", func(t *testing.T) {
		for _, tc := range []NodeSettings{
			{NodeIcon: "gamepad-2"},
			{NodeIcon: "flask-conical"},
			{NodeColor: "purple"},
			{NodeColor: "#ff0000"},
		} {
			if _, err := ValidateAndNormalizeNodeSettings(tc); !errors.Is(err, ErrBadRequest) {
				t.Fatalf("ValidateAndNormalizeNodeSettings(%+v) err = %v, want ErrBadRequest", tc, err)
			}
		}
	})
}

func TestValidateAndNormalizeNodeSettingsNotificationEvents(t *testing.T) {
	def, err := ValidateAndNormalizeNodeSettings(NodeSettings{})
	if err != nil {
		t.Fatalf("empty settings: %v", err)
	}
	if def.NotificationEvents == nil || *def.NotificationEvents != (NotificationEvents{WaitingInput: true, Error: true}) {
		t.Fatalf("default notificationEvents = %+v, want waitingInput+error", def.NotificationEvents)
	}

	explicit := NotificationEvents{WaitingInput: false, Error: true, TurnCompleted: true}
	got, err := ValidateAndNormalizeNodeSettings(NodeSettings{NotificationEvents: &explicit})
	if err != nil {
		t.Fatalf("explicit events: %v", err)
	}
	if *got.NotificationEvents != explicit {
		t.Fatalf("notificationEvents = %+v, want %+v", *got.NotificationEvents, explicit)
	}

	// Settings persisted before the field existed must read back with defaults.
	var stored NodeSettings
	if err := json.Unmarshal([]byte(`{"nodeIcon":"cpu","notificationsEnabled":true}`), &stored); err != nil {
		t.Fatal(err)
	}
	legacy, err := ValidateAndNormalizeNodeSettings(stored)
	if err != nil {
		t.Fatalf("legacy settings: %v", err)
	}
	if *legacy.NotificationEvents != DefaultNotificationEvents() || legacy.NewSessionDefaults != nil || legacy.NodeColor != "" {
		t.Fatalf("legacy = %+v, want default events, nil newSessionDefaults, neutral color", legacy)
	}
}

func TestValidateAndNormalizeNodeSettingsNewSessionDefaults(t *testing.T) {
	t.Run("normalizes harness and trims fields", func(t *testing.T) {
		got, err := ValidateAndNormalizeNodeSettings(NodeSettings{NewSessionDefaults: &NewSessionDefaults{
			Harness: "  CoDeX ", ModelID: " gpt-5.4 ", ThinkingLevel: " high ",
		}})
		if err != nil {
			t.Fatal(err)
		}
		want := NewSessionDefaults{Harness: "codex", ModelID: "gpt-5.4", ThinkingLevel: "high"}
		if got.NewSessionDefaults == nil || *got.NewSessionDefaults != want {
			t.Fatalf("newSessionDefaults = %+v, want %+v", got.NewSessionDefaults, want)
		}
	})

	t.Run("harness alone is valid and empty object means automatic", func(t *testing.T) {
		got, err := ValidateAndNormalizeNodeSettings(NodeSettings{NewSessionDefaults: &NewSessionDefaults{Harness: "pi"}})
		if err != nil || got.NewSessionDefaults == nil || *got.NewSessionDefaults != (NewSessionDefaults{Harness: "pi"}) {
			t.Fatalf("harness-only = (%+v, %v)", got.NewSessionDefaults, err)
		}
		empty, err := ValidateAndNormalizeNodeSettings(NodeSettings{NewSessionDefaults: &NewSessionDefaults{Harness: "  "}})
		if err != nil || empty.NewSessionDefaults != nil {
			t.Fatalf("empty = (%+v, %v), want nil", empty.NewSessionDefaults, err)
		}
	})

	t.Run("rejects malformed values", func(t *testing.T) {
		for _, tc := range []NewSessionDefaults{
			{ModelID: "gpt-5.4"},
			{Harness: strings.Repeat("h", 33)},
			{Harness: "codex", ModelID: strings.Repeat("m", 201)},
			{Harness: "codex", ThinkingLevel: strings.Repeat("t", 33)},
			{Harness: "codex\n"},
			{Harness: "codex", ModelID: "m\x00"},
			{Harness: "codex", ThinkingLevel: "low\t"},
		} {
			if _, err := ValidateAndNormalizeNodeSettings(NodeSettings{NewSessionDefaults: &tc}); !errors.Is(err, ErrBadRequest) {
				t.Fatalf("newSessionDefaults %+v err = %v, want ErrBadRequest", tc, err)
			}
		}
	})
}

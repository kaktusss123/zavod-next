package convert

import (
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestNodeInfoAndSettingsAutoRenameConversion(t *testing.T) {
	apiEnabled := NodeInfoToAPI(domain.NodeInfo{
		NodeID:            "n1",
		Name:              "Node 1",
		DisplayName:       "Studio Mac",
		Icon:              "apple",
		Platform:          "darwin/arm64",
		Role:              domain.NodeRoleLocal,
		State:             domain.NodeStateOnline,
		AutoRenameEnabled: true,
	})
	if apiEnabled.AutoRenameEnabled == nil || !*apiEnabled.AutoRenameEnabled {
		t.Fatalf("AutoRenameEnabled = %v, want true", apiEnabled.AutoRenameEnabled)
	}
	if apiEnabled.DisplayName == nil || *apiEnabled.DisplayName != "Studio Mac" ||
		apiEnabled.Icon == nil || *apiEnabled.Icon != "apple" ||
		apiEnabled.Platform == nil || *apiEnabled.Platform != "darwin/arm64" {
		t.Fatalf("identity fields = (%v, %v, %v)", apiEnabled.DisplayName, apiEnabled.Icon, apiEnabled.Platform)
	}

	apiDisabled := NodeInfoToAPI(domain.NodeInfo{
		NodeID:            "n2",
		Name:              "Node 2",
		Role:              domain.NodeRoleLocal,
		State:             domain.NodeStateOnline,
		AutoRenameEnabled: false,
	})
	if apiDisabled.AutoRenameEnabled != nil {
		t.Fatalf("AutoRenameEnabled = %v, want nil when false", *apiDisabled.AutoRenameEnabled)
	}

	in := domain.NodeSettingsState{
		Version: 3,
		Settings: domain.NodeSettings{
			FeedColumnWidth: "wide",
			ReadingFontSize: 16,
			NodeDisplayName: "Studio Mac",
			NodeIcon:        "cpu",
			AutoRename: domain.AutoRenameSettings{
				Enabled:       true,
				Harness:       "pi",
				ModelID:       "anthropic/claude-haiku-4-5",
				ThinkingLevel: "off",
			},
		},
	}
	wire := NodeSettingsStateToAPI(in)
	if wire.Settings.AutoRename == nil || !wire.Settings.AutoRename.Enabled {
		t.Fatalf("wire.Settings.AutoRename = %+v, want enabled", wire.Settings.AutoRename)
	}
	roundTrip := NodeSettingsFromAPI(wire.Settings)
	if roundTrip.AutoRename != in.Settings.AutoRename ||
		roundTrip.ReadingFontSize != 16 ||
		roundTrip.NodeDisplayName != "Studio Mac" ||
		roundTrip.NodeIcon != "cpu" {
		t.Fatalf("roundTrip = %+v, want %+v", roundTrip, in.Settings)
	}
}

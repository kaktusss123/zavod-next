package convert

import (
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestNodeInfoAndSettingsAutoRenameConversion(t *testing.T) {
	apiEnabled := NodeInfoToAPI(domain.NodeInfo{
		NodeID:            "n1",
		Name:              "Node 1",
		Role:              domain.NodeRoleLocal,
		State:             domain.NodeStateOnline,
		AutoRenameEnabled: true,
	})
	if apiEnabled.AutoRenameEnabled == nil || !*apiEnabled.AutoRenameEnabled {
		t.Fatalf("AutoRenameEnabled = %v, want true", apiEnabled.AutoRenameEnabled)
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
	if roundTrip.AutoRename != in.Settings.AutoRename {
		t.Fatalf("roundTrip.AutoRename = %+v, want %+v", roundTrip.AutoRename, in.Settings.AutoRename)
	}
}

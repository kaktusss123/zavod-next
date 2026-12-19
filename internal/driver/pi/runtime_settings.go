package pi

import (
	"encoding/json"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// optionalString decodes a JSON string verbatim unless it is empty,
// whitespace-only, null, or a non-string type, so malformed optional
// metadata never breaks frame decoding and blank values are not evidence.
type optionalString string

func (s *optionalString) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err == nil && strings.TrimSpace(value) != "" {
		*s = optionalString(value)
	} else {
		*s = ""
	}
	return nil
}

// sessionObservedSettings builds a session-scoped observation from the active
// Pi model and thinking level confirmed via get_state or live setter RPCs.
// Composite "provider/model" IDs split on the first slash to match message_end.
func sessionObservedSettings(activeModelID, activeThinkingLevel string) *domain.ExecutionSettings {
	model := strings.TrimSpace(activeModelID)
	thinking := strings.TrimSpace(activeThinkingLevel)
	if model == "" && thinking == "" {
		return nil
	}
	obs := domain.ExecutionSettings{
		Harness:       HarnessName,
		ThinkingLevel: thinking,
	}
	if provider, modelID, ok := strings.Cut(model, "/"); ok && provider != "" && modelID != "" {
		obs.Provider = provider
		obs.ModelID = modelID
	} else {
		obs.ModelID = model
	}
	return &obs
}

// recordObserved updates the turn's response-proven execution settings from an
// assistant message_end frame.
func (t *activeTurn) recordObserved(msg assistantMessage) {
	switch {
	case msg.ResponseID != "":
	case isProvenStopReason(msg.StopReason):
	case isSyntheticStopReason(msg.StopReason):
		return
	default:
		t.observedAmbiguous = true
		t.observed = nil
		return
	}
	if t.observedAmbiguous {
		return
	}

	provider := string(msg.Provider)
	model := string(msg.Model)
	thinking := string(msg.ThinkingLevel)

	if t.observed == nil {
		t.observed = &domain.ExecutionSettings{
			Harness:       HarnessName,
			Provider:      provider,
			ModelID:       model,
			ThinkingLevel: thinking,
		}
		return
	}
	if t.observed.Provider != provider {
		t.observed.Provider = ""
		t.observed.ModelID = ""
	}
	if t.observed.ModelID != model {
		t.observed.ModelID = ""
	}
	if t.observed.ThinkingLevel != thinking {
		t.observed.ThinkingLevel = ""
	}
}

func isProvenStopReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "stop", "length", "tooluse":
		return true
	default:
		return false
	}
}

func isSyntheticStopReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "error", "aborted", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

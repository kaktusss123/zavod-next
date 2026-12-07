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

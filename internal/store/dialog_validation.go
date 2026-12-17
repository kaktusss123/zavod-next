package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func validateDialogAnswer(dlg domain.Dialog, rawAnswer json.RawMessage, exactNumbers bool) error {
	if domain.HasSecretMarkerJSON(dlg.PayloadJSON) || domain.HasSecretMarkerJSON(dlg.SchemaJSON) {
		return fmt.Errorf("secret-marked dialog cannot be answered in plaintext store: %w", domain.ErrForbidden)
	}
	trimmed := bytes.TrimSpace(rawAnswer)
	if len(trimmed) == 0 {
		return fmt.Errorf("dialog answer must be a JSON object: %w", domain.ErrBadRequest)
	}

	kind := strings.ToLower(strings.TrimSpace(dlg.Kind))
	isExplicitMCP := kind == domain.DialogKindMCPElicitation
	if !isExplicitMCP && kind != "user_input" && kind != "permissions" && isApprovalKind(kind) {
		if schemaNum, present, err := domain.DecodeJSONObjectWithNumbers(dlg.SchemaJSON); err == nil && present && domain.HasPermissionSchemaExtension(schemaNum) {
			return validatePermissionSchemaAnswer(schemaNum, dlg.PayloadJSON, trimmed, exactNumbers)
		}
	}

	payload := decodeOptionalJSONObject(dlg.PayloadJSON)
	// Older Codex sessions stored these requests as confirm dialogs.
	isMCPElicitation := isExplicitMCP || (kind == "confirm" && payload["serverName"] != nil && payload["mode"] != nil)

	schema := decodeOptionalJSONObject(dlg.SchemaJSON)
	requiredFields := stringSliceField(schema, "required")
	isUserInput := kind == "user_input" || slices.Contains(requiredFields, "answers")

	var answer map[string]any
	if err := json.Unmarshal(trimmed, &answer); err != nil || answer == nil {
		return fmt.Errorf("dialog answer must be a JSON object: %w", domain.ErrBadRequest)
	}

	if isMCPElicitation {
		return domain.ValidateMCPElicitationAnswer(payload, answer)
	}

	for _, field := range requiredFields {
		val, exists := answer[field]
		if !exists || val == nil {
			return fmt.Errorf("dialog answer missing required field %q: %w", field, domain.ErrBadRequest)
		}
	}

	switch {
	case isUserInput:
		_, err := domain.NormalizeQuestionAnswers(payload, answer)
		return err
	case kind == "permissions":
		return validatePermissionsAnswer(answer, schema, payload)
	case kind == "editor":
		return validateEditorAnswer(answer)
	case isApprovalKind(kind):
		return validateApprovalAnswer(answer, schema, payload)
	default:
		return nil
	}
}

func validateEditorAnswer(answer map[string]any) error {
	if len(answer) != 1 {
		return fmt.Errorf("editor dialog answer must contain only value field: %w", domain.ErrBadRequest)
	}
	if _, ok := answer["value"].(string); !ok {
		return fmt.Errorf("editor dialog answer.value must be a string: %w", domain.ErrBadRequest)
	}
	return nil
}

func isApprovalKind(kind string) bool {
	return kind == "confirm" || kind == "approval" || strings.Contains(kind, "approval")
}

func validatePermissionsAnswer(answer, schema, payload map[string]any) error {
	permsRaw, ok := answer["permissions"]
	if !ok {
		return fmt.Errorf("permissions dialog answer requires permissions object: %w", domain.ErrBadRequest)
	}
	permsObj, ok := permsRaw.(map[string]any)
	if !ok || permsObj == nil {
		return fmt.Errorf("permissions dialog answer.permissions must be a JSON object: %w", domain.ErrBadRequest)
	}

	scopeRaw, ok := answer["scope"]
	if !ok {
		return fmt.Errorf("permissions dialog answer requires scope: %w", domain.ErrBadRequest)
	}
	scope, ok := scopeRaw.(string)
	if !ok || strings.TrimSpace(scope) == "" {
		return fmt.Errorf("permissions dialog answer.scope must be a non-empty string: %w", domain.ErrBadRequest)
	}

	if allowedScopes := schemaPropertyEnum(schema, "scope"); len(allowedScopes) > 0 {
		if !matchesAnyJSONValue(scope, allowedScopes) {
			return fmt.Errorf("permissions dialog answer.scope %q is not allowed: %w", scope, domain.ErrBadRequest)
		}
	} else if scope != "turn" && scope != "session" {
		return fmt.Errorf("permissions dialog answer.scope must be \"turn\" or \"session\": %w", domain.ErrBadRequest)
	}

	requested, _ := payload["permissions"].(map[string]any)
	return domain.ValidatePermissionGrant(permsObj, requested)
}

func validateApprovalAnswer(answer, schema, payload map[string]any) error {
	decisionVal, ok := answer["decision"]
	if !ok || decisionVal == nil {
		return fmt.Errorf("approval dialog answer requires decision field: %w", domain.ErrBadRequest)
	}
	if s, ok := decisionVal.(string); ok && strings.TrimSpace(s) == "" {
		return fmt.Errorf("approval dialog answer.decision must not be empty: %w", domain.ErrBadRequest)
	}

	if avail, ok := payload["availableDecisions"].([]any); ok {
		if !matchesApprovalDecision(decisionVal, avail) {
			return fmt.Errorf("approval dialog decision is not in availableDecisions: %w", domain.ErrBadRequest)
		}
		return nil
	}

	if allowed := schemaPropertyEnum(schema, "decision"); len(allowed) > 0 {
		if !matchesApprovalDecision(decisionVal, allowed) {
			return fmt.Errorf("approval dialog decision is not in schema enum: %w", domain.ErrBadRequest)
		}
		return nil
	}

	switch v := decisionVal.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("approval dialog answer.decision must not be empty: %w", domain.ErrBadRequest)
		}
		return nil
	case map[string]any:
		if len(v) == 0 {
			return fmt.Errorf("approval dialog answer.decision object must not be empty: %w", domain.ErrBadRequest)
		}
		if _, hasDenied := v["denied"]; hasDenied && !isLegacyDeniedDecision(v) {
			return fmt.Errorf("approval dialog answer.decision legacy denied object is malformed: %w", domain.ErrBadRequest)
		}
		return nil
	default:
		return fmt.Errorf("approval dialog answer.decision must be a string or policy object: %w", domain.ErrBadRequest)
	}
}

func validatePermissionSchemaAnswer(schema map[string]any, rawPayload, rawAnswer json.RawMessage, exactNumbers bool) error {
	answer, present, err := domain.DecodeJSONObjectWithNumbers(rawAnswer)
	if err != nil || !present {
		return fmt.Errorf("dialog answer must be a JSON object: %w", domain.ErrBadRequest)
	}
	if len(answer) != 1 {
		return fmt.Errorf("permission dialog answer must contain only decision field: %w", domain.ErrBadRequest)
	}
	decisionVal, ok := answer["decision"]
	if !ok || decisionVal == nil {
		return fmt.Errorf("permission dialog answer requires decision field: %w", domain.ErrBadRequest)
	}
	if s, ok := decisionVal.(string); ok && strings.TrimSpace(s) == "" {
		return fmt.Errorf("permission dialog answer.decision must not be empty: %w", domain.ErrBadRequest)
	}

	consts, err := domain.PermissionSchemaDecisionConsts(schema)
	if err != nil {
		return err
	}
	if domain.CountExactJSONMatches(decisionVal, consts) != 1 {
		return fmt.Errorf("permission dialog decision does not uniquely match schema const: %w", domain.ErrBadRequest)
	}

	payload, _, err := domain.DecodeJSONObjectWithNumbers(rawPayload)
	if err != nil {
		return fmt.Errorf("permission dialog payload is invalid: %w", domain.ErrBadRequest)
	}
	available, err := domain.PermissionAvailableDecisions(payload)
	if err != nil {
		return err
	}
	if available != nil && domain.CountExactJSONMatches(decisionVal, available) != 1 {
		return fmt.Errorf("permission dialog decision does not uniquely match availableDecisions: %w", domain.ErrBadRequest)
	}
	if !exactNumbers && domain.ContainsJSONNumber(decisionVal) {
		rounded, ok := legacyPermissionValue(decisionVal)
		if !ok || hasLegacyPermissionCollision(rounded, consts) || hasLegacyPermissionCollision(rounded, available) {
			return fmt.Errorf("numeric permission decision requires an exact JSON answer: %w", domain.ErrBadRequest)
		}
	}

	return nil
}

// Legacy clients can collapse distinct JSON numbers into the same binary64
// value before sending an answer. This comparison only rejects collisions.
func hasLegacyPermissionCollision(rounded any, candidates []any) bool {
	matches := 0
	for _, candidate := range candidates {
		value, ok := legacyPermissionValue(candidate)
		if ok && reflect.DeepEqual(rounded, value) {
			matches++
			if matches > 1 {
				return true
			}
		}
	}
	return false
}

func legacyPermissionValue(value any) (any, bool) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var rounded any
	if err := json.Unmarshal(encoded, &rounded); err != nil {
		return nil, false
	}
	return rounded, true
}

func matchesApprovalDecision(decisionVal any, allowed []any) bool {
	if m, ok := decisionVal.(map[string]any); ok {
		if _, hasDenied := m["denied"]; hasDenied {
			if !isLegacyDeniedDecision(m) {
				return false
			}
			for _, candidate := range allowed {
				if reflect.DeepEqual(m, candidate) {
					return true
				}
				if cs, ok := candidate.(string); ok && cs == "denied" {
					return true
				}
				if cm, ok := candidate.(map[string]any); ok && isLegacyDeniedDecision(cm) {
					return true
				}
			}
			return false
		}
	}
	return matchesAnyJSONValue(decisionVal, allowed)
}

func isLegacyDeniedDecision(m map[string]any) bool {
	if len(m) != 1 {
		return false
	}
	rawDenied, ok := m["denied"]
	if !ok || rawDenied == nil {
		return false
	}
	inner, ok := rawDenied.(map[string]any)
	if !ok || len(inner) != 1 {
		return false
	}
	rej, ok := inner["rejection"]
	if !ok {
		return false
	}
	_, ok = rej.(string)
	return ok
}

func decodeOptionalJSONObject(raw json.RawMessage) map[string]any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil
	}
	return obj
}

func stringSliceField(obj map[string]any, key string) []string {
	if obj == nil {
		return nil
	}
	raw, ok := obj[key].([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func schemaPropertyEnum(schema map[string]any, prop string) []any {
	if schema == nil {
		return nil
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || props == nil {
		return nil
	}
	propSchema, ok := props[prop].(map[string]any)
	if !ok || propSchema == nil {
		return nil
	}
	enumVals, ok := propSchema["enum"].([]any)
	if !ok || len(enumVals) == 0 {
		return nil
	}
	return enumVals
}

func matchesAnyJSONValue(val any, allowed []any) bool {
	return domain.CountExactJSONMatches(val, allowed) > 0
}

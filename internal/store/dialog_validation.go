package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func validateDialogAnswer(dlg domain.Dialog, rawAnswer json.RawMessage) error {
	schema := decodeOptionalJSONObject(dlg.SchemaJSON)
	payload := decodeOptionalJSONObject(dlg.PayloadJSON)
	requiredFields := stringSliceField(schema, "required")
	kind := strings.ToLower(strings.TrimSpace(dlg.Kind))
	isUserInput := kind == "user_input" || slices.Contains(requiredFields, "answers")

	if isUserInput && hasSecretUserInputQuestion(payload) {
		return fmt.Errorf("user_input dialog with isSecret question cannot be answered in plaintext store: %w", domain.ErrForbidden)
	}

	trimmed := bytes.TrimSpace(rawAnswer)
	if len(trimmed) == 0 {
		return fmt.Errorf("dialog answer must be a JSON object: %w", domain.ErrBadRequest)
	}

	// Older Codex sessions stored these requests as confirm dialogs.
	isMCPElicitation := kind == domain.DialogKindMCPElicitation || (kind == "confirm" && payload["serverName"] != nil && payload["mode"] != nil)

	if !isMCPElicitation && !isUserInput && kind != "permissions" && isApprovalKind(kind) {
		if _, isPermissionSchema := schema["x-zavod-permission"]; isPermissionSchema {
			return validatePermissionSchemaAnswer(dlg.SchemaJSON, dlg.PayloadJSON, trimmed, requiredFields)
		}
	}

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
	case isApprovalKind(kind):
		return validateApprovalAnswer(answer, schema, payload)
	default:
		return nil
	}
}

func isApprovalKind(kind string) bool {
	return kind == "confirm" || kind == "approval" || strings.Contains(kind, "approval")
}

func hasSecretUserInputQuestion(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	questions, ok := payload["questions"].([]any)
	if !ok {
		return false
	}
	for _, qItem := range questions {
		qObj, ok := qItem.(map[string]any)
		if !ok || qObj == nil {
			continue
		}
		if isSecret, ok := qObj["isSecret"].(bool); ok && isSecret {
			return true
		}
		if isSecret, ok := qObj["is_secret"].(bool); ok && isSecret {
			return true
		}
	}
	return false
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

func validatePermissionSchemaAnswer(rawSchema, rawPayload, rawAnswer json.RawMessage, requiredFields []string) error {
	answer, present, err := decodeJSONObjectWithNumbers(rawAnswer)
	if err != nil || !present {
		return fmt.Errorf("dialog answer must be a JSON object: %w", domain.ErrBadRequest)
	}
	for _, field := range requiredFields {
		val, exists := answer[field]
		if !exists || val == nil {
			return fmt.Errorf("dialog answer missing required field %q: %w", field, domain.ErrBadRequest)
		}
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

	schema, _, err := decodeJSONObjectWithNumbers(rawSchema)
	if err != nil {
		return fmt.Errorf("permission dialog schema is invalid: %w", domain.ErrBadRequest)
	}
	meta, ok := schema["x-zavod-permission"].(map[string]any)
	if !ok || meta == nil {
		return fmt.Errorf("permission dialog schema x-zavod-permission must be an object: %w", domain.ErrBadRequest)
	}

	consts, err := permissionSchemaDecisionConsts(schema)
	if err != nil {
		return err
	}
	if countDeepEqual(decisionVal, consts) != 1 {
		return fmt.Errorf("permission dialog decision does not uniquely match schema const: %w", domain.ErrBadRequest)
	}

	payload, _, err := decodeJSONObjectWithNumbers(rawPayload)
	if err != nil {
		return fmt.Errorf("permission dialog payload is invalid: %w", domain.ErrBadRequest)
	}
	if rawAvail, exists := payload["availableDecisions"]; exists {
		avail, ok := rawAvail.([]any)
		if !ok || len(avail) == 0 {
			return fmt.Errorf("permission dialog availableDecisions must be a non-empty array: %w", domain.ErrBadRequest)
		}
		for _, item := range avail {
			if item == nil {
				return fmt.Errorf("permission dialog availableDecisions contains null option: %w", domain.ErrBadRequest)
			}
		}
		if countDeepEqual(decisionVal, avail) != 1 {
			return fmt.Errorf("permission dialog decision does not uniquely match availableDecisions: %w", domain.ErrBadRequest)
		}
	}

	return nil
}

func permissionSchemaDecisionConsts(schema map[string]any) ([]any, error) {
	props, ok := schema["properties"].(map[string]any)
	if !ok || props == nil {
		return nil, fmt.Errorf("permission dialog schema missing properties: %w", domain.ErrBadRequest)
	}
	decisionProp, ok := props["decision"].(map[string]any)
	if !ok || decisionProp == nil {
		return nil, fmt.Errorf("permission dialog schema missing decision property: %w", domain.ErrBadRequest)
	}
	for _, conflicting := range []string{"const", "enum", "oneOf"} {
		if _, has := decisionProp[conflicting]; has {
			return nil, fmt.Errorf("permission dialog schema decision has conflicting keyword %q: %w", conflicting, domain.ErrBadRequest)
		}
	}
	rawAnyOf, ok := decisionProp["anyOf"].([]any)
	if !ok || len(rawAnyOf) == 0 {
		return nil, fmt.Errorf("permission dialog schema decision requires non-empty anyOf: %w", domain.ErrBadRequest)
	}
	consts := make([]any, 0, len(rawAnyOf))
	for _, item := range rawAnyOf {
		branch, ok := item.(map[string]any)
		if !ok || branch == nil {
			return nil, fmt.Errorf("permission dialog schema anyOf branch must be an object: %w", domain.ErrBadRequest)
		}
		for _, conflicting := range []string{"enum", "oneOf", "anyOf"} {
			if _, has := branch[conflicting]; has {
				return nil, fmt.Errorf("permission dialog schema anyOf branch has conflicting keyword %q: %w", conflicting, domain.ErrBadRequest)
			}
		}
		constVal, hasConst := branch["const"]
		if !hasConst || constVal == nil {
			return nil, fmt.Errorf("permission dialog schema anyOf branch missing const: %w", domain.ErrBadRequest)
		}
		consts = append(consts, constVal)
	}
	return consts, nil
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

func decodeJSONObjectWithNumbers(raw json.RawMessage) (map[string]any, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, true, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, true, fmt.Errorf("trailing JSON data")
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		return nil, true, fmt.Errorf("expected JSON object")
	}
	return obj, true, nil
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
	return countDeepEqual(val, allowed) > 0
}

func countDeepEqual(val any, candidates []any) int {
	matches := 0
	for _, candidate := range candidates {
		if reflect.DeepEqual(val, candidate) {
			matches++
		}
	}
	return matches
}

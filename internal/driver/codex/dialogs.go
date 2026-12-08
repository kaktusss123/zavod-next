package codex

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const mcpElicitationMethod = "mcpServer/elicitation/request"

type permissionContext struct {
	turnID     string
	toolCallID string
}

func (s *Session) provenPermissionContext(streamID string, payload map[string]any) permissionContext {
	threadID, ok := payload["threadId"].(string)
	if !ok || threadID == "" {
		return permissionContext{}
	}
	nativeTurnID, ok := payload["turnId"].(string)
	if !ok || nativeTurnID == "" {
		return permissionContext{}
	}
	var itemID string
	if rawItemID, exists := payload["itemId"]; exists && rawItemID != nil {
		itemID, ok = rawItemID.(string)
		if !ok {
			return permissionContext{}
		}
	}
	if streamID == "root" {
		// Root thread attribution requires the currently active root turn to match.
		if threadID != s.NativeSessionID() {
			return permissionContext{}
		}
		s.turnMu.Lock()
		var turnID string
		if s.activeTurn != nil && s.activeTurn.nativeID == nativeTurnID {
			turnID = s.activeTurn.localTurnID
			if turnID == "" {
				turnID = nativeTurnID
			}
		}
		s.turnMu.Unlock()
		if turnID == "" {
			return permissionContext{}
		}
		return permissionContext{turnID: turnID, toolCallID: itemID}
	}
	if streamID == "" {
		return permissionContext{}
	}
	// Known subagent threads use the same canonical turn ID mapping as emitEvent.
	s.eventMu.Lock()
	mapped, known := s.streamByThread[threadID]
	s.eventMu.Unlock()
	if known && mapped == streamID {
		return permissionContext{
			turnID:     s.canonicalTurnID(nativeTurnID),
			toolCallID: itemID,
		}
	}
	return permissionContext{}
}

func hasSecretUserInputQuestion(rawParams json.RawMessage) bool {
	var req struct {
		Questions []struct {
			IsSecret bool `json:"isSecret"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(rawParams, &req); err != nil {
		return false
	}
	for _, q := range req.Questions {
		if q.IsSecret {
			return true
		}
	}
	return false
}

func (s *Session) buildDialogSpec(method string, rawParams json.RawMessage, streamID string) (string, json.RawMessage, json.RawMessage) {
	payload := rawParams
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}

	switch method {
	case "item/tool/requestUserInput":
		return "user_input",
			json.RawMessage(`{"type":"object","required":["answers"],"properties":{"answers":{"type":"object","additionalProperties":{"type":"object","required":["answers"],"properties":{"answers":{"type":"array","items":{"type":"string"}}}}}}}`),
			payload

	case mcpElicitationMethod:
		return domain.DialogKindMCPElicitation,
			json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"enum":["accept","decline","cancel"]},"content":{"type":"object"}}}`),
			payload

	case "item/permissions/requestApproval":
		return "permissions",
			json.RawMessage(`{"type":"object","required":["permissions","scope"],"properties":{"permissions":{"type":"object"},"scope":{"type":"string","enum":["turn","session"]}}}`),
			payload

	case "execCommandApproval", "applyPatchApproval":
		var payloadObj map[string]any
		if err := json.Unmarshal(payload, &payloadObj); err != nil || payloadObj == nil {
			payloadObj = map[string]any{}
		}
		payloadObj["availableDecisions"] = []any{
			"approved",
			"approved_for_session",
			map[string]any{"denied": map[string]any{"rejection": ""}},
			"abort",
		}
		if normalizedPayload, err := json.Marshal(payloadObj); err == nil {
			payload = normalizedPayload
		}
		schemaBytes := json.RawMessage(`{"type":"object","required":["decision"],"properties":{"decision":{"oneOf":[{"type":"string","enum":["approved","approved_for_session","abort"]},{"type":"object","required":["denied"],"additionalProperties":false,"properties":{"denied":{"type":"object","required":["rejection"],"additionalProperties":false,"properties":{"rejection":{"type":"string"}}}}}]}}}`)
		return "confirm", schemaBytes, payload

	case "item/commandExecution/requestApproval":
		return s.buildApprovalDialog(payload, true, streamID)

	case "item/fileChange/requestApproval":
		return s.buildApprovalDialog(payload, false, "")

	default:
		return "", nil, nil
	}
}

func (s *Session) buildApprovalDialog(payload json.RawMessage, allowPermissionSchema bool, streamID string) (string, json.RawMessage, json.RawMessage) {
	payloadObj, choices, explicit := parseApprovalPayload(payload)
	var schemaBytes json.RawMessage
	avail := choices
	if allowPermissionSchema && explicit && len(choices) > 0 {
		if options, ok := buildCodexPermissionOptions(choices); ok {
			command, _ := payloadObj["command"].(string)
			cwd, _ := payloadObj["cwd"].(string)
			reason, _ := payloadObj["reason"].(string)
			permCtx := s.provenPermissionContext(streamID, payloadObj)
			meta := domain.PermissionMetadata{
				Command:    command,
				Cwd:        cwd,
				Reason:     reason,
				TurnID:     permCtx.turnID,
				ToolCallID: permCtx.toolCallID,
				AnswerMode: domain.DialogAckModeWrittenToStdin,
			}
			if builtSchema, builtAvail, err := domain.BuildPermissionDialog(meta, options); err == nil {
				schemaBytes = builtSchema
				avail = builtAvail
			}
		}
	}
	if schemaBytes == nil {
		schemaBytes = legacyApprovalSchema(avail)
	}
	payloadObj["availableDecisions"] = avail
	if normalized, err := json.Marshal(payloadObj); err == nil {
		payload = normalized
	}
	return "confirm", schemaBytes, payload
}

func legacyApprovalSchema(avail []any) json.RawMessage {
	if avail == nil {
		avail = []any{}
	}
	decisionProp := map[string]any{
		"enum": avail,
	}
	allStrings := true
	for _, item := range avail {
		if _, ok := item.(string); !ok {
			allStrings = false
			break
		}
	}
	if allStrings {
		decisionProp["type"] = "string"
	}
	schemaBytes, _ := json.Marshal(map[string]any{
		"type":     "object",
		"required": []string{"decision"},
		"properties": map[string]any{
			"decision": decisionProp,
		},
	})
	return schemaBytes
}

func parseApprovalPayload(raw json.RawMessage) (map[string]any, []any, bool) {
	payload, present, err := domain.DecodeJSONObjectWithNumbers(raw)
	if err != nil || !present {
		return map[string]any{}, []any{}, false
	}
	v, exists := payload["availableDecisions"]
	if !exists || v == nil {
		return payload, []any{"accept", "acceptForSession", "decline", "cancel"}, false
	}
	choices, ok := v.([]any)
	if !ok {
		return payload, []any{}, false
	}
	return payload, choices, true
}

func buildCodexPermissionOptions(choices []any) ([]domain.PermissionDecisionOption, bool) {
	keys := make([]string, len(choices))
	counts := make(map[string]int, len(choices))
	for i, choice := range choices {
		if choice == nil {
			return nil, false
		}
		raw, err := json.Marshal(choice)
		if err != nil {
			return nil, false
		}
		key := string(raw)
		keys[i] = key
		counts[key]++
	}
	options := make([]domain.PermissionDecisionOption, len(choices))
	for i, choice := range choices {
		meta := domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindUnknown}
		if counts[keys[i]] == 1 {
			meta = classifyCodexCommandDecision(choice)
		}
		options[i] = domain.PermissionDecisionOption{
			Const:  choice,
			Option: meta,
		}
	}
	return options, true
}

func classifyCodexCommandDecision(choice any) domain.PermissionOptionMetadata {
	switch v := choice.(type) {
	case string:
		switch v {
		case "accept":
			return domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}
		case "decline":
			return domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindDenyOnce}
		case "cancel":
			return domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}
		case "acceptForSession":
			return domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowSession}
		default:
			return domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindUnknown}
		}
	case map[string]any:
		if prefix, ok := parseExecpolicyAmendmentPrefix(v); ok {
			return domain.PermissionOptionMetadata{
				Kind:   domain.PermissionOptionKindAllowRule,
				Prefix: prefix,
			}
		}
		return domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindUnknown}
	default:
		return domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindUnknown}
	}
}

func parseExecpolicyAmendmentPrefix(m map[string]any) ([]string, bool) {
	if len(m) != 1 {
		return nil, false
	}
	rawAmend, ok := m["acceptWithExecpolicyAmendment"]
	if !ok {
		return nil, false
	}
	amendObj, ok := rawAmend.(map[string]any)
	if !ok || len(amendObj) != 1 {
		return nil, false
	}
	rawPrefix, ok := amendObj["execpolicy_amendment"]
	if !ok {
		return nil, false
	}
	items, ok := rawPrefix.([]any)
	if !ok || len(items) == 0 {
		return nil, false
	}
	prefix := make([]string, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		prefix[i] = s
	}
	if strings.TrimSpace(prefix[0]) == "" {
		return nil, false
	}
	return prefix, true
}

func buildDialogResponse(dlg pendingDialog, answer []byte) (any, error) {
	if len(answer) == 0 {
		return nil, fmt.Errorf("%w: empty dialog answer", domain.ErrBadRequest)
	}

	switch dlg.method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		obj, present, err := domain.DecodeJSONObjectWithNumbers(answer)
		if err != nil || !present {
			return nil, fmt.Errorf("%w: dialog answer must be a JSON object", domain.ErrBadRequest)
		}
		decision, ok := obj["decision"]
		if !ok {
			return nil, fmt.Errorf("%w: approval answer requires decision field", domain.ErrBadRequest)
		}
		_, avail, _ := parseApprovalPayload(dlg.params)
		matched, err := matchApprovalDecision(decision, avail)
		if err != nil {
			return nil, err
		}
		return map[string]any{"decision": matched}, nil
	}

	var obj map[string]any
	if err := json.Unmarshal(answer, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("%w: dialog answer must be a JSON object", domain.ErrBadRequest)
	}

	switch dlg.method {
	case "execCommandApproval", "applyPatchApproval":
		decision, ok := obj["decision"]
		if !ok {
			return nil, fmt.Errorf("%w: legacy approval answer requires decision field", domain.ErrBadRequest)
		}
		matched, err := matchLegacyReviewDecision(decision)
		if err != nil {
			return nil, err
		}
		return map[string]any{"decision": matched}, nil

	case "item/permissions/requestApproval":
		perms, ok := obj["permissions"].(map[string]any)
		if !ok || perms == nil {
			return nil, fmt.Errorf("%w: permissions answer requires permissions object", domain.ErrBadRequest)
		}
		scope, ok := obj["scope"].(string)
		if !ok || (scope != "turn" && scope != "session") {
			return nil, fmt.Errorf("%w: permissions answer requires scope \"turn\" or \"session\"", domain.ErrBadRequest)
		}
		if err := validatePermissionsSubset(dlg.params, perms); err != nil {
			return nil, err
		}
		return map[string]any{
			"permissions": perms,
			"scope":       scope,
		}, nil

	case "item/tool/requestUserInput":
		return buildUserInputResponse(dlg.params, obj)

	case mcpElicitationMethod:
		var params map[string]any
		_ = json.Unmarshal(dlg.params, &params)
		if err := domain.ValidateMCPElicitationAnswer(params, obj); err != nil {
			return nil, err
		}
		return obj, nil

	default:
		return nil, fmt.Errorf("%w: unsupported dialog method %q", domain.ErrBadRequest, dlg.method)
	}
}

func matchLegacyReviewDecision(decision any) (any, error) {
	switch d := decision.(type) {
	case string:
		switch d {
		case "approved", "approved_for_session", "abort":
			return d, nil
		default:
			return nil, fmt.Errorf("%w: unsupported legacy review decision %q", domain.ErrBadRequest, d)
		}
	case map[string]any:
		if len(d) != 1 {
			return nil, fmt.Errorf("%w: unsupported legacy review decision object", domain.ErrBadRequest)
		}
		rawDenied, ok := d["denied"]
		if !ok {
			return nil, fmt.Errorf("%w: unsupported legacy review decision object", domain.ErrBadRequest)
		}
		deniedObj, ok := rawDenied.(map[string]any)
		if !ok || deniedObj == nil || len(deniedObj) != 1 {
			return nil, fmt.Errorf("%w: legacy denied decision requires object with rejection string", domain.ErrBadRequest)
		}
		rejection, ok := deniedObj["rejection"].(string)
		if !ok {
			return nil, fmt.Errorf("%w: legacy denied decision rejection must be a string", domain.ErrBadRequest)
		}
		return map[string]any{
			"denied": map[string]any{
				"rejection": rejection,
			},
		}, nil
	default:
		return nil, fmt.Errorf("%w: legacy review decision must be a string or denied object", domain.ErrBadRequest)
	}
}

func validatePermissionsSubset(reqParams json.RawMessage, granted map[string]any) error {
	if len(granted) == 0 {
		return nil
	}
	var parsedReq struct {
		Permissions map[string]any `json:"permissions"`
	}
	if err := json.Unmarshal(reqParams, &parsedReq); err != nil {
		return fmt.Errorf("%w: invalid requested permissions: %w", domain.ErrBadRequest, err)
	}
	return domain.ValidatePermissionGrant(granted, parsedReq.Permissions)
}

func isAllowedDecisionString(s string) bool {
	switch s {
	case "accept", "acceptForSession", "decline", "cancel":
		return true
	default:
		return false
	}
}

func isAllowedPolicyDecisionObject(m map[string]any) bool {
	if len(m) != 1 {
		return false
	}
	if v, ok := m["acceptWithExecpolicyAmendment"]; ok {
		sub, isObj := v.(map[string]any)
		return isObj && sub != nil
	}
	if v, ok := m["applyNetworkPolicyAmendment"]; ok {
		sub, isObj := v.(map[string]any)
		return isObj && sub != nil
	}
	return false
}

func matchApprovalDecision(decision any, available []any) (any, error) {
	switch d := decision.(type) {
	case string:
		if !isAllowedDecisionString(d) {
			return nil, fmt.Errorf("%w: unsupported approval decision %q", domain.ErrBadRequest, d)
		}
		for _, candidate := range available {
			if cs, ok := candidate.(string); ok && cs == d {
				return cs, nil
			}
		}
		return nil, fmt.Errorf("%w: decision %q is not in availableDecisions", domain.ErrBadRequest, d)

	case map[string]any:
		if !isAllowedPolicyDecisionObject(d) {
			return nil, fmt.Errorf("%w: unsupported policy decision object", domain.ErrBadRequest)
		}
		var matched map[string]any
		matchCount := 0
		for _, candidate := range available {
			if cm, ok := candidate.(map[string]any); ok && reflect.DeepEqual(d, cm) {
				matched = cm
				matchCount++
			}
		}
		if matchCount != 1 {
			return nil, fmt.Errorf("%w: policy decision does not uniquely match availableDecisions", domain.ErrBadRequest)
		}
		return matched, nil

	default:
		return nil, fmt.Errorf("%w: approval decision must be a string or policy object", domain.ErrBadRequest)
	}
}

func buildUserInputResponse(reqParams json.RawMessage, obj map[string]any) (any, error) {
	var payload map[string]any
	if err := json.Unmarshal(reqParams, &payload); err != nil {
		return nil, fmt.Errorf("%w: invalid question payload: %w", domain.ErrBadRequest, err)
	}
	normalized, err := domain.NormalizeQuestionAnswers(payload, obj)
	if err != nil {
		return nil, err
	}
	return map[string]any{"answers": normalized}, nil
}

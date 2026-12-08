package agy

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type permissionOptionWire struct {
	ID   string `json:"optionId"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type unavailablePermissionOption struct {
	OptionID   string `json:"optionId,omitempty"`
	Name       string `json:"name,omitempty"`
	NativeKind string `json:"nativeKind,omitempty"`
}

type parsedServerRequest struct {
	method          string
	nativeSessionID string
	validAddress    bool
	toolCallID      string
	hasSecretMarker bool

	// Preserved for normal dialog construction without re-parsing common fields.
	toolCallRaw        json.RawMessage
	toolCall           map[string]any
	toolCallInvalid    bool
	optionsRaw         json.RawMessage
	elicitationPayload map[string]any
}

func parseServerRequest(method string, raw json.RawMessage) parsedServerRequest {
	hasSecret := domain.HasSecretMarkerJSON(raw)
	switch method {
	case permissionMethod:
		var env struct {
			SessionID string          `json:"sessionId"`
			ToolCall  json.RawMessage `json:"toolCall"`
			Options   json.RawMessage `json:"options"`
		}
		if json.Unmarshal(raw, &env) != nil || strings.TrimSpace(env.SessionID) == "" {
			return parsedServerRequest{method: method, hasSecretMarker: hasSecret}
		}
		parsed := parsedServerRequest{
			method:          method,
			nativeSessionID: env.SessionID,
			validAddress:    true,
			hasSecretMarker: hasSecret,
			toolCallRaw:     env.ToolCall,
			optionsRaw:      env.Options,
		}
		if trimmed := bytes.TrimSpace(env.ToolCall); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			dec := json.NewDecoder(bytes.NewReader(trimmed))
			dec.UseNumber()
			if err := dec.Decode(&parsed.toolCall); err != nil {
				parsed.toolCallInvalid = true
			} else if parsed.toolCall != nil {
				parsed.toolCallID, _ = parsed.toolCall["toolCallId"].(string)
			}
		}
		return parsed

	case elicitationMethod:
		if hasSecret {
			var env struct {
				SessionID json.RawMessage `json:"sessionId"`
			}
			if json.Unmarshal(raw, &env) != nil {
				return parsedServerRequest{method: method, hasSecretMarker: true}
			}
			trimmed := bytes.TrimSpace(env.SessionID)
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				return parsedServerRequest{method: method, validAddress: true, hasSecretMarker: true}
			}
			var id string
			if json.Unmarshal(trimmed, &id) != nil {
				return parsedServerRequest{method: method, hasSecretMarker: true}
			}
			return parsedServerRequest{
				method:          method,
				nativeSessionID: id,
				validAddress:    true,
				hasSecretMarker: true,
			}
		}
		var payload map[string]any
		if json.Unmarshal(raw, &payload) != nil || payload == nil {
			return parsedServerRequest{method: method}
		}
		nativeID, validID := payload["sessionId"].(string)
		if payload["sessionId"] != nil && !validID {
			return parsedServerRequest{method: method}
		}
		return parsedServerRequest{
			method:             method,
			nativeSessionID:    nativeID,
			validAddress:       true,
			elicitationPayload: payload,
		}

	default:
		return parsedServerRequest{method: method, hasSecretMarker: hasSecret}
	}
}

func (p parsedServerRequest) matchesSession(sessionID string) bool {
	if !p.validAddress || sessionID == "" {
		return false
	}
	if p.method == permissionMethod {
		return strings.TrimSpace(p.nativeSessionID) != "" && p.nativeSessionID == sessionID
	}
	return p.nativeSessionID == "" || p.nativeSessionID == sessionID
}

func (p parsedServerRequest) isSecretForTools(tools map[string]toolSnapshot) bool {
	return p.hasSecretMarker ||
		(p.method == permissionMethod && p.toolCallID != "" && tools[p.toolCallID].secret)
}

// withProvenStartToolCall replaces the incoming permission's toolCall fields
// with a minimal object derived solely from the active turn's proven ordinary
// tool_call start, preventing unverified fields on the permission RPC from
// leaking into the opened dialog payload or schema metadata.
func (p parsedServerRequest) withProvenStartToolCall(start toolSnapshot) parsedServerRequest {
	safeMap := map[string]any{
		"toolCallId": p.toolCallID,
		"rawInput":   start.startRawInputObj,
	}
	rawObj := map[string]any{
		"toolCallId": p.toolCallID,
		"rawInput":   start.startRawInputRaw,
	}
	if start.startTitle != "" {
		safeMap["title"] = start.startTitle
		rawObj["title"] = start.startTitle
	}
	encoded, _ := json.Marshal(rawObj)
	p.toolCall = safeMap
	p.toolCallRaw = encoded
	p.toolCallInvalid = false
	return p
}

func buildPermissionDialog(pending *pendingDialog, turnID string, parsed parsedServerRequest) (domain.Dialog, bool) {
	var dialog domain.Dialog
	if parsed.toolCallInvalid {
		return dialog, false
	}
	var optionsWire []permissionOptionWire
	if len(parsed.optionsRaw) == 0 || json.Unmarshal(parsed.optionsRaw, &optionsWire) != nil || len(optionsWire) == 0 {
		return dialog, false
	}
	pending.toolCallID = parsed.toolCallID
	pending.decisions = make(map[string]string, len(optionsWire))
	options := make([]domain.PermissionDecisionOption, 0, len(optionsWire)+1)
	var unavailable []unavailablePermissionOption
	ids := make(map[string]bool, len(optionsWire))
	for _, option := range optionsWire {
		if strings.TrimSpace(option.ID) == "" || strings.TrimSpace(option.Name) == "" || ids[option.ID] {
			return dialog, false
		}
		ids[option.ID] = true
		var (
			decision string
			optKind  domain.PermissionOptionKind
		)
		switch option.Kind {
		case "allow_once":
			decision = "approved"
			optKind = domain.PermissionOptionKindAllowOnce
		case "reject_once":
			decision = "denied"
			optKind = domain.PermissionOptionKindDenyOnce
		case "allow_always", "reject_always":
			// ACP reports only option metadata without a verified persisted
			// rule proposal, so exclude persistent variants from the dialog
			// schema and accepted decisions while preserving their labels
			// for descriptive UI disclosure.
			unavailable = append(unavailable, unavailablePermissionOption{
				OptionID:   option.ID,
				Name:       option.Name,
				NativeKind: option.Kind,
			})
			continue
		default:
			return dialog, false
		}
		if pending.decisions[decision] != "" {
			decision = option.ID
			switch decision {
			case "", cancelDecision, "approved", "approved_for_session", "denied", "Always allow", "Always deny", "accept", "acceptForSession", "decline", "abort":
				return dialog, false
			}
			if pending.decisions[decision] != "" {
				return dialog, false
			}
		}
		pending.decisions[decision] = option.ID
		options = append(options, domain.PermissionDecisionOption{
			Const: decision,
			Option: domain.PermissionOptionMetadata{
				Kind:       optKind,
				OptionID:   option.ID,
				Name:       option.Name,
				NativeKind: option.Kind,
			},
		})
	}
	if len(options) == 0 && len(unavailable) == 0 {
		return dialog, false
	}
	options = append(options, domain.PermissionDecisionOption{
		Const:  cancelDecision,
		Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel},
	})

	meta := extractAgyPermissionMeta(parsed.toolCall, turnID, parsed.toolCallID)
	schemaJSON, availableDecisions, err := domain.BuildPermissionDialog(meta, options)
	if err != nil {
		return dialog, false
	}
	title, _ := parsed.toolCall["title"].(string)
	if strings.TrimSpace(title) == "" {
		title = "Antigravity permission"
	}
	payload := map[string]any{
		"title":              title,
		"toolCall":           parsed.toolCallRaw,
		"availableDecisions": availableDecisions,
	}
	if len(unavailable) > 0 {
		payload["unavailablePermissionOptions"] = unavailable
	}
	dialog.Kind = "confirm"
	dialog.PayloadJSON, _ = json.Marshal(payload)
	dialog.SchemaJSON = schemaJSON
	return dialog, true
}

func extractAgyPermissionMeta(toolCall map[string]any, turnID, toolCallID string) domain.PermissionMetadata {
	meta := domain.PermissionMetadata{
		TurnID:     turnID,
		ToolCallID: toolCallID,
		AnswerMode: domain.DialogAckModeWrittenToStdin,
	}
	if toolCall == nil {
		return meta
	}
	rawInput, rawInputPresent := toolCall["rawInput"]
	args, argsPresent := toolCall["args"]
	rawMap, rawOK := rawInput.(map[string]any)
	if rawInputPresent && rawInput != nil && !rawOK {
		return meta
	}
	argsMap, argsOK := args.(map[string]any)
	if argsPresent && args != nil && !argsOK {
		return meta
	}
	sources := []map[string]any{toolCall, rawMap, argsMap}
	command, ok := consistentStringField(sources, "CommandLine")
	if !ok {
		return meta
	}
	cwd, ok := consistentStringField(sources, "Cwd", "cwd")
	if !ok {
		return meta
	}
	summary, ok := consistentStringField(sources, "toolSummary")
	if !ok {
		return meta
	}
	meta.Command = command
	meta.Cwd = cwd
	meta.Summary = summary
	return meta
}

func consistentStringField(sources []map[string]any, keys ...string) (string, bool) {
	var found string
	for _, src := range sources {
		if src == nil {
			continue
		}
		for _, key := range keys {
			val, exists := src[key]
			if !exists || val == nil {
				continue
			}
			s, ok := val.(string)
			if !ok {
				return "", false
			}
			if s == "" {
				continue
			}
			if found != "" && found != s {
				return "", false
			}
			found = s
		}
	}
	return found, true
}

func buildElicitationDialog(pending *pendingDialog, parsed parsedServerRequest) (domain.Dialog, bool) {
	var dialog domain.Dialog
	payload := parsed.elicitationPayload
	if payload == nil {
		return dialog, false
	}
	pending.payload = payload
	if mode := payload["mode"]; mode != nil && mode != "form" {
		return dialog, false
	}
	payload["mode"] = "form"
	// ACP form requests can omit the MCP server name.
	if payload["serverName"] == nil {
		payload["serverName"] = "Antigravity"
	}
	if schema, ok := payload["requestedSchema"].(map[string]any); ok && schema["type"] == nil {
		schema["type"] = "object"
	}
	if domain.ValidateMCPElicitationRequest(payload) != nil {
		return dialog, false
	}
	dialog.Kind = domain.DialogKindMCPElicitation
	dialog.PayloadJSON, _ = json.Marshal(payload)
	dialog.SchemaJSON = json.RawMessage(`{"type":"object","required":["action"]}`)
	return dialog, true
}

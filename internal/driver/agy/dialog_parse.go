package agy

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"unicode"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type permissionOptionWire struct {
	ID   string `json:"optionId"`
	Kind string `json:"kind"`
	Name string `json:"name"`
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

func buildPermissionDialog(pending *pendingDialog, turnID string, parsed parsedServerRequest) (domain.Dialog, bool) {
	var dialog domain.Dialog
	if parsed.toolCallInvalid || parsed.hasSecretMarker {
		return dialog, false
	}
	var optionsWire []permissionOptionWire
	if len(parsed.optionsRaw) == 0 || json.Unmarshal(parsed.optionsRaw, &optionsWire) != nil || len(optionsWire) == 0 {
		return dialog, false
	}
	pending.toolCallID = parsed.toolCallID
	pending.decisions = make(map[string]string, len(optionsWire))
	options := make([]domain.PermissionDecisionOption, 0, len(optionsWire)+1)
	ids := make(map[string]bool, len(optionsWire))
	allowOnceCount := 0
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
			allowOnceCount++
			decision = "approved"
			optKind = domain.PermissionOptionKindAllowOnce
		case "reject_once":
			decision = "denied"
			optKind = domain.PermissionOptionKindDenyOnce
		case "allow_always":
			decision = "allow_always"
			optKind = domain.PermissionOptionKindAllowAlways
		case "reject_always":
			decision = "deny_always"
			optKind = domain.PermissionOptionKindDenyAlways
		default:
			return dialog, false
		}
		if pending.decisions[decision] != "" {
			decision = option.ID
			switch decision {
			case "", cancelDecision, "approved", "approved_for_session", "denied", "allow_always", "deny_always", "Always allow", "Always deny", "accept", "acceptForSession", "decline", "abort":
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
	if len(options) == 0 {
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
	// Pending dialog titles are also used in shared session summaries.
	// Keep the full request available to the operator deciding this action.
	if meta.ActionKind == domain.PermissionActionKindMCP && (meta.Target == "zavod/zavod_schedule_change" || meta.Target == "zavod/zavod_schedules") {
		title = meta.Target
		pending.scheduleTarget = meta.Target
	}
	if strings.TrimSpace(title) == "" {
		title = "Antigravity permission"
	}
	payload := map[string]any{
		"title":              title,
		"toolCall":           parsed.toolCallRaw,
		"availableDecisions": availableDecisions,
	}
	dialog.Kind = "confirm"
	// A category or a display title alone does not identify the operation.
	identified := strings.TrimSpace(meta.Command) != ""
	if meta.ActionKind != domain.PermissionActionKindExecute {
		identified = meta.Target != "" && strings.TrimSpace(meta.Summary) != ""
	}
	dialog.AutoApproveOnce = allowOnceCount == 1 && strings.TrimSpace(meta.ToolCallID) != "" && meta.ActionKind != "" && identified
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
	path, ok := consistentStringField(sources, "Path", "path", "TargetFile", "file_path", "filePath")
	if !ok {
		return meta
	}
	url, ok := consistentStringField(sources, "Url", "url", "uri")
	if !ok {
		return meta
	}
	name, _ := toolCall["name"].(string)
	extra, extraOK := toolCall["_meta"].(map[string]any)
	metaName, _ := extra["toolName"].(string)
	if isMCPWrapper(name) || isMCPWrapper(metaName) {
		// ACP uses execute for this wrapper. Only the structured invocation,
		// never title or toolSummary, identifies the action being approved.
		meta.ActionKind = domain.PermissionActionKindMCP
		if !extraOK && toolCall["_meta"] != nil {
			return meta
		}
		kind := toolCall["kind"]
		if command != "" || (kind != nil && kind != "" && kind != "execute" && kind != "mcp") ||
			(toolCall["name"] != nil && !isMCPWrapper(name)) || (extra["toolName"] != nil && !isMCPWrapper(metaName)) {
			return meta
		}
		meta.Cwd = cwd
		meta.Target = mcpToolTarget(rawMap, argsMap)
		meta.Summary = meta.Target
		return meta
	}
	if isWorkflowTool(name) || isWorkflowTool(metaName) {
		// ACP reports kind="other" for run_workflow. Only a consistent, valid
		// structured invocation identifies the workflow being approved.
		meta.ActionKind = domain.PermissionActionKindOther
		if !extraOK && toolCall["_meta"] != nil {
			return meta
		}
		kind := toolCall["kind"]
		if command != "" || (kind != nil && kind != "" && kind != "other" && kind != "execute") ||
			(toolCall["name"] != nil && !isWorkflowTool(name)) || (extra["toolName"] != nil && !isWorkflowTool(metaName)) {
			return meta
		}
		target, workflowSummary, ok := workflowToolTarget(rawMap, argsMap)
		if !ok {
			return meta
		}
		meta.Cwd = cwd
		meta.Target = target
		meta.Summary = workflowSummary
		return meta
	}
	actionKind, ok := classifyAgyPermissionAction(toolCall, command)
	if !ok {
		return meta
	}
	if command == "" && summary == "" && strings.TrimSpace(path) != "" {
		if title, ok := toolCall["title"].(string); ok {
			summary = strings.TrimSpace(title)
		}
	}
	meta.ActionKind = actionKind
	if strings.TrimSpace(path) != "" {
		meta.Target = strings.TrimSpace(path)
	} else if strings.TrimSpace(url) != "" {
		meta.Target = strings.TrimSpace(url)
	}
	meta.Command = command
	meta.Cwd = cwd
	meta.Summary = summary
	return meta
}

func classifyAgyPermissionAction(toolCall map[string]any, command string) (domain.PermissionActionKind, bool) {
	var specific domain.PermissionActionKind
	addSpecific := func(k domain.PermissionActionKind) bool {
		if k == "" {
			return true
		}
		if specific == "" {
			specific = k
			return true
		}
		return specific == k
	}
	if metaMap, ok := toolCall["_meta"].(map[string]any); ok {
		if tn, ok := metaMap["toolName"].(string); ok && strings.TrimSpace(tn) != "" {
			if !addSpecific(classifyPermissionToolName(tn)) {
				return "", false
			}
		}
	}
	if name, ok := toolCall["name"].(string); ok && strings.TrimSpace(name) != "" {
		if !addSpecific(classifyPermissionToolName(name)) {
			return "", false
		}
	}
	var acpKind domain.PermissionActionKind
	if kind, ok := toolCall["kind"].(string); ok && strings.TrimSpace(kind) != "" {
		acpKind = classifyPermissionACPKind(kind)
	}

	resolved := specific
	if resolved == "" {
		resolved = acpKind
	} else if acpKind != "" && resolved != acpKind {
		// Allow only coarse ACP kind refinement where tool name is strictly more specific:
		// write_file / delete_file with kind="edit", or search tools with kind="read".
		compatible := ((resolved == domain.PermissionActionKindWrite || resolved == domain.PermissionActionKindDelete) &&
			acpKind == domain.PermissionActionKindEdit) ||
			(resolved == domain.PermissionActionKindSearch && acpKind == domain.PermissionActionKindRead)
		if !compatible {
			return "", false
		}
	}
	if strings.TrimSpace(command) != "" {
		if resolved != "" && resolved != domain.PermissionActionKindExecute {
			return "", false
		}
		resolved = domain.PermissionActionKindExecute
	}
	return resolved, true
}

func classifyPermissionToolName(name string) domain.PermissionActionKind {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "read_file", "view_file", "view_file_outline", "view_code_item", "read":
		return domain.PermissionActionKindRead
	case "write_file", "write_to_file", "write":
		return domain.PermissionActionKindWrite
	case "edit_file", "replace_file_content", "multi_replace_file_content", "apply_patch", "edit":
		return domain.PermissionActionKindEdit
	case "delete_file", "remove_file", "delete":
		return domain.PermissionActionKindDelete
	case "run_command", "bash", "shell", "terminal", "execute", "command_status", "send_command_input":
		return domain.PermissionActionKindExecute
	case "grep_search", "grep", "search_files", "ripgrep", "find_by_name", "list_dir", "list_files", "ls", "glob", "find", "search_web", "web_search", "websearch":
		return domain.PermissionActionKindSearch
	case "read_url_content", "fetch_url", "fetch":
		return domain.PermissionActionKindFetch
	}
	if strings.HasPrefix(lower, "mcp_") || strings.HasPrefix(lower, "mcp:") {
		return domain.PermissionActionKindMCP
	}
	return ""
}

func classifyPermissionACPKind(kind string) domain.PermissionActionKind {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "read":
		return domain.PermissionActionKindRead
	case "write":
		return domain.PermissionActionKindWrite
	case "edit", "move":
		return domain.PermissionActionKindEdit
	case "delete":
		return domain.PermissionActionKindDelete
	case "execute":
		return domain.PermissionActionKindExecute
	case "search":
		return domain.PermissionActionKindSearch
	case "fetch":
		return domain.PermissionActionKindFetch
	case "mcp":
		return domain.PermissionActionKindMCP
	default:
		return ""
	}
}

func isWorkflowTool(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "run_workflow")
}

// ACP can repeat the workflow invocation in rawInput and args. Require them to
// match completely and carry exactly one of Script or ScriptPath.
func workflowToolTarget(input, args map[string]any) (target, summary string, ok bool) {
	if input == nil {
		input = args
	} else if args != nil && !reflect.DeepEqual(input, args) {
		return "", "", false
	}
	if input == nil {
		return "", "", false
	}
	script, ok := optionalStringField(input, "Script")
	if !ok {
		return "", "", false
	}
	scriptPath, ok := optionalStringField(input, "ScriptPath")
	if !ok {
		return "", "", false
	}
	hasScript := strings.TrimSpace(script) != ""
	hasScriptPath := strings.TrimSpace(scriptPath) != ""
	if hasScript == hasScriptPath {
		return "", "", false
	}
	if hasScriptPath && (strings.TrimSpace(scriptPath) != scriptPath || strings.IndexFunc(scriptPath, unicode.IsControl) != -1) {
		return "", "", false
	}
	desc, ok := optionalStringField(input, "Description")
	if !ok {
		return "", "", false
	}
	if rawArgs, exists := input["Args"]; exists && rawArgs != nil {
		if _, ok := rawArgs.(map[string]any); !ok {
			return "", "", false
		}
	}
	if hasScriptPath {
		target = scriptPath
	} else {
		target = "run_workflow"
	}
	summary = strings.TrimSpace(desc)
	if summary == "" {
		summary = target
	}
	return target, summary, true
}

func optionalStringField(m map[string]any, key string) (string, bool) {
	val, exists := m[key]
	if !exists || val == nil {
		return "", true
	}
	s, ok := val.(string)
	return s, ok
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

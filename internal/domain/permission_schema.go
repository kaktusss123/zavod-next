package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
)

// PermissionOptionKind classifies the verified semantic effect of a permission decision.
type PermissionOptionKind string

const (
	PermissionOptionKindAllowOnce    PermissionOptionKind = "allow_once"
	PermissionOptionKindDenyOnce     PermissionOptionKind = "deny_once"
	PermissionOptionKindAllowAlways  PermissionOptionKind = "allow_always"
	PermissionOptionKindDenyAlways   PermissionOptionKind = "deny_always"
	PermissionOptionKindCancel       PermissionOptionKind = "cancel"
	PermissionOptionKindAllowSession PermissionOptionKind = "allow_session"
	PermissionOptionKindAllowRule    PermissionOptionKind = "allow_rule"
	PermissionOptionKindUnknown      PermissionOptionKind = "unknown"
)

// PermissionOptionMetadata carries semantic metadata alongside an exact decision const.
type PermissionOptionMetadata struct {
	Kind       PermissionOptionKind `json:"kind"`
	OptionID   string               `json:"optionId,omitempty"`
	Name       string               `json:"name,omitempty"`
	NativeKind string               `json:"nativeKind,omitempty"`
	Prefix     []string             `json:"prefix,omitempty"`
}

// PermissionDecisionOption is one anyOf branch for properties.decision.
type PermissionDecisionOption struct {
	Const  any                      `json:"const"`
	Option PermissionOptionMetadata `json:"x-zavod-option"`
}

// PermissionActionKind classifies the harness-neutral action type requiring permission.
type PermissionActionKind string

const (
	PermissionActionKindRead    PermissionActionKind = "read"
	PermissionActionKindEdit    PermissionActionKind = "edit"
	PermissionActionKindWrite   PermissionActionKind = "write"
	PermissionActionKindDelete  PermissionActionKind = "delete"
	PermissionActionKindExecute PermissionActionKind = "execute"
	PermissionActionKindSearch  PermissionActionKind = "search"
	PermissionActionKindFetch   PermissionActionKind = "fetch"
	PermissionActionKindMCP     PermissionActionKind = "mcp"
	PermissionActionKindOther   PermissionActionKind = "other"
)

// PermissionMetadata is descriptive metadata emitted at x-zavod-permission.
type PermissionMetadata struct {
	ActionKind PermissionActionKind `json:"actionKind,omitempty"`
	Target     string               `json:"target,omitempty"`
	Command    string               `json:"command,omitempty"`
	Cwd        string               `json:"cwd,omitempty"`
	Reason     string               `json:"reason,omitempty"`
	Summary    string               `json:"summary,omitempty"`
	TurnID     string               `json:"turnId,omitempty"`
	ToolCallID string               `json:"toolCallId,omitempty"`
	AnswerMode DialogAckMode        `json:"answerMode,omitempty"`
}

// BuildPermissionDialog builds a specialized confirm permission schema and derives the
// compatible availableDecisions slice once from the same non-empty options list.
func BuildPermissionDialog(meta PermissionMetadata, options []PermissionDecisionOption) (json.RawMessage, []any, error) {
	if len(options) == 0 {
		return nil, nil, fmt.Errorf("%w: permission dialog requires at least one option", ErrBadRequest)
	}
	available := make([]any, len(options))
	for i, opt := range options {
		if opt.Const == nil {
			return nil, nil, fmt.Errorf("%w: permission option %d missing const value", ErrBadRequest, i)
		}
		if opt.Option.Kind == "" {
			return nil, nil, fmt.Errorf("%w: permission option %d missing semantic kind", ErrBadRequest, i)
		}
		available[i] = opt.Const
	}
	raw, err := json.Marshal(map[string]any{
		"type":     "object",
		"required": []string{"decision"},
		"properties": map[string]any{
			"decision": map[string]any{
				"anyOf": options,
			},
		},
		"x-zavod-permission": meta,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("marshal permission schema: %w", err)
	}
	return raw, available, nil
}

// DecodeJSONObjectWithNumbers decodes a single JSON object while preserving
// exact numeric lexemes as json.Number and rejecting trailing JSON tokens.
func DecodeJSONObjectWithNumbers(raw json.RawMessage) (map[string]any, bool, error) {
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

// HasPermissionSchemaExtension reports whether schema carries specialized
// permission markers (`x-zavod-permission` or `x-zavod-option`).
func HasPermissionSchemaExtension(schema map[string]any) bool {
	if schema == nil {
		return false
	}
	if _, ok := schema["x-zavod-permission"]; ok {
		return true
	}
	props, _ := schema["properties"].(map[string]any)
	decision, _ := props["decision"].(map[string]any)
	anyOf, _ := decision["anyOf"].([]any)
	for _, item := range anyOf {
		if branch, ok := item.(map[string]any); ok {
			if _, hasOpt := branch["x-zavod-option"]; hasOpt {
				return true
			}
		}
	}
	return false
}

// PermissionSchemaDecisionConsts enforces the closed structural key grammar
// emitted by BuildPermissionDialog; descriptive x-* metadata are only checked
// to be JSON objects (display field typing is validated in the browser).
func PermissionSchemaDecisionConsts(schema map[string]any) ([]any, error) {
	typ, _ := schema["type"].(string)
	req, _ := schema["required"].([]any)
	props, _ := schema["properties"].(map[string]any)
	meta, _ := schema["x-zavod-permission"].(map[string]any)
	if len(schema) != 4 || typ != "object" || len(req) != 1 || req[0] != "decision" || len(props) != 1 || meta == nil {
		return nil, fmt.Errorf("permission dialog schema is invalid: %w", ErrBadRequest)
	}
	decision, _ := props["decision"].(map[string]any)
	rawAnyOf, _ := decision["anyOf"].([]any)
	if len(decision) != 1 || len(rawAnyOf) == 0 {
		return nil, fmt.Errorf("permission dialog schema decision is invalid: %w", ErrBadRequest)
	}
	consts := make([]any, 0, len(rawAnyOf))
	for _, item := range rawAnyOf {
		branch, _ := item.(map[string]any)
		optMeta, _ := branch["x-zavod-option"].(map[string]any)
		constVal := branch["const"]
		if len(branch) != 2 || constVal == nil || optMeta == nil {
			return nil, fmt.Errorf("permission dialog schema anyOf branch is invalid: %w", ErrBadRequest)
		}
		consts = append(consts, constVal)
	}
	return consts, nil
}

// PermissionAvailableDecisions returns nil when the producer omitted the list.
func PermissionAvailableDecisions(payload map[string]any) ([]any, error) {
	raw, exists := payload["availableDecisions"]
	if !exists {
		return nil, nil
	}
	available, ok := raw.([]any)
	if !ok || len(available) == 0 {
		return nil, fmt.Errorf("permission dialog availableDecisions must be a non-empty array: %w", ErrBadRequest)
	}
	for _, decision := range available {
		if decision == nil {
			return nil, fmt.Errorf("permission dialog availableDecisions contains null option: %w", ErrBadRequest)
		}
	}
	return available, nil
}

// CountExactJSONMatches counts candidates structurally equal to val, preserving
// exact json.Number lexemes when inputs were decoded with UseNumber.
func CountExactJSONMatches(val any, candidates []any) int {
	matches := 0
	for _, candidate := range candidates {
		if reflect.DeepEqual(val, candidate) {
			matches++
		}
	}
	return matches
}

// ContainsJSONNumber reports whether val contains a json.Number at any nesting depth.
func ContainsJSONNumber(val any) bool {
	switch v := val.(type) {
	case json.Number:
		return true
	case []any:
		for _, item := range v {
			if ContainsJSONNumber(item) {
				return true
			}
		}
	case map[string]any:
		for _, item := range v {
			if ContainsJSONNumber(item) {
				return true
			}
		}
	}
	return false
}

// MarshalCanonicalJSON encodes val with sorted object keys, exact json.Number
// tokens, and unescaped HTML characters.
func MarshalCanonicalJSON(val any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(val); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// ExtractPermissionDecisionExactJSON derives the exact canonical JSON sidecar
// for numeric branches of a strict PermissionSchema. Only branches containing a
// JSON number at any depth that uniquely match both schema consts and
// payload.availableDecisions (when present) are included.
func ExtractPermissionDecisionExactJSON(schema, payload map[string]any) map[string]string {
	consts, err := PermissionSchemaDecisionConsts(schema)
	if err != nil {
		return nil
	}
	avail, err := PermissionAvailableDecisions(payload)
	if err != nil {
		return nil
	}

	var out map[string]string
	for i, constVal := range consts {
		if !ContainsJSONNumber(constVal) {
			continue
		}
		if CountExactJSONMatches(constVal, consts) != 1 {
			continue
		}
		if avail != nil && CountExactJSONMatches(constVal, avail) != 1 {
			continue
		}
		encoded, err := MarshalCanonicalJSON(constVal)
		if err != nil {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[strconv.Itoa(i)] = encoded
	}
	return out
}

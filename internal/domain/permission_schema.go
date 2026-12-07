package domain

import (
	"encoding/json"
	"fmt"
)

// PermissionOptionKind classifies the verified semantic effect of a permission decision.
type PermissionOptionKind string

const (
	PermissionOptionKindAllowOnce    PermissionOptionKind = "allow_once"
	PermissionOptionKindDenyOnce     PermissionOptionKind = "deny_once"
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

// PermissionMetadata is descriptive metadata emitted at x-zavod-permission.
type PermissionMetadata struct {
	Command    string        `json:"command,omitempty"`
	Cwd        string        `json:"cwd,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	Summary    string        `json:"summary,omitempty"`
	TurnID     string        `json:"turnId,omitempty"`
	ToolCallID string        `json:"toolCallId,omitempty"`
	AnswerMode DialogAckMode `json:"answerMode,omitempty"`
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

package domain

import (
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const DialogKindMCPElicitation = "mcp_elicitation"

// ValidateMCPElicitationRequest checks that an elicitation can be presented with
// the form and URL controls supported by this client.
func ValidateMCPElicitationRequest(payload map[string]any) error {
	if name, ok := payload["serverName"].(string); !ok || strings.TrimSpace(name) == "" {
		return mcpInputError("missing MCP server name")
	}
	if _, ok := payload["message"].(string); !ok {
		return mcpInputError("missing MCP elicitation message")
	}
	switch payload["mode"] {
	case "url":
		raw, _ := payload["url"].(string)
		id, _ := payload["elicitationId"].(string)
		link, err := url.Parse(raw)
		if id == "" || err != nil || link.Hostname() == "" || link.User != nil ||
			(link.Scheme != "https" && link.Scheme != "http") {
			return mcpInputError("unsupported MCP elicitation URL")
		}
	case nil, "form":
		_, _, err := mcpFormSchema(payload)
		return err
	default:
		return mcpInputError("unsupported MCP elicitation mode")
	}
	return nil
}

// ValidateMCPElicitationAnswer is shared by the durable dialog store and the
// Codex adapter, which can also be called directly.
func ValidateMCPElicitationAnswer(payload, answer map[string]any) error {
	action, _ := answer["action"].(string)
	if action != "accept" && action != "decline" && action != "cancel" {
		return mcpInputError("action must be accept, decline, or cancel")
	}
	if action != "accept" || payload["mode"] == "url" {
		if len(answer) != 1 {
			return mcpInputError("this action must only contain action")
		}
		if action == "accept" {
			return ValidateMCPElicitationRequest(payload)
		}
		return nil
	}

	content, ok := answer["content"].(map[string]any)
	if !ok || len(answer) != 2 {
		return mcpInputError("accepting an MCP form requires a content object")
	}
	if payload["mode"] != nil && payload["mode"] != "form" {
		return mcpInputError("unsupported MCP elicitation mode")
	}
	properties, required, err := mcpFormSchema(payload)
	if err != nil {
		return err
	}
	for _, name := range required {
		if _, ok := content[name]; !ok {
			return mcpInputError("missing required field %q", name)
		}
	}
	for name, value := range content {
		field, ok := properties[name].(map[string]any)
		if !ok {
			return mcpInputError("unexpected field %q", name)
		}
		if !mcpFieldAccepts(field, value) {
			return mcpInputError("invalid value for field %q", name)
		}
	}
	return nil
}

func mcpFormSchema(payload map[string]any) (map[string]any, []string, error) {
	schema, _ := payload["requestedSchema"].(map[string]any)
	properties, ok := schema["properties"].(map[string]any)
	if !ok || schema["type"] != "object" || !mcpOnlyKeys(schema, "type", "properties", "required", "$schema") ||
		!mcpOptionalStrings(schema, "$schema") {
		return nil, nil, mcpInputError("unsupported MCP form schema")
	}
	var required []string
	if raw := schema["required"]; raw != nil {
		var ok bool
		required, ok = mcpStringList(raw)
		if !ok {
			return nil, nil, mcpInputError("invalid MCP required fields")
		}
		for _, name := range required {
			if _, exists := properties[name]; !exists {
				return nil, nil, mcpInputError("missing schema for required field %q", name)
			}
		}
	}
	for name, raw := range properties {
		field, _ := raw.(map[string]any)
		if !mcpFieldSupported(field) {
			return nil, nil, mcpInputError("unsupported schema for MCP field %q", name)
		}
	}
	return properties, required, nil
}

func mcpFieldSupported(field map[string]any) bool {
	keys := []string{"type", "title", "description", "default"}
	var formatSupported bool
	switch field["type"] {
	case "string":
		keys = append(keys, "minLength", "maxLength", "format")
		formatSupported = mcpBounds(field, "minLength", "maxLength", true)
		if field["format"] != nil {
			formatSupported = formatSupported && slices.Contains([]any{"email", "uri", "date", "date-time"}, field["format"])
		}
		if field["enum"] != nil || field["oneOf"] != nil {
			keys = []string{"type", "title", "description", "default", "enum", "enumNames", "oneOf"}
			options, ok := mcpOptions(field, "oneOf")
			formatSupported = ok
			if names := field["enumNames"]; names != nil {
				labels, ok := mcpStringList(names)
				formatSupported = formatSupported && field["enum"] != nil && ok && len(labels) == len(options)
			}
		}
	case "number", "integer":
		keys = append(keys, "minimum", "maximum")
		formatSupported = mcpBounds(field, "minimum", "maximum", false)
	case "boolean":
		formatSupported = true
	case "array":
		keys = append(keys, "items", "minItems", "maxItems")
		items, _ := field["items"].(map[string]any)
		var ok bool
		if mcpOnlyKeys(items, "anyOf") && items["anyOf"] != nil {
			_, ok = mcpOptions(items, "anyOf")
		} else if mcpOnlyKeys(items, "type", "enum") && items["type"] == "string" && items["enum"] != nil {
			_, ok = mcpOptions(items, "anyOf")
		}
		formatSupported = ok && mcpBounds(field, "minItems", "maxItems", true)
	}
	return formatSupported && mcpOnlyKeys(field, keys...) && mcpOptionalStrings(field, "title", "description") &&
		(field["default"] == nil || mcpFieldAccepts(field, field["default"]))
}

func mcpFieldAccepts(field map[string]any, value any) bool {
	switch field["type"] {
	case "string":
		text, ok := value.(string)
		if !ok {
			return false
		}
		if field["enum"] != nil || field["oneOf"] != nil {
			options, _ := mcpOptions(field, "oneOf")
			return slices.Contains(options, text)
		}
		return mcpWithinBounds(field, "minLength", "maxLength", float64(utf8.RuneCountInString(text))) &&
			mcpMatchesFormat(field["format"], text)
	case "number", "integer":
		number, ok := value.(float64)
		return ok && (field["type"] != "integer" || math.Trunc(number) == number) &&
			mcpWithinBounds(field, "minimum", "maximum", number)
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "array":
		values, ok := mcpStringList(value)
		if !ok || !mcpWithinBounds(field, "minItems", "maxItems", float64(len(values))) {
			return false
		}
		items, _ := field["items"].(map[string]any)
		options, _ := mcpOptions(items, "anyOf")
		for _, entry := range values {
			if !slices.Contains(options, entry) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func mcpMatchesFormat(format any, text string) bool {
	switch format {
	case "email":
		address, err := mail.ParseAddress(text)
		return err == nil && address.Address == text
	case "uri":
		link, err := url.Parse(text)
		return err == nil && link.IsAbs()
	case "date":
		_, err := time.Parse(time.DateOnly, text)
		return err == nil
	case "date-time":
		_, err := time.Parse(time.RFC3339, text)
		return err == nil
	default:
		return true
	}
}

func mcpOptions(field map[string]any, titledKey string) ([]string, bool) {
	if raw, exists := field["enum"]; exists {
		values, ok := mcpStringList(raw)
		return values, ok && len(values) > 0 && field[titledKey] == nil
	}
	list, ok := field[titledKey].([]any)
	if !ok || len(list) == 0 {
		return nil, false
	}
	values := make([]string, 0, len(list))
	for _, raw := range list {
		option, _ := raw.(map[string]any)
		value, hasValue := option["const"].(string)
		_, hasTitle := option["title"].(string)
		if !hasValue || !hasTitle || !mcpOnlyKeys(option, "const", "title") || slices.Contains(values, value) {
			return nil, false
		}
		values = append(values, value)
	}
	return values, true
}

func mcpStringList(raw any) ([]string, bool) {
	list, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	values := make([]string, 0, len(list))
	for _, value := range list {
		text, ok := value.(string)
		if !ok {
			return nil, false
		}
		values = append(values, text)
	}
	return values, true
}

func mcpBounds(field map[string]any, minKey, maxKey string, nonnegativeInteger bool) bool {
	for _, key := range []string{minKey, maxKey} {
		if raw := field[key]; raw != nil {
			bound, ok := raw.(float64)
			if !ok || (nonnegativeInteger && (bound < 0 || math.Trunc(bound) != bound)) {
				return false
			}
		}
	}
	minimum, hasMin := field[minKey].(float64)
	maximum, hasMax := field[maxKey].(float64)
	return !hasMin || !hasMax || minimum <= maximum
}

func mcpWithinBounds(field map[string]any, minKey, maxKey string, value float64) bool {
	minimum, hasMin := field[minKey].(float64)
	maximum, hasMax := field[maxKey].(float64)
	return (!hasMin || value >= minimum) && (!hasMax || value <= maximum)
}

func mcpOnlyKeys(obj map[string]any, allowed ...string) bool {
	for key := range obj {
		if !slices.Contains(allowed, key) {
			return false
		}
	}
	return true
}

func mcpOptionalStrings(obj map[string]any, keys ...string) bool {
	for _, key := range keys {
		value := obj[key]
		if _, ok := value.(string); value != nil && !ok {
			return false
		}
	}
	return true
}

func mcpInputError(format string, args ...any) error {
	return fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), ErrBadRequest)
}

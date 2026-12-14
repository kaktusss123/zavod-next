package agy

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"unicode"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func isMCPWrapper(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "call_mcp_tool")
}

// As in permission requests, null means this copy of the input was omitted.
func decodeMCPInput(raw json.RawMessage) (map[string]any, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	input, _, err := domain.DecodeJSONObjectWithNumbers(raw)
	return input, err
}

// ACP can repeat the whole invocation in rawInput and args. Never assemble
// a target from partial copies or ignore a difference in nested arguments.
func mcpToolTarget(input, args map[string]any) string {
	if input == nil {
		input = args
	} else if args != nil && !reflect.DeepEqual(input, args) {
		return ""
	}
	server, _ := input["ServerName"].(string)
	tool, _ := input["ToolName"].(string)
	for _, name := range []string{server, tool} {
		if name == "" || strings.TrimSpace(name) != name || strings.Contains(name, "/") ||
			strings.IndexFunc(name, unicode.IsControl) != -1 {
			return ""
		}
	}
	if values, ok := input["Arguments"].(map[string]any); !ok || values == nil {
		return ""
	}
	return server + "/" + tool
}

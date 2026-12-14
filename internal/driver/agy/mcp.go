package agy

import (
	"reflect"
	"strings"
	"unicode"
)

func isMCPWrapper(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "call_mcp_tool")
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

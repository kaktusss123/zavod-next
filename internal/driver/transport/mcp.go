package transport

import (
	"fmt"
	"os"
	"path/filepath"
)

// MCPCommand is the stdio launch configuration shared by the three harnesses.
type MCPCommand struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// SessionMCP always addresses the session directory, even when the agent's cwd
// is a single attached project. Never resolve the executable on the agent's PATH.
func SessionMCP(sessionDir string) (MCPCommand, error) {
	if !filepath.IsAbs(sessionDir) {
		return MCPCommand{}, fmt.Errorf("session MCP requires an absolute session directory")
	}
	executable, err := os.Executable()
	if err != nil {
		return MCPCommand{}, fmt.Errorf("resolve session MCP executable: %w", err)
	}
	return MCPCommand{Command: executable, Args: []string{"mcp", "--session-dir", sessionDir}}, nil
}

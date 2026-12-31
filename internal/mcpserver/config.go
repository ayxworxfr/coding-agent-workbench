package mcpserver

import (
	"encoding/json"
	"fmt"
)

// ClaudeMCPConfig returns the JSON passed to Claude Code's --mcp-config flag.
// The token lives only in the child environment.
func ClaudeMCPConfig(executable, addr, token string) (string, error) {
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"workbench": map[string]any{
				"command": executable,
				"args":    []string{"mcp-serve", "--addr", addr},
				"env":     map[string]string{"WORKBENCH_MCP_TOKEN": token},
			},
		},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("encode Claude MCP config: %w", err)
	}
	return string(raw), nil
}

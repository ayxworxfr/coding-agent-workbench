package mcpserver

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ControlAddr converts a configured listen address into a loopback address
// suitable for local MCP subprocesses. Wildcard binds are rewritten to
// 127.0.0.1 so the child never dials 0.0.0.0/[::].
func ControlAddr(listen string) string {
	addr := strings.TrimSpace(listen)
	if addr == "" {
		return "127.0.0.1:8090"
	}
	if strings.HasPrefix(addr, "0.0.0.0:") {
		return "127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
	}
	if strings.HasPrefix(addr, "[::]:") {
		return "127.0.0.1:" + strings.TrimPrefix(addr, "[::]:")
	}
	return addr
}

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

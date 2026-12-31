package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClaudeMCPConfig(t *testing.T) {
	raw, err := ClaudeMCPConfig("/usr/local/bin/workbench", "127.0.0.1:8090", "tok", "42")
	if err != nil {
		t.Fatalf("ClaudeMCPConfig: %v", err)
	}
	var parsed struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("invalid JSON %q: %v", raw, err)
	}
	srv, ok := parsed.MCPServers["workbench"]
	if !ok {
		t.Fatalf("workbench server missing: %s", raw)
	}
	if srv.Command != "/usr/local/bin/workbench" {
		t.Fatalf("command = %q", srv.Command)
	}
	if len(srv.Args) != 3 || srv.Args[0] != "mcp-serve" || srv.Args[1] != "--addr" || srv.Args[2] != "127.0.0.1:8090" {
		t.Fatalf("args = %v", srv.Args)
	}
	if srv.Env["WORKBENCH_MCP_TOKEN"] != "tok" || srv.Env["WORKBENCH_TASK_ID"] != "42" {
		t.Fatalf("env = %v", srv.Env)
	}
	if strings.Contains(strings.ReplaceAll(raw, `"WORKBENCH_MCP_TOKEN":"tok"`, ""), "tok") {
		t.Fatalf("token leaked outside env: %s", raw)
	}
}

func TestControlAddr(t *testing.T) {
	cases := map[string]string{
		"":               "127.0.0.1:8090",
		"127.0.0.1:8090": "127.0.0.1:8090",
		"0.0.0.0:8090":   "127.0.0.1:8090",
		"[::]:8090":      "127.0.0.1:8090",
	}
	for in, want := range cases {
		if got := ControlAddr(in); got != want {
			t.Fatalf("ControlAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

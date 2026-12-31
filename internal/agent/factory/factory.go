// Package factory builds the execution kernel selected by configuration, so
// cmd/workbench does not need to know every adapter's constructor.
package factory

import (
	"fmt"
	"log/slog"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/agent/claudecode"
	"github.com/ayxworxfr/coding-agent-workbench/internal/agent/opencode"
	"github.com/ayxworxfr/coding-agent-workbench/internal/config"
	"github.com/ayxworxfr/coding-agent-workbench/internal/mcpserver"
)

// New constructs the configured kernel. An empty backend defaults to Claude
// Code, matching config.Load.
func New(cfg config.Agent, log *slog.Logger) (agent.Agent, error) {
	if log == nil {
		log = slog.Default()
	}
	switch cfg.Backend {
	case config.BackendOpenCode:
		return opencode.New(opencode.Config{
			BaseURL:        cfg.OpenCode.BaseURL,
			Username:       cfg.OpenCode.Username,
			Password:       cfg.OpenCode.Password,
			Provider:       cfg.OpenCode.Provider,
			Model:          cfg.OpenCode.Model,
			AuthProvider:   cfg.OpenCode.AuthProvider,
			APIKey:         cfg.OpenCode.APIKey,
			RequestTimeout: cfg.OpenCode.RequestTimeout,
			Logger:         log,
		}), nil
	case "", config.BackendClaudeCode:
		var pricing map[string]claudecode.ModelPricing
		if len(cfg.ClaudeCode.ModelPricing) > 0 {
			pricing = make(map[string]claudecode.ModelPricing, len(cfg.ClaudeCode.ModelPricing))
			for model, p := range cfg.ClaudeCode.ModelPricing {
				pricing[model] = claudecode.ModelPricing{
					Input:      p.Input,
					Output:     p.Output,
					CacheRead:  p.CacheRead,
					CacheWrite: p.CacheWrite,
				}
			}
		}
		var mcpConfig func(taskID string) (string, error)
		if m := cfg.ClaudeCode.MCP; m != nil && m.Executable != "" {
			exe, addr, token := m.Executable, m.Addr, m.Token
			mcpConfig = func(taskID string) (string, error) {
				return mcpserver.ClaudeMCPConfig(exe, addr, token, taskID)
			}
		}
		return claudecode.New(claudecode.Config{
			Binary:          cfg.ClaudeCode.Binary,
			Model:           cfg.ClaudeCode.Model,
			PermissionMode:  cfg.ClaudeCode.PermissionMode,
			AllowedTools:    cfg.ClaudeCode.AllowedTools,
			DisallowedTools: cfg.ClaudeCode.DisallowedTools,
			ModelPricing:    pricing,
			MCPConfig:       mcpConfig,
			Logger:          log,
		}), nil
	default:
		return nil, fmt.Errorf("unsupported WORKBENCH_AGENT %q", cfg.Backend)
	}
}

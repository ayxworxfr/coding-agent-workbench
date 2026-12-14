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
		return claudecode.New(claudecode.Config{
			Binary:          cfg.ClaudeCode.Binary,
			Model:           cfg.ClaudeCode.Model,
			PermissionMode:  cfg.ClaudeCode.PermissionMode,
			AllowedTools:    cfg.ClaudeCode.AllowedTools,
			DisallowedTools: cfg.ClaudeCode.DisallowedTools,
			Logger:          log,
		}), nil
	default:
		return nil, fmt.Errorf("unsupported WORKBENCH_AGENT %q", cfg.Backend)
	}
}

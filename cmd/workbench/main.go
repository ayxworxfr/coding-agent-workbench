package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent/factory"
	"github.com/ayxworxfr/coding-agent-workbench/internal/channel/feishu"
	"github.com/ayxworxfr/coding-agent-workbench/internal/channel/telegram"
	"github.com/ayxworxfr/coding-agent-workbench/internal/config"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/httpapi"
	"github.com/ayxworxfr/coding-agent-workbench/internal/logging"
	"github.com/ayxworxfr/coding-agent-workbench/internal/mcpserver"
	"github.com/ayxworxfr/coding-agent-workbench/internal/scheduler"
	"github.com/ayxworxfr/coding-agent-workbench/internal/service"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	var err error
	if isMCPCommand(os.Args) {
		err = runMCPServe(os.Args[2:])
	} else {
		err = run()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "workbench:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := logging.Setup(cfg.Workbench.LogLevel, cfg.Workbench.LogFormat)
	if cfg.Workbench.MCPToken == "" {
		token, err := config.GenerateToken()
		if err != nil {
			return err
		}
		cfg.Workbench.MCPToken = token
		log.Warn("WORKBENCH_MCP_TOKEN is unset; generated an ephemeral token for this process")
	}
	log.Info("workbench starting", "version", version, "commit", commit, "built", date, "agent", cfg.Agent.Backend)
	if cfg.Agent.Backend == config.BackendClaudeCode && cfg.Agent.ClaudeCode.PermissionMode == "bypassPermissions" {
		log.Warn("Claude Code runs with bypassPermissions; every tool call is auto-approved")
	}

	st, err := store.Open(cfg.Workbench.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	mcpConfig, err := mcpserver.ClaudeMCPConfig(exe, mcpserver.ControlAddr(cfg.Workbench.Listen), cfg.Workbench.MCPToken)
	if err != nil {
		return err
	}
	cfg.Agent.ClaudeCode.MCPConfig = mcpConfig

	ag, err := factory.New(cfg.Agent, log)
	if err != nil {
		return err
	}

	var channels []domain.Channel
	if cfg.Feishu.Enabled() {
		ch, err := feishu.New(cfg.Feishu.AppID, cfg.Feishu.AppSecret, cfg.Feishu.RequireMention, log)
		if err != nil {
			return err
		}
		channels = append(channels, ch)
	}
	if cfg.Telegram.Enabled() {
		ch, err := telegram.New(cfg.Telegram.BotToken, log)
		if err != nil {
			return err
		}
		channels = append(channels, ch)
	}

	svc := service.New(cfg, log, st, ag, channels...)
	var sched *scheduler.Scheduler
	if cfg.Workbench.Schedules != "" {
		tasks, err := scheduler.LoadFile(cfg.Workbench.Schedules)
		if err != nil {
			return err
		}
		sched, err = scheduler.New(tasks, st, cfg.Workbench.Workdir, log, func(ctx context.Context, action scheduler.Action) error {
			err := svc.RunScheduledPrompt(ctx, action.Platform, action.UserID, action.ChatID, action.ThreadID, action.Prompt)
			if errors.Is(err, service.ErrSessionBusy) {
				return scheduler.ErrSessionBusy
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.Workbench.RetentionDays > 0 {
		pruneOldData(ctx, st, log, cfg.Workbench.RetentionDays)
		go retentionLoop(ctx, st, log, cfg.Workbench.RetentionDays)
	}

	if err := svc.Start(ctx); err != nil {
		return err
	}
	if sched != nil {
		sched.Start(ctx)
	}
	api := httpapi.New(cfg.Workbench.Listen, log, st, ag, svc, cfg.Workbench.MCPToken)
	apiErr := make(chan error, 1)
	go func() { apiErr <- api.Run(ctx) }()

	log.Info("workbench ready", "listen", cfg.Workbench.Listen, "workdir", cfg.Workbench.Workdir, "db", cfg.Workbench.DBPath)

	select {
	case <-ctx.Done():
		log.Info("shutdown requested")
	case err := <-apiErr:
		if err != nil {
			log.Error("http api stopped", "error", err)
			svc.Close()
			return err
		}
	}

	svc.Close()
	done := make(chan struct{})
	go func() {
		svc.Wait()
		if sched != nil {
			sched.Wait()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		log.Warn("shutdown timed out")
	}
	return nil
}

func pruneOldData(ctx context.Context, st *store.Store, log *slog.Logger, days int) {
	pruneCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := st.Prune(pruneCtx, time.Now().AddDate(0, 0, -days)); err != nil {
		log.Warn("prune old data failed", "error", err)
	}
}

func retentionLoop(ctx context.Context, st *store.Store, log *slog.Logger, days int) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pruneOldData(ctx, st, log, days)
		}
	}
}

package main

import (
	"context"
	"fmt"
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
	"github.com/ayxworxfr/coding-agent-workbench/internal/service"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if err := run(); err != nil {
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
	log.Info("workbench starting", "version", version, "commit", commit, "built", date, "agent", cfg.Agent.Backend)
	if cfg.Agent.Backend == config.BackendClaudeCode && cfg.Agent.ClaudeCode.PermissionMode == "bypassPermissions" {
		log.Warn("Claude Code runs with bypassPermissions; every tool call is auto-approved")
	}

	st, err := store.Open(cfg.Workbench.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := svc.Start(ctx); err != nil {
		return err
	}
	api := httpapi.New(cfg.Workbench.Listen, log, st, ag)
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
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		log.Warn("shutdown timed out")
	}
	return nil
}

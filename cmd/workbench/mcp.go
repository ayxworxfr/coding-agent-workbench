package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/ayxworxfr/coding-agent-workbench/internal/mcpserver"
)

func defaultMCPAddr() string {
	addr := strings.TrimSpace(os.Getenv("WORKBENCH_LISTEN"))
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

func isMCPCommand(args []string) bool {
	return len(args) > 1 && args[1] == "mcp-serve"
}

func runMCPServe(args []string) error {
	fs := flag.NewFlagSet("mcp-serve", flag.ContinueOnError)
	addr := fs.String("addr", defaultMCPAddr(), "control plane host:port")
	token := fs.String("token", os.Getenv("WORKBENCH_MCP_TOKEN"), "control plane bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tokenValue := strings.TrimSpace(*token)
	if tokenValue == "" {
		return errors.New("mcp-serve: token is required (--token or WORKBENCH_MCP_TOKEN)")
	}
	baseURL := strings.TrimSpace(*addr)
	if baseURL == "" {
		baseURL = "127.0.0.1:8090"
	}
	if !strings.Contains(baseURL, "://") {
		baseURL = "http://" + baseURL
	}
	// stdout is the MCP protocol stream; logs must never be written there.
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := mcpserver.NewHTTPClient(baseURL, tokenValue, nil)
	if err := mcpserver.Run(ctx, os.Stdin, os.Stdout, api, log); err != nil {
		return fmt.Errorf("mcp-serve: %w", err)
	}
	return nil
}

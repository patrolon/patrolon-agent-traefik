// Command agent reads a Traefik instance for Patrolon Core.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/patrolon/patrolon-agent-traefik/src/internal/agent"
	"github.com/patrolon/patrolon-agent-traefik/src/internal/config"
)

// version is set at build time.
var version = "0.0.1"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "agent:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	if len(args) != 0 {
		return errors.New("usage: agent (settings are read from the environment)")
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	var handler slog.Handler = slog.NewJSONHandler(out, opts)
	if cfg.LogFormat == "text" {
		handler = slog.NewTextHandler(out, opts)
	}
	log := slog.New(handler)

	log.Info("agent started", "version", version)
	if err := agent.Run(ctx, cfg, version, log); err != nil {
		return err
	}
	log.Info("agent stopped")
	return nil
}

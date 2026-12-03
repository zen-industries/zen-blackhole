package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"zen-blackhole/internal/config"
	"zen-blackhole/internal/load"
	"zen-blackhole/internal/resource"
)

var version = "dev"

func main() { os.Exit(run()) }

func run() int {
	c, err := config.Parse(os.Args[1:], os.Getenv, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration error:", err)
		return 2
	}
	if c.Version {
		fmt.Println("zen-blackhole", version)
		return 0
	}
	var handler slog.Handler = slog.NewTextHandler(os.Stdout, nil)
	if c.LogFormat == "json" {
		handler = slog.NewJSONHandler(os.Stdout, nil)
	}
	logger := slog.New(handler)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	limits, err := resource.Detect()
	if err == nil {
		err = load.Run(ctx, c, limits, logger)
	}
	if err != nil {
		logger.Error("exited", "reason", "failure", "error", err)
		return 1
	}
	reason := "duration_completed"
	if ctx.Err() != nil {
		reason = "signal"
	}
	logger.Info("exited", "reason", reason)
	return 0
}

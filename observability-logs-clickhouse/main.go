// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

// The adapter serves the OpenChoreo logs adapter API from ClickHouse and evaluates log alert rules.
// Run as "main setup", it creates the database and tables instead, and exits.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	app "github.com/openchoreo/community-modules/observability-logs-clickhouse/internal"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/alerting"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/clickhouse"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/observer"
)

const (
	readyTimeout    = 2 * time.Minute
	setupTimeout    = 5 * time.Minute
	shutdownTimeout = 10 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	run := serve
	if len(os.Args) > 1 {
		if os.Args[1] != "setup" {
			fmt.Fprintf(os.Stderr, "unknown command %q; run without arguments, or with setup\n", os.Args[1])
			os.Exit(2)
		}
		run = setup
	}
	if err := run(ctx); err != nil {
		newLogger(slog.LevelInfo).Error("Exiting", slog.Any("error", err))
		os.Exit(1)
	}
}

func setup(ctx context.Context) error {
	cfg, err := app.LoadSetupConfig()
	if err != nil {
		return err
	}
	logger := newLogger(cfg.LogLevel)
	ctx, cancel := context.WithTimeout(ctx, setupTimeout)
	defer cancel()

	client, err := connect(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.Setup(ctx, cfg.RetentionDays); err != nil {
		return err
	}
	logger.Info("ClickHouse is set up",
		slog.String("database", cfg.ClickHouse.Database), slog.Int("retentionDays", cfg.RetentionDays))
	return nil
}

func serve(ctx context.Context) error {
	cfg, err := app.LoadConfig()
	if err != nil {
		return err
	}
	logger := newLogger(cfg.LogLevel)

	client, err := connect(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer client.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var background sync.WaitGroup
	background.Go(func() {
		alerting.NewEvaluator(client, observer.NewClient(cfg.ObserverURL), logger).Run(ctx)
	})

	server := app.NewServer(cfg.ServerPort, app.NewLogsHandler(client, logger), logger)
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.Start() }()

	select {
	case err = <-serverErr:
	case <-ctx.Done():
		logger.Info("Shutting down")
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), shutdownTimeout)
		err = server.Shutdown(shutdownCtx)
		cancelShutdown()
	}
	cancel()
	background.Wait()
	return err
}

func connect(ctx context.Context, cfg *app.Config, logger *slog.Logger) (*clickhouse.Client, error) {
	client, err := clickhouse.NewClient(cfg.ClickHouse, logger)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	if err := client.WaitUntilReady(ctx); err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}

func newLogger(level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
}

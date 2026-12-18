// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strconv"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/clickhouse"
)

// Config holds the settings of the adapter and of the setup command.
type Config struct {
	ServerPort    string
	ClickHouse    clickhouse.Options
	RetentionDays int
	ObserverURL   string
	LogLevel      slog.Level
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// LoadConfig reads the settings of the adapter from environment variables.
func LoadConfig() (*Config, error) {
	cfg, err := loadCommon()
	if err != nil {
		return nil, err
	}

	cfg.ServerPort = getEnv("SERVER_PORT", "9098")
	if _, err := strconv.ParseUint(cfg.ServerPort, 10, 16); err != nil {
		return nil, fmt.Errorf("SERVER_PORT must be a port number, got: %q", cfg.ServerPort)
	}

	cfg.ObserverURL = os.Getenv("OBSERVER_URL")
	if u, err := url.Parse(cfg.ObserverURL); err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("OBSERVER_URL must be a URL with a scheme and host, got: %q", cfg.ObserverURL)
	}
	return cfg, nil
}

// LoadSetupConfig reads the settings of the setup command from environment variables.
func LoadSetupConfig() (*Config, error) {
	cfg, err := loadCommon()
	if err != nil {
		return nil, err
	}
	days := getEnv("LOGS_RETENTION_DAYS", "30")
	cfg.RetentionDays, err = strconv.Atoi(days)
	if err != nil || cfg.RetentionDays < 1 || cfg.RetentionDays > clickhouse.MaxRetentionDays {
		return nil, fmt.Errorf("LOGS_RETENTION_DAYS must be a whole number from 1 to %d, got: %q", clickhouse.MaxRetentionDays, days)
	}
	return cfg, nil
}

func loadCommon() (*Config, error) {
	cfg := &Config{ClickHouse: clickhouse.Options{
		Endpoint:        os.Getenv("CLICKHOUSE_ENDPOINT"),
		Username:        os.Getenv("CLICKHOUSE_USERNAME"),
		Password:        os.Getenv("CLICKHOUSE_PASSWORD"),
		Database:        getEnv("CLICKHOUSE_DATABASE", "openchoreo"),
		LogsTable:       getEnv("CLICKHOUSE_LOGS_TABLE", "otel_logs"),
		AlertRulesTable: getEnv("CLICKHOUSE_ALERT_RULES_TABLE", "log_alert_rules"),
	}}

	if level := os.Getenv("LOG_LEVEL"); level != "" {
		if err := cfg.LogLevel.UnmarshalText([]byte(level)); err != nil {
			return nil, fmt.Errorf("LOG_LEVEL must be DEBUG, INFO, WARN or ERROR, got: %q", level)
		}
	}

	// The endpoint is not quoted in the error, because it can carry credentials.
	if u, err := url.Parse(cfg.ClickHouse.Endpoint); err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("CLICKHOUSE_ENDPOINT must be a URL with a scheme and host, such as https://<host>:8443")
	}
	if cfg.ClickHouse.Username == "" {
		return nil, fmt.Errorf("CLICKHOUSE_USERNAME is required")
	}
	for name, value := range map[string]string{
		"CLICKHOUSE_DATABASE":          cfg.ClickHouse.Database,
		"CLICKHOUSE_LOGS_TABLE":        cfg.ClickHouse.LogsTable,
		"CLICKHOUSE_ALERT_RULES_TABLE": cfg.ClickHouse.AlertRulesTable,
	} {
		if !identifierPattern.MatchString(value) {
			return nil, fmt.Errorf("%s must contain only letters, digits and '_', got: %q", name, value)
		}
	}
	return cfg, nil
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

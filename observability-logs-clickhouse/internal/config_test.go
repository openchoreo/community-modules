// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"strings"
	"testing"
)

func setEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	env := map[string]string{
		"CLICKHOUSE_ENDPOINT": "https://example.clickhouse.cloud:8443", "CLICKHOUSE_USERNAME": "openchoreo",
		"CLICKHOUSE_PASSWORD": "secret", "CLICKHOUSE_DATABASE": "", "CLICKHOUSE_LOGS_TABLE": "",
		"CLICKHOUSE_ALERT_RULES_TABLE": "", "OBSERVER_URL": "http://observer:8081", "SERVER_PORT": "",
		"LOG_LEVEL": "", "LOGS_RETENTION_DAYS": "",
	}
	for k, v := range overrides {
		env[k] = v
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	setEnv(t, nil)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerPort != "9098" || cfg.ClickHouse.Database != "openchoreo" || cfg.ClickHouse.LogsTable != "otel_logs" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	setup, err := LoadSetupConfig()
	if err != nil || setup.RetentionDays != 30 {
		t.Errorf("setup config: %+v, error %v", setup, err)
	}
}

func TestLoadConfigRejects(t *testing.T) {
	for name, value := range map[string]string{
		"CLICKHOUSE_ENDPOINT": "example.clickhouse.cloud", "CLICKHOUSE_USERNAME": "", "CLICKHOUSE_DATABASE": "a`b",
		"OBSERVER_URL": "observer", "SERVER_PORT": "http", "LOG_LEVEL": "loud",
	} {
		t.Run(name, func(t *testing.T) {
			setEnv(t, map[string]string{name: value})
			if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("error = %v, want one naming %s", err, name)
			}
		})
	}
	for _, days := range []string{"0", "soon", "3651"} {
		setEnv(t, map[string]string{"LOGS_RETENTION_DAYS": days})
		if _, err := LoadSetupConfig(); err == nil {
			t.Errorf("retention %q was accepted", days)
		}
	}
}

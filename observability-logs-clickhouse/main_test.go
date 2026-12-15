// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestCommandsRejectTheirConfiguration(t *testing.T) {
	t.Setenv("CLICKHOUSE_ENDPOINT", "")
	for name, run := range map[string]func(context.Context) error{"serve": serve, "setup": setup} {
		if err := run(t.Context()); err == nil || !strings.Contains(err.Error(), "CLICKHOUSE_ENDPOINT") {
			t.Errorf("%s: error = %v, want it to name the setting", name, err)
		}
	}
}

func TestCommandsFailWithoutClickHouse(t *testing.T) {
	// A port that was just released, so nothing answers on it.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()

	t.Setenv("CLICKHOUSE_ENDPOINT", "http://"+address)
	t.Setenv("CLICKHOUSE_USERNAME", "openchoreo")
	t.Setenv("CLICKHOUSE_PASSWORD", "s3cret")
	t.Setenv("OBSERVER_URL", "http://observer:8081")
	for name, run := range map[string]func(context.Context) error{"serve": serve, "setup": setup} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			err := run(ctx)
			if err == nil || !strings.Contains(err.Error(), "did not become reachable") {
				t.Fatalf("error = %v, want that ClickHouse is not reachable", err)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("the error reveals the password: %v", err)
			}
			if errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want the reason ClickHouse is not reachable", err)
			}
		})
	}
}

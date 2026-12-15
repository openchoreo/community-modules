// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

// Package clickhouse stores and queries OpenChoreo logs and log alert rules in ClickHouse.
package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Options locates the ClickHouse service and the tables in it.
type Options struct {
	// Endpoint is a URL such as https://<host>:8443 or clickhouse://<host>:9440?secure=true.
	Endpoint        string
	Username        string
	Password        string
	Database        string
	LogsTable       string
	AlertRulesTable string
}

// Client queries ClickHouse.
type Client struct {
	conn            driver.Conn
	database        string
	logsTable       string
	alertRulesTable string
	logger          *slog.Logger

	// ruleWrites is held from reading an alert rule until its new version is written. ClickHouse has
	// no transactions for this, and there is only one adapter.
	ruleWrites sync.Mutex
	// lastVersion is the latest rule version given to a write, whether or not the write succeeded.
	lastVersion time.Time
}

// NewClient returns a client. It does not connect until the first query.
func NewClient(o Options, logger *slog.Logger) (*Client, error) {
	opts, err := parseEndpoint(o.Endpoint)
	if err != nil {
		return nil, err
	}
	// The database is named in every query instead: setup connects before it exists.
	opts.Auth = ch.Auth{Username: o.Username, Password: o.Password}
	opts.DialTimeout = 10 * time.Second
	opts.TransportFunc = func(t *http.Transport) (http.RoundTripper, error) {
		return replayableTransport{t}, nil
	}

	conn, err := ch.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("failed to open the ClickHouse connection: %w", err)
	}
	return &Client{
		conn:            conn,
		database:        o.Database,
		logsTable:       o.LogsTable,
		alertRulesTable: o.AlertRulesTable,
		logger:          logger,
	}, nil
}

// replayableTransport lets net/http send a request again when the server closes a kept-alive
// connection instead of answering, which ClickHouse Cloud does now and then. net/http only does so
// for a POST that is marked as idempotent, as every statement of this package is.
type replayableTransport struct {
	base http.RoundTripper
}

func (t replayableTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	// The key without a value marks the request for net/http, and is not sent.
	req.Header["Idempotency-Key"] = nil
	return t.base.RoundTrip(req)
}

// parseEndpoint reads the address, the protocol and the parameters from the URL of the service. Its
// errors do not quote the endpoint, which may carry credentials.
func parseEndpoint(endpoint string) (*ch.Options, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, errors.New("the ClickHouse endpoint is not a valid URL")
	}
	// The driver rejects an https URL without this parameter, although the scheme implies it.
	if query := u.Query(); u.Scheme == "https" && !query.Has("secure") {
		query.Set("secure", "true")
		u.RawQuery = query.Encode()
	}
	opts, err := ch.ParseDSN(u.String())
	if err != nil {
		return nil, errors.New("the ClickHouse endpoint is not a valid URL, or has parameters that are not valid")
	}
	return opts, nil
}

// Close releases the connections.
func (c *Client) Close() error { return c.conn.Close() }

// Ping checks that ClickHouse answers.
func (c *Client) Ping(ctx context.Context) error { return c.conn.Ping(ctx) }

// WaitUntilReady pings until ClickHouse answers or ctx ends. An idle ClickHouse Cloud service takes
// a while to wake up, so one failed attempt does not mean it is unreachable.
func (c *Client) WaitUntilReady(ctx context.Context) error {
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := c.Ping(attemptCtx)
		cancel()
		if err == nil {
			return nil
		}
		c.logger.Warn("ClickHouse is not reachable yet", slog.Any("error", err))
		select {
		case <-ctx.Done():
			return fmt.Errorf("ClickHouse did not become reachable: %w", err)
		case <-time.After(3 * time.Second):
		}
	}
}

func (c *Client) logsTableRef() string {
	return quoteIdentifier(c.database) + "." + quoteIdentifier(c.logsTable)
}

func (c *Client) alertRulesTableRef() string {
	return quoteIdentifier(c.database) + "." + quoteIdentifier(c.alertRulesTable)
}

func quoteIdentifier(identifier string) string {
	return "`" + strings.NewReplacer(`\`, `\\`, "`", "\\`").Replace(identifier) + "`"
}

func named(name string, value any) any { return ch.Named(name, value) }

// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	ch "github.com/ClickHouse/clickhouse-go/v2"
)

func TestParseEndpoint(t *testing.T) {
	tests := []struct {
		endpoint string
		addr     string
		protocol ch.Protocol
		tls      bool
	}{
		{"http://clickhouse:8123", "clickhouse:8123", ch.HTTP, false},
		{"https://example.clickhouse.cloud:8443", "example.clickhouse.cloud:8443", ch.HTTP, true},
		{"https://example.clickhouse.cloud:8443/", "example.clickhouse.cloud:8443", ch.HTTP, true},
		{"https://example.clickhouse.cloud:8443?secure=true", "example.clickhouse.cloud:8443", ch.HTTP, true},
		{"https://clickhouse:8443?skip_verify=true", "clickhouse:8443", ch.HTTP, true},
		{"clickhouse://clickhouse:9000", "clickhouse:9000", ch.Native, false},
		{"clickhouse://example.clickhouse.cloud:9440?secure=true", "example.clickhouse.cloud:9440", ch.Native, true},
	}
	for _, tt := range tests {
		t.Run(tt.endpoint, func(t *testing.T) {
			opts, err := parseEndpoint(tt.endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if len(opts.Addr) != 1 || opts.Addr[0] != tt.addr {
				t.Errorf("addr = %v, want %s", opts.Addr, tt.addr)
			}
			if opts.Protocol != tt.protocol {
				t.Errorf("protocol = %v, want %v", opts.Protocol, tt.protocol)
			}
			if (opts.TLS != nil) != tt.tls {
				t.Errorf("TLS = %v, want %v", opts.TLS != nil, tt.tls)
			}
		})
	}
}

func TestParseEndpointErrorsDoNotQuoteTheEndpoint(t *testing.T) {
	for _, endpoint := range []string{
		"https://user:s3cret@clickhouse:port",
		"https://user:s3cret@clickhouse:8443?secure=false",
	} {
		_, err := parseEndpoint(endpoint)
		if err == nil {
			t.Fatalf("parseEndpoint(%q) succeeded", endpoint)
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("the error quotes the endpoint: %v", err)
		}
	}
}

func TestReplayableTransport(t *testing.T) {
	// The server answers the first request of a connection, and hangs up on the second.
	var mu sync.Mutex
	requests := map[string]int{}
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if _, sent := r.Header["Idempotency-Key"]; sent {
			t.Error("the Idempotency-Key header was sent")
		}
		mu.Lock()
		requests[r.RemoteAddr]++
		hangUp := requests[r.RemoteAddr] == 2
		bodies = append(bodies, string(body))
		mu.Unlock()
		if hangUp {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		}
	}))
	defer server.Close()

	post := func(client *http.Client, body string) error {
		resp, err := client.Post(server.URL, "text/plain", strings.NewReader(body))
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}

	plain := &http.Client{Transport: &http.Transport{}}
	if err := post(plain, "first"); err != nil {
		t.Fatal(err)
	}
	if err := post(plain, "second"); err == nil {
		t.Fatal("the server did not hang up, so this test proves nothing")
	}

	mu.Lock()
	bodies = nil
	mu.Unlock()
	replayable := &http.Client{Transport: replayableTransport{&http.Transport{}}}
	for _, body := range []string{"first", "second"} {
		if err := post(replayable, body); err != nil {
			t.Fatalf("request %q: %v", body, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(bodies, ","); got != "first,second,second" {
		t.Errorf("the server received %s, want the second request twice", got)
	}
}

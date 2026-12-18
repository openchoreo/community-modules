// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openchoreo/community-modules/observability-logs-opensearch/internal/api/gen"
	osearch "github.com/openchoreo/community-modules/observability-logs-opensearch/internal/opensearch"
)

const emptySearchResponse = `{"took":1,"timed_out":false,"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`

// tooComplexSearchResponse is OpenSearch's 400 for a regexp it can't determinize.
const tooComplexSearchResponse = `{"error":{"root_cause":[{"type":"query_shard_exception",` +
	`"reason":"failed to create query: too complex to determinize"}],"type":"search_phase_execution_exception",` +
	`"reason":"all shards failed","caused_by":{"type":"query_shard_exception","reason":"failed to create query: too complex to determinize",` +
	`"caused_by":{"type":"too_complex_to_determinize_exception","reason":"too complex to determinize"}}},"status":400}`

// resultWindowSearchResponse is OpenSearch's 400 for a size over index.max_result_window.
const resultWindowSearchResponse = `{"error":{"root_cause":[{"type":"illegal_argument_exception",` +
	`"reason":"Result window is too large"}],"type":"search_phase_execution_exception","reason":"all shards failed",` +
	`"caused_by":{"type":"illegal_argument_exception","reason":"Result window is too large"}},"status":400}`

// newRegexSearchServer answers searches with status and body and records the last search body.
func newRegexSearchServer(t *testing.T, status int, body string, gotQuery *string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotQuery != nil {
			b, _ := io.ReadAll(r.Body)
			*gotQuery = string(b)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func regexLogsRequest(t *testing.T, workflow bool, pattern string) gen.QueryLogsRequestObject {
	t.Helper()
	scope := gen.LogsQueryRequest_SearchScope{}
	var err error
	if workflow {
		run := "build-1"
		err = scope.FromWorkflowSearchScope(gen.WorkflowSearchScope{Namespace: "acme", WorkflowRunName: &run})
	} else {
		err = scope.FromComponentSearchScope(gen.ComponentSearchScope{Namespace: "acme"})
	}
	if err != nil {
		t.Fatalf("failed to build search scope: %v", err)
	}
	return gen.QueryLogsRequestObject{Body: &gen.LogsQueryRequest{
		StartTime:   time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC),
		EndTime:     time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC),
		SearchScope: scope,
		RegexPhrase: &pattern,
	}}
}

func TestQueryLogs_RegexPhrase(t *testing.T) {
	for name, workflow := range map[string]bool{"component": false, "workflow": true} {
		t.Run(name+" scope applies the pattern and confirms it", func(t *testing.T) {
			var gotQuery string
			server := newRegexSearchServer(t, http.StatusOK, emptySearchResponse, &gotQuery)
			handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("logs-"), nil, nil, nil, testLogger())

			resp, err := handler.QueryLogs(context.Background(), regexLogsRequest(t, workflow, "time(d)?out"))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			ok, isOK := resp.(gen.QueryLogs200JSONResponse)
			if !isOK {
				t.Fatalf("expected 200 response, got %T", resp)
			}
			if ok.Headers.OpenChoreoRegexPhraseApplied != "true" {
				t.Errorf("expected the regexPhrase confirmation header, got %q", ok.Headers.OpenChoreoRegexPhraseApplied)
			}
			if !strings.Contains(gotQuery, `"regexp":{"log":{"flags":"NONE","value":".*time(d)?out.*"}}`) {
				t.Errorf("search has no regexp clause: %s", gotQuery)
			}
		})

		t.Run(name+" scope rejects an invalid pattern", func(t *testing.T) {
			handler := NewLogsHandler(nil, osearch.NewQueryBuilder("logs-"), nil, nil, nil, testLogger())

			resp, err := handler.QueryLogs(context.Background(), regexLogsRequest(t, workflow, `\bword`))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			bad, isBad := resp.(gen.QueryLogs400JSONResponse)
			if !isBad {
				t.Fatalf("expected 400 response, got %T", resp)
			}
			if bad.Message == nil || !strings.Contains(*bad.Message, "invalid regexPhrase") {
				t.Errorf("unexpected message: %v", bad.Message)
			}
			assertRegexPhraseErrorCode(t, bad.ErrorCode)
		})

		t.Run(name+" scope reports a pattern OpenSearch rejects as a bad request", func(t *testing.T) {
			server := newRegexSearchServer(t, http.StatusBadRequest, tooComplexSearchResponse, nil)
			handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("logs-"), nil, nil, nil, testLogger())

			resp, err := handler.QueryLogs(context.Background(), regexLogsRequest(t, workflow, "(a|b)*c"))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			bad, isBad := resp.(gen.QueryLogs400JSONResponse)
			if !isBad {
				t.Fatalf("expected 400 response, got %T", resp)
			}
			if bad.Message == nil || *bad.Message != "OpenSearch can't run regexPhrase: too complex to determinize" {
				t.Errorf("unexpected message: %v", bad.Message)
			}
			assertRegexPhraseErrorCode(t, bad.ErrorCode)
		})
	}
}

func TestQueryLogs_OtherBadRequestWithRegexPhraseStaysInternal(t *testing.T) {
	server := newRegexSearchServer(t, http.StatusBadRequest, resultWindowSearchResponse, nil)
	handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("logs-"), nil, nil, nil, testLogger())

	resp, err := handler.QueryLogs(context.Background(), regexLogsRequest(t, false, "timeout"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, isInternal := resp.(gen.QueryLogs500JSONResponse); !isInternal {
		t.Fatalf("expected 500 response, got %T", resp)
	}
}

func TestQueryLogs_SearchFailureWithoutRegexPhraseStaysInternal(t *testing.T) {
	server := newRegexSearchServer(t, http.StatusBadRequest, tooComplexSearchResponse, nil)
	handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("logs-"), nil, nil, nil, testLogger())
	req := regexLogsRequest(t, false, "")
	req.Body.RegexPhrase = nil

	resp, err := handler.QueryLogs(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, isInternal := resp.(gen.QueryLogs500JSONResponse); !isInternal {
		t.Fatalf("expected 500 response, got %T", resp)
	}
}

func TestQueryResourceLogs_RegexPhrase(t *testing.T) {
	var gotQuery string
	server := newRegexSearchServer(t, http.StatusOK, emptySearchResponse, &gotQuery)
	handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("logs-"), nil, nil, nil, testLogger())
	pattern := "^FATAL"
	req := gen.QueryResourceLogsRequestObject{Body: &gen.ResourceLogsQueryRequest{
		StartTime:   time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC),
		EndTime:     time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC),
		SearchScope: testResourceScope(),
		RegexPhrase: &pattern,
	}}

	resp, err := handler.QueryResourceLogs(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	ok, isOK := resp.(gen.QueryResourceLogs200JSONResponse)
	if !isOK {
		t.Fatalf("expected 200 response, got %T", resp)
	}
	if ok.Headers.OpenChoreoRegexPhraseApplied != "true" {
		t.Errorf("expected the regexPhrase confirmation header, got %q", ok.Headers.OpenChoreoRegexPhraseApplied)
	}
	if !strings.Contains(gotQuery, `"regexp":{"log":{"flags":"NONE","value":"FATAL.*"}}`) {
		t.Errorf("search has no regexp clause: %s", gotQuery)
	}

	invalid := "("
	req.Body.RegexPhrase = &invalid
	resp, err = handler.QueryResourceLogs(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	bad, isBad := resp.(gen.QueryResourceLogs400JSONResponse)
	if !isBad {
		t.Fatalf("expected 400 response, got %T", resp)
	}
	assertRegexPhraseErrorCode(t, bad.ErrorCode)
}

func TestQueryResourceLogs_OtherBadRequestsHaveNoRegexPhraseCode(t *testing.T) {
	handler := NewLogsHandler(nil, osearch.NewQueryBuilder("logs-"), nil, nil, nil, testLogger())
	pattern := "^FATAL"
	req := gen.QueryResourceLogsRequestObject{Body: &gen.ResourceLogsQueryRequest{
		StartTime:   time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC),
		EndTime:     time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC),
		SearchScope: testResourceScope(),
		RegexPhrase: &pattern,
	}}

	resp, err := handler.QueryResourceLogs(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	bad, isBad := resp.(gen.QueryResourceLogs400JSONResponse)
	if !isBad {
		t.Fatalf("expected 400 response, got %T", resp)
	}
	if bad.ErrorCode != nil {
		t.Errorf("expected no error code for a bad time range, got %q", *bad.ErrorCode)
	}
}

// assertRegexPhraseErrorCode checks for the code the Observer needs to report a 400 as a regexPhrase error.
func assertRegexPhraseErrorCode(t *testing.T, code *string) {
	t.Helper()
	if code == nil || *code != "OBS-V1-L-09" {
		t.Errorf("expected errorCode OBS-V1-L-09, got %v", code)
	}
}

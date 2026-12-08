// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openchoreo/community-modules/observability-logs-opensearch/internal/api/gen"
	osearch "github.com/openchoreo/community-modules/observability-logs-opensearch/internal/opensearch"
)

const (
	testResourceUID    = "c3d4e5f6-a7b8-4c9d-8e0f-2a3b4c5d6e7f"
	testProjectUID     = "11111111-2222-4333-8444-555555555555"
	testEnvironmentUID = "66666666-7777-4888-9999-000000000000"
)

func testResourceScope() gen.ResourceSearchScope {
	return gen.ResourceSearchScope{
		Namespace:      "default",
		ProjectUid:     testProjectUID,
		ResourceUid:    testResourceUID,
		EnvironmentUid: testEnvironmentUID,
	}
}

// capturingSearchServer answers every search with source as its only hit and stores the last
// search body in *captured.
func capturingSearchServer(t *testing.T, source map[string]interface{}, captured *map[string]interface{}) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed to read search body: %v", err)
		}
		if err := json.Unmarshal(body, captured); err != nil {
			t.Errorf("failed to decode search body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]interface{}{
			"took": 2,
			"hits": map[string]interface{}{
				"total": map[string]interface{}{"value": 1, "relation": "eq"},
				"hits":  []map[string]interface{}{{"_id": "hit-1", "_source": source}},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("failed to encode response: %v", err)
		}
	}))
}

// mustTerms returns the term filters of a search body's bool.must clause, by field.
func mustTerms(t *testing.T, query map[string]interface{}) map[string]interface{} {
	t.Helper()
	must, ok := query["query"].(map[string]interface{})["bool"].(map[string]interface{})["must"].([]interface{})
	if !ok {
		t.Fatalf("search body has no bool.must clause: %v", query)
	}
	terms := map[string]interface{}{}
	for _, cond := range must {
		if term, ok := cond.(map[string]interface{})["term"].(map[string]interface{}); ok {
			for field, value := range term {
				terms[field] = value
			}
		}
	}
	return terms
}

func assertResourceTerms(t *testing.T, terms map[string]interface{}, namespace, project, resource, environment string) {
	t.Helper()
	want := map[string]string{
		namespace:   "default",
		project:     testProjectUID,
		resource:    testResourceUID,
		environment: testEnvironmentUID,
	}
	for field, value := range want {
		if terms[field] != value {
			t.Errorf("term %s = %v, want %q", field, terms[field], value)
		}
	}
}

func TestQueryResourceLogs_Success(t *testing.T) {
	var captured map[string]interface{}
	server := capturingSearchServer(t, map[string]interface{}{
		"@timestamp": "2026-11-16T10:30:00Z",
		"log":        "FATAL: password authentication failed",
		"kubernetes": map[string]interface{}{
			"namespace_name": "dp-default-orders-development-1a2b3c4d",
			"pod_name":       "orders-db-0",
			"container_name": "postgres",
			"labels": map[string]interface{}{
				"openchoreo_dev/resource":        "orders-db",
				"openchoreo_dev/resource-uid":    testResourceUID,
				"openchoreo_dev/project":         "orders",
				"openchoreo_dev/project-uid":     testProjectUID,
				"openchoreo_dev/environment":     "development",
				"openchoreo_dev/environment-uid": testEnvironmentUID,
				"openchoreo_dev/namespace":       "default",
			},
		},
	}, &captured)
	defer server.Close()

	handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("container-logs-"), nil, nil, nil, testLogger())
	phrase := "FATAL"
	resp, err := handler.QueryResourceLogs(context.Background(), gen.QueryResourceLogsRequestObject{Body: &gen.ResourceLogsQueryRequest{
		StartTime:    time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC),
		EndTime:      time.Date(2026, 11, 16, 11, 0, 0, 0, time.UTC),
		SearchScope:  testResourceScope(),
		SearchPhrase: &phrase,
	}})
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
	body := ok.Body
	if body.Total == nil || *body.Total != 1 || body.Logs == nil || len(*body.Logs) != 1 {
		t.Fatalf("expected one log entry, got total=%v logs=%v", body.Total, body.Logs)
	}
	entry := (*body.Logs)[0]
	if entry.Log != "FATAL: password authentication failed" || entry.Level == nil || *entry.Level != "FATAL" {
		t.Errorf("unexpected log entry: log=%q level=%v", entry.Log, entry.Level)
	}
	meta := entry.Metadata
	if meta == nil || meta.ResourceName == nil || *meta.ResourceName != "orders-db" ||
		meta.ResourceUid == nil || *meta.ResourceUid != testResourceUID {
		t.Fatalf("expected resource metadata, got %+v", meta)
	}
	if meta.ProjectUid == nil || meta.ProjectUid.String() != testProjectUID ||
		meta.EnvironmentUid == nil || meta.EnvironmentUid.String() != testEnvironmentUID {
		t.Errorf("expected project and environment UIDs, got %+v", meta)
	}
	if meta.PodName == nil || *meta.PodName != "orders-db-0" {
		t.Errorf("expected pod name orders-db-0, got %v", meta.PodName)
	}

	assertResourceTerms(t, mustTerms(t, captured),
		osearch.OSNamespaceName, osearch.OSProjectID, osearch.OSResourceID, osearch.OSEnvironmentID)
	if _, found := mustTerms(t, captured)[osearch.OSComponentID]; found {
		t.Errorf("a resource query must not filter on the component UID")
	}
}

func TestQueryResourceLogs_SearchError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"search failed"}`)
	}))
	defer server.Close()

	handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("container-logs-"), nil, nil, nil, testLogger())
	resp, err := handler.QueryResourceLogs(context.Background(), gen.QueryResourceLogsRequestObject{Body: &gen.ResourceLogsQueryRequest{
		StartTime:   time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC),
		EndTime:     time.Date(2026, 11, 16, 11, 0, 0, 0, time.UTC),
		SearchScope: testResourceScope(),
	}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QueryResourceLogs500JSONResponse); !ok {
		t.Fatalf("expected 500 response, got %T", resp)
	}
}

func TestQueryResourceEvents_Success(t *testing.T) {
	var captured map[string]interface{}
	server := capturingSearchServer(t, map[string]interface{}{
		"@timestamp": "2026-11-16T10:31:00Z",
		"body":       "Back-off restarting failed container postgres",
		"severity":   map[string]interface{}{"text": "Warning"},
		"attributes": map[string]interface{}{
			"k8s.event.reason":   "BackOff",
			"k8s.namespace.name": "dp-default-orders-development-1a2b3c4d",
		},
		"resource": map[string]interface{}{
			"k8s.object.kind":                              "Pod",
			"k8s.object.name":                              "orders-db-0",
			"k8s.object.label.openchoreo.dev/resource":     "orders-db",
			"k8s.object.label.openchoreo.dev/resource-uid": testResourceUID,
			"k8s.object.label.openchoreo.dev/project-uid":  testProjectUID,
		},
	}, &captured)
	defer server.Close()

	handler := NewLogsHandler(newTestOSClient(t, server.URL), nil, osearch.NewQueryBuilder("k8s-events-"), nil, nil, testLogger())
	resp, err := handler.QueryResourceEvents(context.Background(), gen.QueryResourceEventsRequestObject{Body: &gen.ResourceEventsQueryRequest{
		StartTime:   time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC),
		EndTime:     time.Date(2026, 11, 16, 11, 0, 0, 0, time.UTC),
		SearchScope: testResourceScope(),
	}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	ok, isOK := resp.(gen.QueryResourceEvents200JSONResponse)
	if !isOK {
		t.Fatalf("expected 200 response, got %T", resp)
	}

	if ok.Events == nil || len(*ok.Events) != 1 || ok.Total != 1 {
		t.Fatalf("expected one event, got total=%d events=%v", ok.Total, ok.Events)
	}
	event := (*ok.Events)[0]
	if event.Reason == nil || *event.Reason != "BackOff" {
		t.Errorf("expected reason BackOff, got %v", event.Reason)
	}
	meta := event.Metadata
	if meta == nil || meta.ResourceName == nil || *meta.ResourceName != "orders-db" ||
		meta.ResourceUid == nil || *meta.ResourceUid != testResourceUID {
		t.Fatalf("expected resource metadata, got %+v", meta)
	}

	assertResourceTerms(t, mustTerms(t, captured),
		osearch.EvNamespaceName, osearch.EvProjectID, osearch.EvResourceID, osearch.EvEnvironmentID)
	if captured["track_total_hits"] != float64(101) {
		t.Errorf("expected track_total_hits 101 for the default limit, got %v", captured["track_total_hits"])
	}
}

// timeRange returns the bounds of a search body's range filter on field.
func timeRange(t *testing.T, query map[string]interface{}, field string) map[string]interface{} {
	t.Helper()
	must, _ := query["query"].(map[string]interface{})["bool"].(map[string]interface{})["must"].([]interface{})
	for _, c := range must {
		r, _ := c.(map[string]interface{})["range"].(map[string]interface{})
		if bounds, ok := r[field].(map[string]interface{}); ok {
			return bounds
		}
	}
	t.Fatalf("no range filter on %s in %v", field, must)
	return nil
}

// A window narrower than a second, or a page cursor, must not round to whole seconds.
func TestResourceQueries_KeepFractionalSeconds(t *testing.T) {
	start := time.Date(2026, 11, 16, 10, 0, 0, 200_000_000, time.UTC)
	end := time.Date(2026, 11, 16, 10, 0, 0, 800_000_000, time.UTC)

	t.Run("logs", func(t *testing.T) {
		var captured map[string]interface{}
		server := capturingSearchServer(t, map[string]interface{}{"@timestamp": "2026-11-16T10:00:00.5Z", "log": "ready"}, &captured)
		defer server.Close()
		handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("container-logs-"), nil, nil, nil, testLogger())
		if _, err := handler.QueryResourceLogs(context.Background(), gen.QueryResourceLogsRequestObject{Body: &gen.ResourceLogsQueryRequest{
			StartTime: start, EndTime: end, SearchScope: testResourceScope(),
		}}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		bounds := timeRange(t, captured, "@timestamp")
		if bounds["gt"] != "2026-11-16T10:00:00.2Z" || bounds["lt"] != "2026-11-16T10:00:00.8Z" {
			t.Errorf("expected the bounds to keep fractional seconds, got %v", bounds)
		}
	})

	t.Run("events", func(t *testing.T) {
		var captured map[string]interface{}
		server := capturingSearchServer(t, map[string]interface{}{"@timestamp": "2026-11-16T10:00:00.5Z", "body": "Started"}, &captured)
		defer server.Close()
		handler := NewLogsHandler(newTestOSClient(t, server.URL), nil, osearch.NewQueryBuilder("k8s-events-"), nil, nil, testLogger())
		if _, err := handler.QueryResourceEvents(context.Background(), gen.QueryResourceEventsRequestObject{Body: &gen.ResourceEventsQueryRequest{
			StartTime: start, EndTime: end, SearchScope: testResourceScope(),
		}}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		bounds := timeRange(t, captured, osearch.EvTimestamp)
		if bounds["gte"] != "2026-11-16T10:00:00.2Z" || bounds["lt"] != "2026-11-16T10:00:00.8Z" {
			t.Errorf("expected the bounds to keep fractional seconds, got %v", bounds)
		}
	})
}

// A page cursor can land on the window's start, so equal times must query an empty window, not fail.
func TestResourceQueries_AcceptEqualTimes(t *testing.T) {
	at := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)

	t.Run("logs", func(t *testing.T) {
		var captured map[string]interface{}
		server := capturingSearchServer(t, map[string]interface{}{"@timestamp": "2026-11-16T10:00:00Z", "log": "ready"}, &captured)
		defer server.Close()
		handler := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("container-logs-"), nil, nil, nil, testLogger())
		resp, err := handler.QueryResourceLogs(context.Background(), gen.QueryResourceLogsRequestObject{Body: &gen.ResourceLogsQueryRequest{
			StartTime: at, EndTime: at, SearchScope: testResourceScope(),
		}})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !isType[gen.QueryResourceLogs200JSONResponse](resp) {
			t.Errorf("expected 200, got %#v", resp)
		}
	})

	t.Run("events", func(t *testing.T) {
		var captured map[string]interface{}
		server := capturingSearchServer(t, map[string]interface{}{"@timestamp": "2026-11-16T10:00:00Z", "body": "Started"}, &captured)
		defer server.Close()
		handler := NewLogsHandler(newTestOSClient(t, server.URL), nil, osearch.NewQueryBuilder("k8s-events-"), nil, nil, testLogger())
		resp, err := handler.QueryResourceEvents(context.Background(), gen.QueryResourceEventsRequestObject{Body: &gen.ResourceEventsQueryRequest{
			StartTime: at, EndTime: at, SearchScope: testResourceScope(),
		}})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !isType[gen.QueryResourceEvents200JSONResponse](resp) {
			t.Errorf("expected 200, got %#v", resp)
		}
	})
}

func TestResourceScope_InvalidRequests(t *testing.T) {
	start := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	without := func(edit func(*gen.ResourceSearchScope)) gen.ResourceSearchScope {
		scope := testResourceScope()
		edit(&scope)
		return scope
	}

	for _, tc := range []struct {
		name       string
		scope      gen.ResourceSearchScope
		start, end time.Time
		wantMsg    string
	}{
		{"no namespace", without(func(s *gen.ResourceSearchScope) { s.Namespace = "" }), start, end, "searchScope.namespace is required"},
		{"no project", without(func(s *gen.ResourceSearchScope) { s.ProjectUid = " " }), start, end, "searchScope.projectUid is required"},
		{"no resource", without(func(s *gen.ResourceSearchScope) { s.ResourceUid = "" }), start, end, "searchScope.resourceUid is required"},
		{"no environment", without(func(s *gen.ResourceSearchScope) { s.EnvironmentUid = "" }), start, end, "searchScope.environmentUid is required"},
		{"no start time", testResourceScope(), time.Time{}, end, "startTime and endTime are required"},
		{"start after end", testResourceScope(), end, start, "startTime must not be after endTime"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Nil clients: a request that gets past validation panics.
			handler := NewLogsHandler(nil, nil, nil, nil, nil, testLogger())

			logsResp, err := handler.QueryResourceLogs(context.Background(), gen.QueryResourceLogsRequestObject{
				Body: &gen.ResourceLogsQueryRequest{StartTime: tc.start, EndTime: tc.end, SearchScope: tc.scope},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if bad, ok := logsResp.(gen.QueryResourceLogs400JSONResponse); !ok || bad.Message == nil || *bad.Message != tc.wantMsg {
				t.Errorf("logs: expected 400 %q, got %#v", tc.wantMsg, logsResp)
			}

			eventsResp, err := handler.QueryResourceEvents(context.Background(), gen.QueryResourceEventsRequestObject{
				Body: &gen.ResourceEventsQueryRequest{StartTime: tc.start, EndTime: tc.end, SearchScope: tc.scope},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if bad, ok := eventsResp.(gen.QueryResourceEvents400JSONResponse); !ok || bad.Message == nil || *bad.Message != tc.wantMsg {
				t.Errorf("events: expected 400 %q, got %#v", tc.wantMsg, eventsResp)
			}
		})
	}

	t.Run("no body", func(t *testing.T) {
		handler := NewLogsHandler(nil, nil, nil, nil, nil, testLogger())
		if resp, _ := handler.QueryResourceLogs(context.Background(), gen.QueryResourceLogsRequestObject{}); !isType[gen.QueryResourceLogs400JSONResponse](resp) {
			t.Errorf("logs: expected 400, got %T", resp)
		}
		if resp, _ := handler.QueryResourceEvents(context.Background(), gen.QueryResourceEventsRequestObject{}); !isType[gen.QueryResourceEvents400JSONResponse](resp) {
			t.Errorf("events: expected 400, got %T", resp)
		}
	})
}

func isType[T any](v any) bool {
	_, ok := v.(T)
	return ok
}

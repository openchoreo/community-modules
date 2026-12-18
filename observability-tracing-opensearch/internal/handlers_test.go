// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/openriti-platform/ecosystem-modules/observability-tracing-opensearch/internal/api/gen"
	"github.com/openriti-platform/ecosystem-modules/observability-tracing-opensearch/internal/opensearch"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestHealth(t *testing.T) {
	handler := NewTracingHandler(nil, testLogger())
	resp, err := handler.Health(context.Background(), gen.HealthRequestObject{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	healthResp, ok := resp.(gen.Health200JSONResponse)
	if !ok {
		t.Fatalf("unexpected response type: %T", resp)
	}
	if healthResp.Status == nil || *healthResp.Status != "healthy" {
		t.Errorf("expected status 'healthy', got %v", healthResp.Status)
	}
}

func TestQueryTraces_NilBody(t *testing.T) {
	handler := NewTracingHandler(nil, testLogger())
	resp, err := handler.QueryTraces(context.Background(), gen.QueryTracesRequestObject{Body: nil})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QueryTraces400JSONResponse); !ok {
		t.Fatalf("expected 400 response, got %T", resp)
	}
}

func TestQueryTraces_EmptyNamespace(t *testing.T) {
	handler := NewTracingHandler(nil, testLogger())
	resp, err := handler.QueryTraces(context.Background(), gen.QueryTracesRequestObject{
		Body: &gen.TracesQueryRequest{
			StartTime: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			EndTime:   time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC),
			SearchScope: gen.ComponentSearchScope{
				Namespace: "  ",
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QueryTraces400JSONResponse); !ok {
		t.Fatalf("expected 400 response, got %T", resp)
	}
}

func TestQueryTraces_EndTimeBeforeStartTime(t *testing.T) {
	handler := NewTracingHandler(nil, testLogger())
	resp, err := handler.QueryTraces(context.Background(), gen.QueryTracesRequestObject{
		Body: &gen.TracesQueryRequest{
			StartTime: time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC),
			EndTime:   time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			SearchScope: gen.ComponentSearchScope{
				Namespace: "test-ns",
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QueryTraces400JSONResponse); !ok {
		t.Fatalf("expected 400 response, got %T", resp)
	}
}

func TestQuerySpansForTrace_NilBody(t *testing.T) {
	handler := NewTracingHandler(nil, testLogger())
	resp, err := handler.QuerySpansForTrace(context.Background(), gen.QuerySpansForTraceRequestObject{
		TraceId: "abc123",
		Body:    nil,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QuerySpansForTrace400JSONResponse); !ok {
		t.Fatalf("expected 400 response, got %T", resp)
	}
}

func TestQuerySpansForTrace_EmptyNamespace(t *testing.T) {
	handler := NewTracingHandler(nil, testLogger())
	resp, err := handler.QuerySpansForTrace(context.Background(), gen.QuerySpansForTraceRequestObject{
		TraceId: "abc123",
		Body: &gen.TracesQueryRequest{
			StartTime: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			EndTime:   time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC),
			SearchScope: gen.ComponentSearchScope{
				Namespace: "",
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QuerySpansForTrace400JSONResponse); !ok {
		t.Fatalf("expected 400 response, got %T", resp)
	}
}

func TestQuerySpansForTrace_EndTimeBeforeStartTime(t *testing.T) {
	handler := NewTracingHandler(nil, testLogger())
	resp, err := handler.QuerySpansForTrace(context.Background(), gen.QuerySpansForTraceRequestObject{
		TraceId: "abc123",
		Body: &gen.TracesQueryRequest{
			StartTime: time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC),
			EndTime:   time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			SearchScope: gen.ComponentSearchScope{
				Namespace: "test-ns",
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QuerySpansForTrace400JSONResponse); !ok {
		t.Fatalf("expected 400 response, got %T", resp)
	}
}

func TestToTracesRequestParams(t *testing.T) {
	startTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	endTime := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	limit := 50
	sortOrder := gen.TracesQueryRequestSortOrder("asc")
	projectID := "proj-1"
	envID := "env-1"
	compID := "comp-1"

	req := &gen.TracesQueryRequest{
		StartTime: startTime,
		EndTime:   endTime,
		Limit:     &limit,
		SortOrder: &sortOrder,
		SearchScope: gen.ComponentSearchScope{
			Namespace:   "test-ns",
			Project:     &projectID,
			Environment: &envID,
			Component:   &compID,
		},
	}

	params := toTracesRequestParams(req)

	if params.ProjectUID != "proj-1" {
		t.Errorf("expected projectUID 'proj-1', got %q", params.ProjectUID)
	}
	if params.EnvironmentUID != "env-1" {
		t.Errorf("expected environmentUID 'env-1', got %q", params.EnvironmentUID)
	}
	if len(params.ComponentUIDs) != 1 || params.ComponentUIDs[0] != "comp-1" {
		t.Errorf("expected componentUIDs ['comp-1'], got %v", params.ComponentUIDs)
	}
	if params.Limit != 50 {
		t.Errorf("expected limit 50, got %d", params.Limit)
	}
	if params.SortOrder != "asc" {
		t.Errorf("expected sortOrder 'asc', got %q", params.SortOrder)
	}
	if params.StartTime != "2025-01-01T00:00:00Z" {
		t.Errorf("expected startTime '2025-01-01T00:00:00Z', got %q", params.StartTime)
	}
	if params.EndTime != "2025-01-02T00:00:00Z" {
		t.Errorf("expected endTime '2025-01-02T00:00:00Z', got %q", params.EndTime)
	}
}

func TestToTracesRequestParams_Defaults(t *testing.T) {
	req := &gen.TracesQueryRequest{
		StartTime: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		EndTime:   time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC),
		SearchScope: gen.ComponentSearchScope{
			Namespace: "test-ns",
		},
	}

	params := toTracesRequestParams(req)

	if params.Limit != 20 {
		t.Errorf("expected default limit 20, got %d", params.Limit)
	}
	if params.SortOrder != "desc" {
		t.Errorf("expected default sortOrder 'desc', got %q", params.SortOrder)
	}
	if params.ProjectUID != "" {
		t.Errorf("expected empty projectUID, got %q", params.ProjectUID)
	}
	if params.EnvironmentUID != "" {
		t.Errorf("expected empty environmentUID, got %q", params.EnvironmentUID)
	}
	if len(params.ComponentUIDs) != 0 {
		t.Errorf("expected empty componentUIDs, got %v", params.ComponentUIDs)
	}
}

func TestToTracesListResponse(t *testing.T) {
	startTime := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	endTime := time.Date(2025, 1, 1, 12, 1, 0, 0, time.UTC)

	traces := []traceEntry{
		{
			TraceID:      "trace-1",
			TraceName:    "GET /api/v1/users",
			SpanCount:    5,
			RootSpanID:   "span-root",
			RootSpanName: "GET /api/v1/users",
			RootSpanKind: "SERVER",
			StartTime:    startTime,
			EndTime:      endTime,
			DurationNs:   60000000000,
			HasErrors:    false,
		},
	}

	resp := toTracesListResponse(traces, 1, 15)

	if resp.Total == nil || *resp.Total != 1 {
		t.Errorf("expected total 1, got %v", resp.Total)
	}
	if resp.TookMs == nil || *resp.TookMs != 15 {
		t.Errorf("expected tookMs 15, got %v", resp.TookMs)
	}
	if resp.Traces == nil || len(*resp.Traces) != 1 {
		t.Fatalf("expected 1 trace, got %v", resp.Traces)
	}

	trace := (*resp.Traces)[0]
	if trace.TraceId == nil || *trace.TraceId != "trace-1" {
		t.Errorf("expected traceId 'trace-1', got %v", trace.TraceId)
	}
	if trace.TraceName == nil || *trace.TraceName != "GET /api/v1/users" {
		t.Errorf("expected traceName 'GET /api/v1/users', got %v", trace.TraceName)
	}
	if trace.SpanCount == nil || *trace.SpanCount != 5 {
		t.Errorf("expected spanCount 5, got %v", trace.SpanCount)
	}
	if trace.RootSpanId == nil || *trace.RootSpanId != "span-root" {
		t.Errorf("expected rootSpanId 'span-root', got %v", trace.RootSpanId)
	}
	if trace.HasErrors == nil || *trace.HasErrors != false {
		t.Errorf("expected hasErrors false, got %v", trace.HasErrors)
	}
}

func TestToTracesListResponse_Empty(t *testing.T) {
	resp := toTracesListResponse([]traceEntry{}, 0, 5)

	if resp.Total == nil || *resp.Total != 0 {
		t.Errorf("expected total 0, got %v", resp.Total)
	}
	if resp.Traces == nil || len(*resp.Traces) != 0 {
		t.Errorf("expected 0 traces, got %v", resp.Traces)
	}
}

func TestToSpansListResponse(t *testing.T) {
	startTime := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	endTime := time.Date(2025, 1, 1, 12, 0, 1, 0, time.UTC)

	spans := []opensearch.Span{
		{
			SpanID:              "span-1",
			Name:                "db.query",
			SpanKind:            "CLIENT",
			StartTime:           startTime,
			EndTime:             endTime,
			DurationNanoseconds: 1000000000,
			ParentSpanID:        "span-root",
			Status:              "error",
			StatusMessage:       "connection refused",
		},
	}

	resp := toSpansListResponse(spans, 1, 10, false)

	if resp.Total == nil || *resp.Total != 1 {
		t.Errorf("expected total 1, got %v", resp.Total)
	}
	if resp.TookMs == nil || *resp.TookMs != 10 {
		t.Errorf("expected tookMs 10, got %v", resp.TookMs)
	}
	if resp.Spans == nil || len(*resp.Spans) != 1 {
		t.Fatalf("expected 1 span, got %v", resp.Spans)
	}

	span := (*resp.Spans)[0]
	if span.SpanId == nil || *span.SpanId != "span-1" {
		t.Errorf("expected spanId 'span-1', got %v", span.SpanId)
	}
	if span.SpanName == nil || *span.SpanName != "db.query" {
		t.Errorf("expected spanName 'db.query', got %v", span.SpanName)
	}
	if span.SpanKind == nil || *span.SpanKind != "CLIENT" {
		t.Errorf("expected spanKind 'CLIENT', got %v", span.SpanKind)
	}
	if span.ParentSpanId == nil || *span.ParentSpanId != "span-root" {
		t.Errorf("expected parentSpanId 'span-root', got %v", span.ParentSpanId)
	}
	if span.DurationNs == nil || *span.DurationNs != 1000000000 {
		t.Errorf("expected durationNs 1000000000, got %v", span.DurationNs)
	}
	if span.Status == nil || span.Status.Code == nil || *span.Status.Code != gen.Error {
		t.Errorf("expected status code 'error', got %v", span.Status)
	}
	if span.Status == nil || span.Status.Message == nil || *span.Status.Message != "connection refused" {
		t.Errorf("expected status message 'connection refused', got %v", span.Status)
	}
}

func TestToSpansListResponse_WithIncludeAttributes(t *testing.T) {
	startTime := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	endTime := time.Date(2025, 1, 1, 12, 0, 1, 0, time.UTC)

	spans := []opensearch.Span{
		{
			SpanID:              "span-1",
			Name:                "http.request",
			SpanKind:            "SERVER",
			StartTime:           startTime,
			EndTime:             endTime,
			DurationNanoseconds: 1000000000,
			Status:              "ok",
			Attributes: map[string]interface{}{
				"http.method": "GET",
				"http.url":    "http://example.com",
			},
			ResourceAttributes: map[string]interface{}{
				"service.name": "my-service",
			},
		},
	}

	resp := toSpansListResponse(spans, 1, 10, true)

	if resp.Spans == nil || len(*resp.Spans) != 1 {
		t.Fatalf("expected 1 span, got %v", resp.Spans)
	}
	span := (*resp.Spans)[0]
	if span.Attributes == nil {
		t.Fatal("expected Attributes to be populated")
	}
	if (*span.Attributes)["http.method"] != "GET" {
		t.Errorf("expected http.method=GET, got %v", (*span.Attributes)["http.method"])
	}
	if span.ResourceAttributes == nil {
		t.Fatal("expected ResourceAttributes to be populated")
	}
	if (*span.ResourceAttributes)["service.name"] != "my-service" {
		t.Errorf("expected service.name=my-service, got %v", (*span.ResourceAttributes)["service.name"])
	}
}

// Regression for #3886: span-details attribute values keep their native types
// instead of being stringified.
func TestToSpanDetailsResponse_PreservesNativeTypes(t *testing.T) {
	span := &opensearch.Span{
		SpanID: "span-1",
		Name:   "http.request",
		Attributes: map[string]interface{}{
			"http.status_code": 200,
			"sampling.ratio":   0.95,
			"error":            true,
			"http.method":      "GET",
			"peer": map[string]interface{}{
				"service": "checkout",
			},
		},
		ResourceAttributes: map[string]interface{}{
			"service.name": "my-service",
		},
	}

	resp := toSpanDetailsResponse(span)

	if resp.Attributes == nil {
		t.Fatal("expected Attributes to be populated")
	}
	attrs := *resp.Attributes
	if v, ok := attrs["http.status_code"].(int); !ok || v != 200 {
		t.Errorf("http.status_code: expected int(200), got %T(%v)", attrs["http.status_code"], attrs["http.status_code"])
	}
	if v, ok := attrs["sampling.ratio"].(float64); !ok || v != 0.95 {
		t.Errorf("sampling.ratio: expected float64(0.95), got %T(%v)", attrs["sampling.ratio"], attrs["sampling.ratio"])
	}
	if v, ok := attrs["error"].(bool); !ok || !v {
		t.Errorf("error: expected bool(true), got %T(%v)", attrs["error"], attrs["error"])
	}
	if _, ok := attrs["peer"].(map[string]interface{}); !ok {
		t.Errorf("peer: expected map, got %T(%v)", attrs["peer"], attrs["peer"])
	}
	if resp.ResourceAttributes == nil || (*resp.ResourceAttributes)["service.name"] != "my-service" {
		t.Errorf("resourceAttributes not preserved: %v", resp.ResourceAttributes)
	}
}

func TestToSpansListResponse_ExcludeAttributesWhenFalse(t *testing.T) {
	startTime := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	endTime := time.Date(2025, 1, 1, 12, 0, 1, 0, time.UTC)

	spans := []opensearch.Span{
		{
			SpanID:    "span-1",
			Name:      "http.request",
			StartTime: startTime,
			EndTime:   endTime,
			Attributes: map[string]interface{}{
				"http.method": "GET",
			},
			ResourceAttributes: map[string]interface{}{
				"service.name": "my-service",
			},
		},
	}

	resp := toSpansListResponse(spans, 1, 10, false)

	if resp.Spans == nil || len(*resp.Spans) != 1 {
		t.Fatalf("expected 1 span, got %v", resp.Spans)
	}
	span := (*resp.Spans)[0]
	if span.Attributes != nil {
		t.Errorf("expected Attributes to be nil, got %v", span.Attributes)
	}
	if span.ResourceAttributes != nil {
		t.Errorf("expected ResourceAttributes to be nil, got %v", span.ResourceAttributes)
	}
}

func TestToSpanDetailsResponse(t *testing.T) {
	startTime := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	endTime := time.Date(2025, 1, 1, 12, 0, 1, 0, time.UTC)

	span := &opensearch.Span{
		SpanID:              "span-1",
		Name:                "db.query",
		SpanKind:            "CLIENT",
		StartTime:           startTime,
		EndTime:             endTime,
		DurationNanoseconds: 1000000000,
		ParentSpanID:        "span-root",
		Status:              "error",
		StatusMessage:       "connection refused",
		Attributes: map[string]interface{}{
			"http.method": "GET",
		},
		ResourceAttributes: map[string]interface{}{
			"service.name": "my-service",
		},
	}

	resp := toSpanDetailsResponse(span)

	if resp.Status == nil || resp.Status.Code == nil || *resp.Status.Code != gen.Error {
		t.Errorf("expected status code 'error', got %v", resp.Status)
	}
	if resp.Status == nil || resp.Status.Message == nil || *resp.Status.Message != "connection refused" {
		t.Errorf("expected status message 'connection refused', got %v", resp.Status)
	}
	if resp.SpanId == nil || *resp.SpanId != "span-1" {
		t.Errorf("expected spanId 'span-1', got %v", resp.SpanId)
	}
	if resp.SpanName == nil || *resp.SpanName != "db.query" {
		t.Errorf("expected spanName 'db.query', got %v", resp.SpanName)
	}
	if resp.SpanKind == nil || *resp.SpanKind != "CLIENT" {
		t.Errorf("expected spanKind 'CLIENT', got %v", resp.SpanKind)
	}
	if resp.ParentSpanId == nil || *resp.ParentSpanId != "span-root" {
		t.Errorf("expected parentSpanId 'span-root', got %v", resp.ParentSpanId)
	}
	if resp.DurationNs == nil || *resp.DurationNs != 1000000000 {
		t.Errorf("expected durationNs 1000000000, got %v", resp.DurationNs)
	}
	if resp.Attributes == nil || len(*resp.Attributes) != 1 {
		t.Fatalf("expected 1 attribute, got %v", resp.Attributes)
	}
	if resp.ResourceAttributes == nil || len(*resp.ResourceAttributes) != 1 {
		t.Fatalf("expected 1 resource attribute, got %v", resp.ResourceAttributes)
	}
}

func TestToSpanDetailsResponse_EmptyAttributes(t *testing.T) {
	span := &opensearch.Span{
		SpanID: "span-1",
		Name:   "test",
	}

	resp := toSpanDetailsResponse(span)

	if resp.Attributes != nil {
		t.Errorf("expected nil attributes, got %v", resp.Attributes)
	}
	if resp.ResourceAttributes != nil {
		t.Errorf("expected nil resource attributes, got %v", resp.ResourceAttributes)
	}
}

func TestBuildTraceFromBucket(t *testing.T) {
	bucket := opensearch.TraceBucket{
		Key:      "trace-abc",
		DocCount: 5,
		EarliestSpan: opensearch.AggTopHitsValue{
			Hits: struct {
				Hits []opensearch.Hit `json:"hits"`
			}{
				Hits: []opensearch.Hit{
					{Source: map[string]interface{}{
						"spanId":    "span-1",
						"name":      "GET /api",
						"kind":      "SERVER",
						"startTime": "2025-06-01T12:00:00.000000000Z",
					}},
				},
			},
		},
		RootSpan: opensearch.AggFilteredTopHits{
			DocCount: 1,
			Hit: opensearch.AggTopHitsValue{
				Hits: struct {
					Hits []opensearch.Hit `json:"hits"`
				}{
					Hits: []opensearch.Hit{
						{Source: map[string]interface{}{
							"spanId": "span-root",
							"name":   "root-operation",
							"kind":   "SERVER",
						}},
					},
				},
			},
		},
		LatestSpan: opensearch.AggTopHitsValue{
			Hits: struct {
				Hits []opensearch.Hit `json:"hits"`
			}{
				Hits: []opensearch.Hit{
					{Source: map[string]interface{}{
						"endTime": "2025-06-01T12:00:05.000000000Z",
					}},
				},
			},
		},
		ErrorSpanCount: opensearch.AggFilteredTopHits{
			DocCount: 2,
		},
	}

	trace := buildTraceFromBucket(bucket)

	if trace.TraceID != "trace-abc" {
		t.Errorf("expected traceID 'trace-abc', got %q", trace.TraceID)
	}
	if trace.SpanCount != 5 {
		t.Errorf("expected spanCount 5, got %d", trace.SpanCount)
	}
	if trace.RootSpanID != "span-root" {
		t.Errorf("expected rootSpanID 'span-root', got %q", trace.RootSpanID)
	}
	if trace.RootSpanName != "root-operation" {
		t.Errorf("expected rootSpanName 'root-operation', got %q", trace.RootSpanName)
	}
	if trace.TraceName != "root-operation" {
		t.Errorf("expected traceName 'root-operation', got %q", trace.TraceName)
	}
	if !trace.HasErrors {
		t.Error("expected hasErrors true (error_span_count=2)")
	}
	if trace.DurationNs <= 0 {
		t.Errorf("expected positive durationNs, got %d", trace.DurationNs)
	}
}

func TestBuildTraceFromBucket_NoRootSpan(t *testing.T) {
	bucket := opensearch.TraceBucket{
		Key:      "trace-abc",
		DocCount: 3,
		EarliestSpan: opensearch.AggTopHitsValue{
			Hits: struct {
				Hits []opensearch.Hit `json:"hits"`
			}{
				Hits: []opensearch.Hit{
					{Source: map[string]interface{}{
						"spanId":    "span-earliest",
						"name":      "earliest-op",
						"kind":      "CLIENT",
						"startTime": "2025-06-01T12:00:00Z",
					}},
				},
			},
		},
		RootSpan: opensearch.AggFilteredTopHits{
			DocCount: 0,
		},
		LatestSpan: opensearch.AggTopHitsValue{
			Hits: struct {
				Hits []opensearch.Hit `json:"hits"`
			}{
				Hits: []opensearch.Hit{
					{Source: map[string]interface{}{
						"endTime": "2025-06-01T12:00:03Z",
					}},
				},
			},
		},
		ErrorSpanCount: opensearch.AggFilteredTopHits{DocCount: 0},
	}

	trace := buildTraceFromBucket(bucket)

	// No root in window: must not fabricate a root from the earliest span.
	if trace.RootSpanID != "" {
		t.Errorf("expected empty rootSpanID with no root span, got %q", trace.RootSpanID)
	}
	if trace.RootSpanName != "" {
		t.Errorf("expected empty rootSpanName with no root span, got %q", trace.RootSpanName)
	}
	if trace.TraceName != "" {
		t.Errorf("expected empty traceName with no root span, got %q", trace.TraceName)
	}
	if trace.HasErrors {
		t.Error("expected hasErrors false")
	}
}

func TestParseTracesAggregation(t *testing.T) {
	raw := json.RawMessage(`{
		"trace_count": {"doc_count": 50, "distinct_traces": {"value": 42}},
		"traces": {
			"buckets": [
				{
					"key": "trace-1",
					"doc_count": 3,
					"earliest_span": {"hits": {"hits": []}},
					"root_span": {"doc_count": 0, "hit": {"hits": {"hits": []}}},
					"latest_span": {"hits": {"hits": []}},
					"error_span_count": {"doc_count": 0}
				}
			]
		}
	}`)

	result, err := parseTracesAggregation(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.TraceCount.DistinctTraces.Value != 42 {
		t.Errorf("expected trace count 42, got %d", result.TraceCount.DistinctTraces.Value)
	}
	if len(result.Traces.Buckets) != 1 {
		t.Errorf("expected 1 bucket, got %d", len(result.Traces.Buckets))
	}
	if result.Traces.Buckets[0].Key != "trace-1" {
		t.Errorf("expected bucket key 'trace-1', got %q", result.Traces.Buckets[0].Key)
	}
}

func TestParseTracesAggregation_Empty(t *testing.T) {
	result, err := parseTracesAggregation(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.TraceCount.DistinctTraces.Value != 0 {
		t.Errorf("expected trace count 0, got %d", result.TraceCount.DistinctTraces.Value)
	}
}

func TestParseTracesAggregation_InvalidJSON(t *testing.T) {
	raw := json.RawMessage(`{invalid json`)

	_, err := parseTracesAggregation(raw)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestBuildTraceFromBucket_EmptyBucket(t *testing.T) {
	bucket := opensearch.TraceBucket{
		Key:      "4bf92f3577b34da6a3ce929d0e0e4736",
		DocCount: 0,
	}

	trace := buildTraceFromBucket(bucket)

	if trace.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("expected traceID '4bf92f3577b34da6a3ce929d0e0e4736', got %q", trace.TraceID)
	}
	if trace.SpanCount != 0 {
		t.Errorf("expected spanCount 0, got %d", trace.SpanCount)
	}
	if !trace.StartTime.IsZero() {
		t.Error("expected zero startTime for empty bucket")
	}
	if !trace.EndTime.IsZero() {
		t.Error("expected zero endTime for empty bucket")
	}
	if trace.DurationNs != 0 {
		t.Errorf("expected durationNs 0, got %d", trace.DurationNs)
	}
	if trace.RootSpanID != "" {
		t.Errorf("expected empty rootSpanID, got %q", trace.RootSpanID)
	}
	if trace.HasErrors {
		t.Error("expected hasErrors false for empty bucket")
	}
}

func TestBuildTraceFromBucket_NilSourceInHits(t *testing.T) {
	bucket := opensearch.TraceBucket{
		Key:      "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6",
		DocCount: 1,
		EarliestSpan: opensearch.AggTopHitsValue{
			Hits: struct {
				Hits []opensearch.Hit `json:"hits"`
			}{
				Hits: []opensearch.Hit{
					{Source: nil},
				},
			},
		},
		RootSpan: opensearch.AggFilteredTopHits{
			DocCount: 1,
			Hit: opensearch.AggTopHitsValue{
				Hits: struct {
					Hits []opensearch.Hit `json:"hits"`
				}{
					Hits: []opensearch.Hit{
						{Source: nil},
					},
				},
			},
		},
		LatestSpan: opensearch.AggTopHitsValue{
			Hits: struct {
				Hits []opensearch.Hit `json:"hits"`
			}{
				Hits: []opensearch.Hit{
					{Source: nil},
				},
			},
		},
	}

	trace := buildTraceFromBucket(bucket)

	if trace.TraceID != "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6" {
		t.Errorf("expected traceID 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6', got %q", trace.TraceID)
	}
	if trace.RootSpanID != "" {
		t.Errorf("expected empty rootSpanID when source is nil, got %q", trace.RootSpanID)
	}
	if !trace.StartTime.IsZero() {
		t.Error("expected zero startTime when source is nil")
	}
}

func TestBuildTraceFromBucket_InvalidTimestamps(t *testing.T) {
	bucket := opensearch.TraceBucket{
		Key:      "e7f8a9b0c1d2e3f4a5b6c7d8e9f0a1b2",
		DocCount: 1,
		EarliestSpan: opensearch.AggTopHitsValue{
			Hits: struct {
				Hits []opensearch.Hit `json:"hits"`
			}{
				Hits: []opensearch.Hit{
					{Source: map[string]interface{}{
						"startTime": "not-a-timestamp",
					}},
				},
			},
		},
		LatestSpan: opensearch.AggTopHitsValue{
			Hits: struct {
				Hits []opensearch.Hit `json:"hits"`
			}{
				Hits: []opensearch.Hit{
					{Source: map[string]interface{}{
						"endTime": "also-not-a-timestamp",
					}},
				},
			},
		},
	}

	trace := buildTraceFromBucket(bucket)

	if !trace.StartTime.IsZero() {
		t.Error("expected zero startTime for invalid timestamp")
	}
	if !trace.EndTime.IsZero() {
		t.Error("expected zero endTime for invalid timestamp")
	}
	if trace.DurationNs != 0 {
		t.Errorf("expected durationNs 0 for invalid timestamps, got %d", trace.DurationNs)
	}
}

func TestToSpansListResponse_Empty(t *testing.T) {
	resp := toSpansListResponse([]opensearch.Span{}, 0, 3, false)

	if resp.Total == nil || *resp.Total != 0 {
		t.Errorf("expected total 0, got %v", resp.Total)
	}
	if resp.TookMs == nil || *resp.TookMs != 3 {
		t.Errorf("expected tookMs 3, got %v", resp.TookMs)
	}
	if resp.Spans == nil || len(*resp.Spans) != 0 {
		t.Errorf("expected 0 spans, got %v", resp.Spans)
	}
}

func TestToSpanDetailsResponse_MultipleAttributes(t *testing.T) {
	startTime := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	endTime := time.Date(2025, 1, 1, 12, 0, 1, 0, time.UTC)

	span := &opensearch.Span{
		SpanID:              "a1b2c3d4e5f6a7b8",
		Name:                "POST /api/v1/data",
		SpanKind:            "SERVER",
		StartTime:           startTime,
		EndTime:             endTime,
		DurationNanoseconds: 1000000000,
		ParentSpanID:        "",
		Status:              "ok",
		Attributes: map[string]interface{}{
			"http.method":      "POST",
			"http.status_code": 200,
			"http.url":         "/api/v1/data",
		},
		ResourceAttributes: map[string]interface{}{
			"service.name":      "my-service",
			"service.namespace": "production",
		},
	}

	resp := toSpanDetailsResponse(span)

	if resp.Attributes == nil || len(*resp.Attributes) != 3 {
		t.Fatalf("expected 3 attributes, got %d", len(*resp.Attributes))
	}
	if resp.ResourceAttributes == nil || len(*resp.ResourceAttributes) != 2 {
		t.Fatalf("expected 2 resource attributes, got %d", len(*resp.ResourceAttributes))
	}

	if v, ok := (*resp.Attributes)["http.status_code"].(int); !ok || v != 200 {
		t.Errorf("expected http.status_code int(200), got %T(%v)",
			(*resp.Attributes)["http.status_code"], (*resp.Attributes)["http.status_code"])
	}
}

func TestToTracesRequestParams_ZeroLimit(t *testing.T) {
	zeroLimit := 0
	req := &gen.TracesQueryRequest{
		StartTime: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		EndTime:   time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC),
		Limit:     &zeroLimit,
		SearchScope: gen.ComponentSearchScope{
			Namespace: "test-ns",
		},
	}

	params := toTracesRequestParams(req)

	// Explicit zero should be treated as default (20)
	if params.Limit != 20 {
		t.Errorf("expected limit 20 for explicit zero, got %d", params.Limit)
	}
}

func TestParseTracesAggregation_MultipleBuckets(t *testing.T) {
	raw := json.RawMessage(`{
		"trace_count": {"doc_count": 3, "distinct_traces": {"value": 3}},
		"traces": {
			"buckets": [
				{
					"key": "4bf92f3577b34da6a3ce929d0e0e4736",
					"doc_count": 5,
					"earliest_span": {"hits": {"hits": []}},
					"root_span": {"doc_count": 0, "hit": {"hits": {"hits": []}}},
					"latest_span": {"hits": {"hits": []}},
					"error_span_count": {"doc_count": 0}
				},
				{
					"key": "f47ac10b58cc4372a5670e8b8e7d97c4",
					"doc_count": 2,
					"earliest_span": {"hits": {"hits": []}},
					"root_span": {"doc_count": 0, "hit": {"hits": {"hits": []}}},
					"latest_span": {"hits": {"hits": []}},
					"error_span_count": {"doc_count": 1}
				},
				{
					"key": "c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4",
					"doc_count": 10,
					"earliest_span": {"hits": {"hits": []}},
					"root_span": {"doc_count": 0, "hit": {"hits": {"hits": []}}},
					"latest_span": {"hits": {"hits": []}},
					"error_span_count": {"doc_count": 0}
				}
			]
		}
	}`)

	result, err := parseTracesAggregation(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.TraceCount.DistinctTraces.Value != 3 {
		t.Errorf("expected trace count 3, got %d", result.TraceCount.DistinctTraces.Value)
	}
	if len(result.Traces.Buckets) != 3 {
		t.Fatalf("expected 3 buckets, got %d", len(result.Traces.Buckets))
	}

	// Verify second bucket has errors
	if result.Traces.Buckets[1].ErrorSpanCount.DocCount != 1 {
		t.Errorf("expected error_span_count 1 for trace-2, got %d", result.Traces.Buckets[1].ErrorSpanCount.DocCount)
	}
}

func TestPtr(t *testing.T) {
	v := ptr(42)
	if v == nil || *v != 42 {
		t.Errorf("expected pointer to 42, got %v", v)
	}

	s := ptr("hello")
	if s == nil || *s != "hello" {
		t.Errorf("expected pointer to 'hello', got %v", s)
	}
}

func hits(source map[string]interface{}) struct {
	Hits []opensearch.Hit `json:"hits"`
} {
	return struct {
		Hits []opensearch.Hit `json:"hits"`
	}{Hits: []opensearch.Hit{{Source: source}}}
}

// makeBucket builds a TraceBucket for gating tests. A non-empty rootSpanID puts a
// root span in the window (RootSpan.DocCount = 1); empty means none.
func makeBucket(key, rootSpanID, rootName string, docCount int) opensearch.TraceBucket {
	bucket := opensearch.TraceBucket{
		Key:      key,
		DocCount: docCount,
		EarliestSpan: opensearch.AggTopHitsValue{Hits: hits(map[string]interface{}{
			"spanId":    "earliest-" + key,
			"name":      "earliest-op",
			"kind":      "CLIENT",
			"startTime": "2025-06-01T12:00:00.000000000Z",
		})},
		LatestSpan: opensearch.AggTopHitsValue{Hits: hits(map[string]interface{}{
			"endTime": "2025-06-01T12:00:05.000000000Z",
		})},
	}
	if rootSpanID != "" {
		bucket.RootSpan = opensearch.AggFilteredTopHits{
			DocCount: 1,
			Hit: opensearch.AggTopHitsValue{Hits: hits(map[string]interface{}{
				"spanId": rootSpanID,
				"name":   rootName,
				"kind":   "SERVER",
			})},
		}
	}
	return bucket
}

func TestTraceHasRootSpan(t *testing.T) {
	withRoot := opensearch.TraceBucket{RootSpan: opensearch.AggFilteredTopHits{DocCount: 1}}
	if !traceHasRootSpan(withRoot) {
		t.Error("expected traceHasRootSpan true when RootSpan.DocCount > 0")
	}
	noRoot := opensearch.TraceBucket{RootSpan: opensearch.AggFilteredTopHits{DocCount: 0}}
	if traceHasRootSpan(noRoot) {
		t.Error("expected traceHasRootSpan false when RootSpan.DocCount == 0")
	}
}

func TestBucketsToTraces_DropsTracesWithoutRootInWindow(t *testing.T) {
	buckets := []opensearch.TraceBucket{
		makeBucket("trace-with-root", "span-root", "GET /api", 5),
		makeBucket("trace-without-root", "", "", 3),
	}

	traces := bucketsToTraces(buckets)

	if len(traces) != 1 {
		t.Fatalf("expected 1 trace (root-less trace dropped), got %d", len(traces))
	}
	if traces[0].TraceID != "trace-with-root" {
		t.Errorf("expected kept trace 'trace-with-root', got %q", traces[0].TraceID)
	}
	if traces[0].RootSpanID != "span-root" {
		t.Errorf("expected rootSpanID 'span-root', got %q", traces[0].RootSpanID)
	}
	if traces[0].RootSpanName != "GET /api" {
		t.Errorf("expected rootSpanName 'GET /api', got %q", traces[0].RootSpanName)
	}
}

func TestBucketsToTraces_AllHaveRoot(t *testing.T) {
	buckets := []opensearch.TraceBucket{
		makeBucket("t1", "r1", "op1", 2),
		makeBucket("t2", "r2", "op2", 4),
	}

	traces := bucketsToTraces(buckets)

	if len(traces) != 2 {
		t.Fatalf("expected 2 traces, got %d", len(traces))
	}
}

func TestBucketsToTraces_NoneHaveRoot(t *testing.T) {
	buckets := []opensearch.TraceBucket{
		makeBucket("t1", "", "", 1),
		makeBucket("t2", "", "", 7),
	}

	traces := bucketsToTraces(buckets)

	if len(traces) != 0 {
		t.Fatalf("expected 0 traces when no root spans in window, got %d", len(traces))
	}
}

func TestBucketsToTraces_Empty(t *testing.T) {
	traces := bucketsToTraces(nil)

	if traces == nil {
		t.Error("expected non-nil empty slice")
	}
	if len(traces) != 0 {
		t.Fatalf("expected 0 traces for nil buckets, got %d", len(traces))
	}
}

// TestBucketsToTraces_ClippedWindowDropsTrace: a clipped window with inner spans but
// no root span (root_span.doc_count == 0) must drop the trace, not report an inner
// span as root.
func TestBucketsToTraces_ClippedWindowDropsTrace(t *testing.T) {
	clipped := makeBucket("2027137a39b53e65e262efeb482b5fb7", "", "", 1)
	clipped.EarliestSpan.Hits.Hits[0].Source["spanId"] = "dce652f60f5664d3"
	clipped.EarliestSpan.Hits.Hits[0].Source["name"] = "execute_task ChatPromptTemplate"

	traces := bucketsToTraces([]opensearch.TraceBucket{clipped})

	if len(traces) != 0 {
		t.Fatalf("expected clipped trace (no root in window) to be dropped, got %d trace(s) with root %q",
			len(traces), traces[0].RootSpanName)
	}
}

// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openriti-platform/ecosystem-modules/observability-metrics-prometheus/internal/api/gen"
	"github.com/openriti-platform/ecosystem-modules/observability-metrics-prometheus/internal/prometheus"
)

const (
	testResourceUID    = "c3d4e5f6-a7b8-4c9d-8e0f-2a3b4c5d6e7f"
	testProjectUID     = "11111111-2222-4333-8444-555555555555"
	testEnvironmentUID = "66666666-7777-4888-9999-000000000000"
)

func testResourceMetricsRequest() *gen.ResourceMetricsQueryRequest {
	return &gen.ResourceMetricsQueryRequest{
		Metric:    gen.ResourceMetricsQueryRequestMetricResource,
		StartTime: time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC),
		EndTime:   time.Date(2026, 11, 16, 11, 0, 0, 0, time.UTC),
		SearchScope: gen.ResourceSearchScope{
			Namespace:      "default",
			ProjectUid:     testProjectUID,
			ResourceUid:    testResourceUID,
			EnvironmentUid: testEnvironmentUID,
		},
	}
}

// rangeQueryServer answers every range query with one series and records the PromQL it was sent.
// A status other than 200 makes it fail every query.
func rangeQueryServer(t *testing.T, status int) (*MetricsHandler, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("failed to parse form: %v", err)
		}
		mu.Lock()
		queries = append(queries, r.FormValue("query"))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		resp := map[string]interface{}{"status": "error", "errorType": "internal", "error": "query failed"}
		if status == http.StatusOK {
			resp = map[string]interface{}{
				"status": "success",
				"data": map[string]interface{}{
					"resultType": "matrix",
					"result": []interface{}{map[string]interface{}{
						"metric": map[string]string{},
						"values": []interface{}{[]interface{}{1763287200, "0.25"}},
					}},
				},
			}
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("failed to encode response: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	promClient, err := prometheus.NewClient(server.URL, testLogger())
	if err != nil {
		t.Fatalf("failed to create prometheus client: %v", err)
	}
	return NewMetricsHandler(promClient, nil, nil, "test-ns", testLogger()), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), queries...)
	}
}

func TestResourceScopeMetrics_Success(t *testing.T) {
	handler, sent := rangeQueryServer(t, http.StatusOK)

	resp, err := handler.QueryResourceMetrics(context.Background(), gen.QueryResourceMetricsRequestObject{Body: testResourceMetricsRequest()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	series, ok := resp.(gen.QueryResourceMetrics200JSONResponse)
	if !ok {
		t.Fatalf("expected 200 response, got %T", resp)
	}
	for name, items := range map[string]*[]gen.MetricsTimeSeriesItem{
		"cpuUsage": series.CpuUsage, "cpuRequests": series.CpuRequests, "cpuLimits": series.CpuLimits,
		"memoryUsage": series.MemoryUsage, "memoryRequests": series.MemoryRequests, "memoryLimits": series.MemoryLimits,
	} {
		if items == nil || len(*items) != 1 || *(*items)[0].Value != 0.25 {
			t.Errorf("%s: expected one point of 0.25, got %v", name, items)
		}
	}

	queries := sent()
	if len(queries) != 6 {
		t.Fatalf("expected 6 range queries, got %d", len(queries))
	}
	for _, q := range queries {
		for _, matcher := range []string{
			`label_openriti_dev_namespace="default"`,
			`label_openriti_dev_project_uid="` + testProjectUID + `"`,
			`label_openriti_dev_resource_uid="` + testResourceUID + `"`,
			`label_openriti_dev_environment_uid="` + testEnvironmentUID + `"`,
		} {
			if !strings.Contains(q, matcher) {
				t.Errorf("query is missing %s:\n%s", matcher, q)
			}
		}
		if strings.Contains(q, "component_uid") {
			t.Errorf("a resource query must not match on the component UID:\n%s", q)
		}
	}
}

func TestResourceScopeMetrics_PrometheusError(t *testing.T) {
	handler, _ := rangeQueryServer(t, http.StatusInternalServerError)

	resp, err := handler.QueryResourceMetrics(context.Background(), gen.QueryResourceMetricsRequestObject{Body: testResourceMetricsRequest()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QueryResourceMetrics500JSONResponse); !ok {
		t.Fatalf("expected 500 response, got %T", resp)
	}
}

func TestResourceScopeMetrics_NoPrometheusClient(t *testing.T) {
	resp, err := newTestHandler("").QueryResourceMetrics(context.Background(), gen.QueryResourceMetricsRequestObject{Body: testResourceMetricsRequest()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QueryResourceMetrics500JSONResponse); !ok {
		t.Fatalf("expected 500 response, got %T", resp)
	}
}

// Equal times are a valid window, as in the Observer and the component handlers.
func TestResourceScopeMetrics_AcceptsEqualTimes(t *testing.T) {
	handler, sent := rangeQueryServer(t, http.StatusOK)
	req := testResourceMetricsRequest()
	req.StartTime = req.EndTime

	resp, err := handler.QueryResourceMetrics(context.Background(), gen.QueryResourceMetricsRequestObject{Body: req})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := resp.(gen.QueryResourceMetrics200JSONResponse); !ok {
		t.Fatalf("expected 200 response, got %#v", resp)
	}
	if n := len(sent()); n != 6 {
		t.Errorf("expected 6 range queries, got %d", n)
	}
}

func TestResourceScopeMetrics_InvalidRequests(t *testing.T) {
	invalidStep := "5 minutes"
	for _, tc := range []struct {
		name    string
		edit    func(*gen.ResourceMetricsQueryRequest)
		wantMsg string
	}{
		{"no namespace", func(r *gen.ResourceMetricsQueryRequest) { r.SearchScope.Namespace = "" }, "searchScope.namespace is required"},
		{"no project", func(r *gen.ResourceMetricsQueryRequest) { r.SearchScope.ProjectUid = "" }, "searchScope.projectUid is required"},
		{"no resource", func(r *gen.ResourceMetricsQueryRequest) { r.SearchScope.ResourceUid = " " }, "searchScope.resourceUid is required"},
		{"no environment", func(r *gen.ResourceMetricsQueryRequest) { r.SearchScope.EnvironmentUid = "" }, "searchScope.environmentUid is required"},
		{"http metric", func(r *gen.ResourceMetricsQueryRequest) { r.Metric = "http" }, "unknown metric type: http"},
		{"no end time", func(r *gen.ResourceMetricsQueryRequest) { r.EndTime = time.Time{} }, "startTime and endTime are required"},
		{"start after end", func(r *gen.ResourceMetricsQueryRequest) { r.StartTime = r.EndTime.Add(time.Minute) }, "startTime must not be after endTime"},
		{"invalid step", func(r *gen.ResourceMetricsQueryRequest) { r.Step = &invalidStep }, "invalid step format: 5 minutes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, sent := rangeQueryServer(t, http.StatusOK)
			req := testResourceMetricsRequest()
			tc.edit(req)

			resp, err := handler.QueryResourceMetrics(context.Background(), gen.QueryResourceMetricsRequestObject{Body: req})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			bad, ok := resp.(gen.QueryResourceMetrics400JSONResponse)
			if !ok || bad.Detail == nil || *bad.Detail != tc.wantMsg {
				t.Errorf("expected 400 %q, got %#v", tc.wantMsg, resp)
			}
			if n := len(sent()); n != 0 {
				t.Errorf("an invalid request must not reach Prometheus, sent %d queries", n)
			}
		})
	}

	t.Run("no body", func(t *testing.T) {
		handler, _ := rangeQueryServer(t, http.StatusOK)
		resp, err := handler.QueryResourceMetrics(context.Background(), gen.QueryResourceMetricsRequestObject{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if _, ok := resp.(gen.QueryResourceMetrics400JSONResponse); !ok {
			t.Errorf("expected 400, got %T", resp)
		}
	})
}

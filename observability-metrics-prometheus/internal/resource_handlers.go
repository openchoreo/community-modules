// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/openriti-platform/ecosystem-modules/observability-metrics-prometheus/internal/api/gen"
	"github.com/openriti-platform/ecosystem-modules/observability-metrics-prometheus/internal/prometheus"
)

// QueryResourceMetrics queries Prometheus for the CPU and memory metrics of one Resource in one environment.
func (h *MetricsHandler) QueryResourceMetrics(ctx context.Context, request gen.QueryResourceMetricsRequestObject) (gen.QueryResourceMetricsResponseObject, error) {
	if h.promClient == nil {
		return gen.QueryResourceMetrics500JSONResponse(serverErrorMetrics("Prometheus client not configured")), nil
	}

	req := request.Body
	if req == nil {
		return gen.QueryResourceMetrics400JSONResponse(badRequestMetrics("request body is required")), nil
	}
	if req.Metric != gen.ResourceMetricsQueryRequestMetricResource {
		return gen.QueryResourceMetrics400JSONResponse(badRequestMetrics(fmt.Sprintf("unknown metric type: %s", req.Metric))), nil
	}
	step, stepMsg := parseStep(req.Step)
	if msg := cmp.Or(resourceScopeError(req.SearchScope), timeRangeError(req.StartTime, req.EndTime), stepMsg); msg != "" {
		return gen.QueryResourceMetrics400JSONResponse(badRequestMetrics(msg)), nil
	}

	scope := req.SearchScope
	labelFilter := prometheus.BuildResourcePodLabels(scope.Namespace, scope.ResourceUid, scope.ProjectUid, scope.EnvironmentUid)
	scopeLabels := prometheus.ResourceScopeLabelNames()
	series, err := h.resourceMetricsSeries(ctx, labelFilter,
		prometheus.BuildSumByClause("", scopeLabels), prometheus.BuildGroupLeftClause(scopeLabels),
		req.StartTime, req.EndTime, step)
	if err != nil {
		return gen.QueryResourceMetrics500JSONResponse(serverErrorMetrics(err.Error())), nil
	}
	return gen.QueryResourceMetrics200JSONResponse(series), nil
}

// resourceScopeError returns why a resource search scope can't be queried, or "" when it can.
// Every field is required: a scope missing one must not run as a broader query.
func resourceScopeError(scope gen.ResourceSearchScope) string {
	for _, field := range []struct{ name, value string }{
		{"namespace", scope.Namespace},
		{"projectUid", scope.ProjectUid},
		{"resourceUid", scope.ResourceUid},
		{"environmentUid", scope.EnvironmentUid},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Sprintf("searchScope.%s is required", field.name)
		}
	}
	return ""
}

// timeRangeError returns why a query's time range is invalid, or "" when it is valid.
func timeRangeError(start, end time.Time) string {
	switch {
	case start.IsZero() || end.IsZero():
		return "startTime and endTime are required"
	// Equal times are a valid window, as in the Observer and the component handlers.
	case end.Before(start):
		return "startTime must not be after endTime"
	}
	return ""
}

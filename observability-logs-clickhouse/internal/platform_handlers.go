// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/api/gen"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/clickhouse"
)

// QueryPlatformLogs implements POST /api/v1alpha1/platform-logs/query.
func (h *LogsHandler) QueryPlatformLogs(ctx context.Context, request gen.QueryPlatformLogsRequestObject) (gen.QueryPlatformLogsResponseObject, error) {
	if request.Body == nil {
		return gen.QueryPlatformLogs400JSONResponse(badRequest("request body is required")), nil
	}
	if msg := invalidWindow(request.Body.StartTime, request.Body.EndTime); msg != "" {
		return gen.QueryPlatformLogs400JSONResponse(badRequest(msg)), nil
	}

	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	scope, filter := platformQuery(request.Body)
	result, err := h.store.PlatformLogs(ctx, scope, filter)
	if err != nil {
		return gen.QueryPlatformLogs500JSONResponse(h.internalError("QueryPlatformLogs", err)), nil
	}

	logs := make([]gen.PlatformLog, len(result.Records))
	for i := range result.Records {
		logs[i] = platformLog(&result.Records[i])
	}
	return gen.QueryPlatformLogs200JSONResponse{
		Logs: logs, Total: result.Total, TookMs: int(result.Took.Milliseconds()),
	}, nil
}

// QueryPlatformLogFilterValues implements POST /api/v1alpha1/platform-logs/filter-values.
func (h *LogsHandler) QueryPlatformLogFilterValues(
	ctx context.Context, request gen.QueryPlatformLogFilterValuesRequestObject,
) (gen.QueryPlatformLogFilterValuesResponseObject, error) {
	body := request.Body
	if body == nil {
		return gen.QueryPlatformLogFilterValues400JSONResponse(badRequest("request body is required")), nil
	}
	if msg := invalidWindow(body.Query.StartTime, body.Query.EndTime); msg != "" {
		return gen.QueryPlatformLogFilterValues400JSONResponse(badRequest("query: " + msg)), nil
	}
	name := string(body.Filter)
	if !clickhouse.IsPlatformFilter(name) {
		return gen.QueryPlatformLogFilterValues400JSONResponse(badRequest("filter " + name + " cannot be listed")), nil
	}

	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	scope, filter := platformQuery(&body.Query)
	result, err := h.store.PlatformFilterValues(ctx, scope, filter, name, deref(body.ValueSearch), deref(body.MaxValues))
	if err != nil {
		return gen.QueryPlatformLogFilterValues500JSONResponse(h.internalError("QueryPlatformLogFilterValues", err)), nil
	}

	values := make([]gen.PlatformLogFilterValue, len(result.Values))
	for i, v := range result.Values {
		values[i] = gen.PlatformLogFilterValue{Value: v.Value, Count: v.Count}
	}
	return gen.QueryPlatformLogFilterValues200JSONResponse{
		Filter: name, Values: values, TotalValues: result.Total, TookMs: int(result.Took.Milliseconds()),
	}, nil
}

func platformQuery(body *gen.PlatformLogsQueryRequest) (clickhouse.PlatformScope, clickhouse.LogFilter) {
	return clickhouse.PlatformScope{
		ClusterInstances: deref(body.ClusterInstance),
		Namespaces:       deref(body.Namespace),
		PodNames:         deref(body.PodName),
		ContainerNames:   deref(body.ContainerName),
		Labels:           deref(body.Labels),
	}, logFilter(body.StartTime, body.EndTime, body.SearchPhrase, body.LogLevels, body.Limit, body.SortOrder)
}

func platformLog(r *clickhouse.LogRecord) gen.PlatformLog {
	log := gen.PlatformLog{
		Timestamp:       r.Timestamp,
		Log:             r.Body,
		Level:           strPtr(r.Level),
		ClusterInstance: strPtr(r.ClusterInstance),
		NamespaceName:   strPtr(r.PodNamespace),
		PodName:         strPtr(r.PodName),
		ContainerName:   strPtr(r.ContainerName),
		PodIp:           strPtr(r.Attributes[clickhouse.AttrPodIP]),
		NodeName:        strPtr(r.Attributes[clickhouse.AttrNodeName]),
		ContainerImage:  strPtr(r.ContainerImage()),
	}
	if labels := r.Labels(); len(labels) > 0 {
		log.Labels = &labels
	}
	return log
}

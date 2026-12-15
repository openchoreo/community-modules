// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/api/gen"
)

// Kubernetes events and audit logs are not collected by this module. The contract asks for 501 rather
// than an empty result, which would read as "nothing happened".

func notSupported(what string) gen.ErrorResponse {
	return errorResponse(gen.NotImplemented, what+" are not supported by the ClickHouse adapter")
}

// QueryEvents implements POST /api/v1/events/query.
func (h *LogsHandler) QueryEvents(_ context.Context, request gen.QueryEventsRequestObject) (gen.QueryEventsResponseObject, error) {
	// The contract wants this one rejected whether or not events are supported.
	if body := request.Body; body != nil && body.SearchScope == nil && len(deref(body.Reasons)) == 0 {
		return gen.QueryEvents400JSONResponse(badRequest("searchScope is required unless reasons is set for an unscoped sweep")), nil
	}
	return gen.QueryEvents501JSONResponse(notSupported("events")), nil
}

// QueryResourceEvents implements POST /api/v1alpha1/resources/events/query.
func (h *LogsHandler) QueryResourceEvents(_ context.Context, _ gen.QueryResourceEventsRequestObject) (gen.QueryResourceEventsResponseObject, error) {
	return gen.QueryResourceEvents501JSONResponse(notSupported("events")), nil
}

// QueryAuditLogs implements POST /api/v1alpha1/audit-logs/query.
func (h *LogsHandler) QueryAuditLogs(_ context.Context, _ gen.QueryAuditLogsRequestObject) (gen.QueryAuditLogsResponseObject, error) {
	return gen.QueryAuditLogs501JSONResponse(notSupported("audit logs")), nil
}

// QueryAuditLogFilterValues implements POST /api/v1alpha1/audit-logs/filter-values.
func (h *LogsHandler) QueryAuditLogFilterValues(_ context.Context, _ gen.QueryAuditLogFilterValuesRequestObject) (gen.QueryAuditLogFilterValuesResponseObject, error) {
	return gen.QueryAuditLogFilterValues501JSONResponse(notSupported("audit logs")), nil
}

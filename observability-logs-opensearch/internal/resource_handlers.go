// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/openchoreo/community-modules/observability-logs-opensearch/internal/api/gen"
	"github.com/openchoreo/community-modules/observability-logs-opensearch/internal/opensearch"
)

// QueryResourceLogs implements POST /api/v1alpha1/resources/logs/query.
func (h *LogsHandler) QueryResourceLogs(ctx context.Context, request gen.QueryResourceLogsRequestObject) (gen.QueryResourceLogsResponseObject, error) {
	req := request.Body
	if req == nil {
		return gen.QueryResourceLogs400JSONResponse{Title: ptr(gen.BadRequest), Message: ptr("request body is required")}, nil
	}
	if msg := cmp.Or(resourceScopeError(req.SearchScope), timeRangeError(req.StartTime, req.EndTime)); msg != "" {
		return gen.QueryResourceLogs400JSONResponse{Title: ptr(gen.BadRequest), Message: ptr(msg)}, nil
	}

	scope := req.SearchScope
	params := opensearch.ResourceLogsQueryParams{
		StartTime:     req.StartTime.Format(time.RFC3339Nano),
		EndTime:       req.EndTime.Format(time.RFC3339Nano),
		NamespaceName: scope.Namespace,
		ProjectID:     scope.ProjectUid,
		ResourceID:    scope.ResourceUid,
		EnvironmentID: scope.EnvironmentUid,
	}
	if req.Limit != nil {
		params.Limit = *req.Limit
	}
	if req.SortOrder != nil {
		params.SortOrder = string(*req.SortOrder)
	}
	if req.SearchPhrase != nil {
		params.SearchPhrase = *req.SearchPhrase
	}
	if req.RegexPhrase != nil {
		params.RegexPhrase = *req.RegexPhrase
	}
	if req.LogLevels != nil {
		for _, l := range *req.LogLevels {
			params.LogLevels = append(params.LogLevels, string(l))
		}
	}

	result, err := h.searchResourceLogs(ctx, params)
	if msg, ok := regexPhraseBadRequest(err, params.RegexPhrase); ok {
		return gen.QueryResourceLogs400JSONResponse{Title: ptr(gen.BadRequest), Message: ptr(msg)}, nil
	}
	if err != nil {
		h.logger.Error("Failed to query resource logs",
			slog.String("function", "QueryResourceLogs"),
			slog.String("namespace", scope.Namespace),
			slog.Any("error", err),
		)
		return gen.QueryResourceLogs500JSONResponse{Title: ptr(gen.InternalServerError), Message: ptr("internal server error")}, nil
	}

	entries := make([]gen.ResourceLogEntry, 0, len(result.Hits.Hits))
	for _, hit := range result.Hits.Hits {
		logEntry := opensearch.ParseLogEntry(hit)
		entries = append(entries, toResourceLogEntry(&logEntry))
	}
	total := result.Hits.Total.Value
	took := result.Took
	return gen.QueryResourceLogs200JSONResponse{
		Body:    gen.ResourceLogsQueryResponse{Logs: &entries, Total: &total, TookMs: &took},
		Headers: gen.QueryResourceLogs200ResponseHeaders{OpenChoreoRegexPhraseApplied: regexPhraseApplied},
	}, nil
}

func (h *LogsHandler) searchResourceLogs(ctx context.Context, params opensearch.ResourceLogsQueryParams) (*opensearch.SearchResponse, error) {
	query, err := h.queryBuilder.BuildResourceLogsQuery(params)
	if err != nil {
		return nil, fmt.Errorf("failed to build resource logs query: %w", err)
	}
	indices, err := h.queryBuilder.GenerateIndices(params.StartTime, params.EndTime)
	if err != nil {
		return nil, fmt.Errorf("failed to generate indices: %w", err)
	}
	return h.osClient.Search(ctx, indices, query)
}

// QueryResourceEvents implements POST /api/v1alpha1/resources/events/query.
func (h *LogsHandler) QueryResourceEvents(ctx context.Context, request gen.QueryResourceEventsRequestObject) (gen.QueryResourceEventsResponseObject, error) {
	req := request.Body
	if req == nil {
		return gen.QueryResourceEvents400JSONResponse{Title: ptr(gen.BadRequest), Message: ptr("request body is required")}, nil
	}
	if msg := cmp.Or(resourceScopeError(req.SearchScope), timeRangeError(req.StartTime, req.EndTime)); msg != "" {
		return gen.QueryResourceEvents400JSONResponse{Title: ptr(gen.BadRequest), Message: ptr(msg)}, nil
	}

	scope := req.SearchScope
	limit := 100
	if req.Limit != nil && *req.Limit > 0 {
		limit = *req.Limit
	}
	params := opensearch.ResourceEventsQueryParams{
		StartTime:     req.StartTime.Format(time.RFC3339Nano),
		EndTime:       req.EndTime.Format(time.RFC3339Nano),
		NamespaceName: scope.Namespace,
		ProjectID:     scope.ProjectUid,
		ResourceID:    scope.ResourceUid,
		EnvironmentID: scope.EnvironmentUid,
		Limit:         limit,
	}
	if req.SortOrder != nil {
		params.SortOrder = string(*req.SortOrder)
	}

	query, err := h.eventsQueryBuilder.BuildResourceEventsQuery(params)
	if err != nil {
		h.logger.Error("Failed to build resource events query",
			slog.String("function", "QueryResourceEvents"),
			slog.Any("error", err),
		)
		return gen.QueryResourceEvents500JSONResponse{Title: ptr(gen.InternalServerError), Message: ptr("internal server error")}, nil
	}

	resp, err := h.searchEvents(ctx, query, params.StartTime, params.EndTime, scope.Namespace, limit)
	if err != nil {
		return gen.QueryResourceEvents500JSONResponse{Title: ptr(gen.InternalServerError), Message: ptr("internal server error")}, nil
	}
	return gen.QueryResourceEvents200JSONResponse(resp), nil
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
	// Equal times are an empty window, as in the Observer and the component handlers.
	case end.Before(start):
		return "startTime must not be after endTime"
	}
	return ""
}

func toResourceLogEntry(l *opensearch.LogEntry) gen.ResourceLogEntry {
	entry := gen.ResourceLogEntry{
		Timestamp: l.Timestamp,
		Log:       l.Log,
		Level:     strPtr(l.LogLevel),
		Metadata: &struct {
			ContainerName   *string             `json:"containerName,omitempty"`
			EnvironmentName *string             `json:"environmentName,omitempty"`
			EnvironmentUid  *openapi_types.UUID `json:"environmentUid,omitempty"`
			NamespaceName   *string             `json:"namespaceName,omitempty"`
			PodName         *string             `json:"podName,omitempty"`
			PodNamespace    *string             `json:"podNamespace,omitempty"`
			ProjectName     *string             `json:"projectName,omitempty"`
			ProjectUid      *openapi_types.UUID `json:"projectUid,omitempty"`
			ResourceName    *string             `json:"resourceName,omitempty"`
			ResourceUid     *string             `json:"resourceUid,omitempty"`
		}{
			ContainerName:   strPtr(l.ContainerName),
			EnvironmentName: strPtr(l.EnvironmentName),
			NamespaceName:   strPtr(l.NamespaceName),
			PodName:         strPtr(l.PodName),
			PodNamespace:    strPtr(l.PodNamespace),
			ProjectName:     strPtr(l.ProjectName),
			ResourceName:    strPtr(l.ResourceName),
			ResourceUid:     strPtr(l.ResourceID),
		},
	}
	if uid, ok := parseUUID(l.EnvironmentID); ok {
		entry.Metadata.EnvironmentUid = &uid
	}
	if uid, ok := parseUUID(l.ProjectID); ok {
		entry.Metadata.ProjectUid = &uid
	}
	return entry
}

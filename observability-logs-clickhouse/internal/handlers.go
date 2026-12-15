// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/alerting"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/api/gen"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/clickhouse"
)

const (
	// queryTimeout leaves room for an idle ClickHouse Cloud service to wake up, and is shorter than the
	// server's write timeout so that the caller still gets an answer.
	queryTimeout = 30 * time.Second
	pingTimeout  = 5 * time.Second

	// maxTotal caps the total of a component, workflow or resource logs query, as the contract asks.
	maxTotal = 1000
)

// Store is what the handlers need from ClickHouse.
type Store interface {
	Ping(ctx context.Context) error

	ComponentLogs(ctx context.Context, scope clickhouse.ComponentScope, filter clickhouse.LogFilter) (*clickhouse.LogsResult, error)
	WorkflowLogs(ctx context.Context, scope clickhouse.WorkflowScope, filter clickhouse.LogFilter) (*clickhouse.LogsResult, error)
	ResourceLogs(ctx context.Context, scope clickhouse.ResourceScope, filter clickhouse.LogFilter) (*clickhouse.LogsResult, error)
	PlatformLogs(ctx context.Context, scope clickhouse.PlatformScope, filter clickhouse.LogFilter) (*clickhouse.LogsResult, error)
	PlatformFilterValues(ctx context.Context, scope clickhouse.PlatformScope, filter clickhouse.LogFilter,
		name, valueSearch string, maxValues int) (*clickhouse.FilterValuesResult, error)

	CreateAlertRule(ctx context.Context, rule alerting.Rule) (string, error)
	GetAlertRule(ctx context.Context, namespace, name string) (*alerting.Rule, error)
	UpdateAlertRule(ctx context.Context, namespace, name string, rule alerting.Rule) (string, error)
	DeleteAlertRule(ctx context.Context, namespace, name string) (string, error)
}

// LogsHandler implements the generated StrictServerInterface.
type LogsHandler struct {
	store  Store
	logger *slog.Logger
}

var (
	_ gen.StrictServerInterface = (*LogsHandler)(nil)
	_ Store                     = (*clickhouse.Client)(nil)
)

// NewLogsHandler returns the API handlers.
func NewLogsHandler(store Store, logger *slog.Logger) *LogsHandler {
	return &LogsHandler{store: store, logger: logger}
}

// Health implements GET /health.
func (h *LogsHandler) Health(ctx context.Context, _ gen.HealthRequestObject) (gen.HealthResponseObject, error) {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := h.store.Ping(ctx); err != nil {
		h.logger.Error("ClickHouse is not reachable", slog.Any("error", err))
		return gen.Health503JSONResponse{Status: ptr("unhealthy"), Error: ptr("clickhouse: connection failed")}, nil
	}
	return gen.Health200JSONResponse{Status: ptr("healthy")}, nil
}

// QueryLogs implements POST /api/v1/logs/query.
func (h *LogsHandler) QueryLogs(ctx context.Context, request gen.QueryLogsRequestObject) (gen.QueryLogsResponseObject, error) {
	body := request.Body
	if body == nil {
		return gen.QueryLogs400JSONResponse(badRequest("request body is required")), nil
	}
	if msg := invalidWindow(body.StartTime, body.EndTime); msg != "" {
		return gen.QueryLogs400JSONResponse(badRequest(msg)), nil
	}
	filter := logFilter(body.StartTime, body.EndTime, body.SearchPhrase, body.LogLevels, body.Limit, body.SortOrder)
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	// Only a workflow scope has workflowRunName, which is what tells the two scopes apart.
	if workflow, err := body.SearchScope.AsWorkflowSearchScope(); err == nil && workflow.WorkflowRunName != nil {
		if isBlank(workflow.Namespace) || isBlank(*workflow.WorkflowRunName) {
			return gen.QueryLogs400JSONResponse(badRequest("searchScope.namespace and searchScope.workflowRunName must not be empty")), nil
		}
		result, err := h.store.WorkflowLogs(ctx, clickhouse.WorkflowScope{
			Namespace: workflow.Namespace,
			RunName:   *workflow.WorkflowRunName,
		}, filter)
		if err != nil {
			return gen.QueryLogs500JSONResponse(h.internalError("QueryLogs", err)), nil
		}
		return gen.QueryLogs200JSONResponse{Body: workflowLogsResponse(result)}, nil
	}

	component, err := body.SearchScope.AsComponentSearchScope()
	if err != nil || isBlank(component.Namespace) {
		return gen.QueryLogs400JSONResponse(badRequest("searchScope.namespace is required")), nil
	}
	scope := clickhouse.ComponentScope{
		Namespace:       component.Namespace,
		ProjectUID:      deref(component.ProjectUid),
		EnvironmentUID:  deref(component.EnvironmentUid),
		ComponentUID:    deref(component.ComponentUid),
		ReleaseLineUID:  deref(component.ReleaseLineUid),
		AllReleaseLines: deref(component.AllReleaseLines),
	}
	result, err := h.store.ComponentLogs(ctx, scope, filter)
	if err != nil {
		return gen.QueryLogs500JSONResponse(h.internalError("QueryLogs", err)), nil
	}
	return gen.QueryLogs200JSONResponse{
		Body:    componentLogsResponse(result),
		Headers: gen.QueryLogs200ResponseHeaders{OpenChoreoReleaseLineApplied: releaseLineApplied(scope.ComponentUID, scope.ReleaseLineUID)},
	}, nil
}

// QueryResourceLogs implements POST /api/v1alpha1/resources/logs/query.
func (h *LogsHandler) QueryResourceLogs(ctx context.Context, request gen.QueryResourceLogsRequestObject) (gen.QueryResourceLogsResponseObject, error) {
	body := request.Body
	if body == nil {
		return gen.QueryResourceLogs400JSONResponse(badRequest("request body is required")), nil
	}
	if msg := invalidWindow(body.StartTime, body.EndTime); msg != "" {
		return gen.QueryResourceLogs400JSONResponse(badRequest(msg)), nil
	}
	scope := body.SearchScope
	for _, field := range []struct{ name, value string }{
		{"namespace", scope.Namespace},
		{"projectUid", scope.ProjectUid},
		{"resourceUid", scope.ResourceUid},
		{"environmentUid", scope.EnvironmentUid},
	} {
		if isBlank(field.value) {
			return gen.QueryResourceLogs400JSONResponse(badRequest("searchScope." + field.name + " is required")), nil
		}
	}

	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	result, err := h.store.ResourceLogs(ctx, clickhouse.ResourceScope{
		Namespace:      scope.Namespace,
		ProjectUID:     scope.ProjectUid,
		EnvironmentUID: scope.EnvironmentUid,
		ResourceUID:    scope.ResourceUid,
	}, logFilter(body.StartTime, body.EndTime, body.SearchPhrase, body.LogLevels, body.Limit, body.SortOrder))
	if err != nil {
		return gen.QueryResourceLogs500JSONResponse(h.internalError("QueryResourceLogs", err)), nil
	}
	return gen.QueryResourceLogs200JSONResponse(resourceLogsResponse(result)), nil
}

func logFilter[L, S ~string](start, end time.Time, search *string, levels *[]L, limit *int, order *S) clickhouse.LogFilter {
	filter := clickhouse.LogFilter{
		StartTime:    start,
		EndTime:      end,
		SearchPhrase: deref(search),
		Limit:        deref(limit),
		Ascending:    strings.EqualFold(string(deref(order)), "asc"),
	}
	for _, level := range deref(levels) {
		filter.Levels = append(filter.Levels, strings.ToUpper(string(level)))
	}
	return filter
}

func componentLogsResponse(result *clickhouse.LogsResult) gen.LogsQueryResponse {
	entries := make([]gen.ComponentLogEntry, len(result.Records))
	for i := range result.Records {
		entries[i] = componentLogEntry(&result.Records[i])
	}
	logs := &gen.LogsQueryResponse_Logs{}
	_ = logs.FromLogsQueryResponseLogs0(entries)
	return gen.LogsQueryResponse{Logs: logs, Total: ptr(min(result.Total, maxTotal)), TookMs: tookMs(result.Took)}
}

func workflowLogsResponse(result *clickhouse.LogsResult) gen.LogsQueryResponse {
	entries := make([]gen.WorkflowLogEntry, len(result.Records))
	for i := range result.Records {
		r := &result.Records[i]
		entries[i] = gen.WorkflowLogEntry{Timestamp: &r.Timestamp, Log: &r.Body}
	}
	logs := &gen.LogsQueryResponse_Logs{}
	_ = logs.FromLogsQueryResponseLogs1(entries)
	return gen.LogsQueryResponse{Logs: logs, Total: ptr(min(result.Total, maxTotal)), TookMs: tookMs(result.Took)}
}

func componentLogEntry(r *clickhouse.LogRecord) gen.ComponentLogEntry {
	entry := gen.ComponentLogEntry{Timestamp: &r.Timestamp, Log: &r.Body, Level: &r.Level}
	entry.Metadata = &struct {
		ComponentName   *string             `json:"componentName,omitempty"`
		ComponentUid    *openapi_types.UUID `json:"componentUid,omitempty"`
		ContainerName   *string             `json:"containerName,omitempty"`
		EnvironmentName *string             `json:"environmentName,omitempty"`
		EnvironmentUid  *openapi_types.UUID `json:"environmentUid,omitempty"`
		NamespaceName   *string             `json:"namespaceName,omitempty"`
		PodName         *string             `json:"podName,omitempty"`
		PodNamespace    *string             `json:"podNamespace,omitempty"`
		ProjectName     *string             `json:"projectName,omitempty"`
		ProjectUid      *openapi_types.UUID `json:"projectUid,omitempty"`
		ReleaseLineName *string             `json:"releaseLineName,omitempty"`
		ReleaseLineUid  *openapi_types.UUID `json:"releaseLineUid,omitempty"`
	}{
		ComponentName:   strPtr(r.Label(clickhouse.LabelComponent)),
		ComponentUid:    uuidPtr(componentUID(r)),
		ContainerName:   strPtr(r.ContainerName),
		EnvironmentName: strPtr(r.Label(clickhouse.LabelEnvironment)),
		EnvironmentUid:  uuidPtr(r.Label(clickhouse.LabelEnvironmentUID)),
		NamespaceName:   strPtr(r.Label(clickhouse.LabelNamespace)),
		PodName:         strPtr(r.PodName),
		PodNamespace:    strPtr(r.PodNamespace),
		ProjectName:     strPtr(r.Label(clickhouse.LabelProject)),
		ProjectUid:      uuidPtr(r.Label(clickhouse.LabelProjectUID)),
		ReleaseLineName: strPtr(r.Label(clickhouse.LabelReleaseLine)),
		ReleaseLineUid:  uuidPtr(r.Label(clickhouse.LabelReleaseLineUID)),
	}
	return entry
}

// componentUID reads the component UID from the label a release line's pods carry it under, when the
// main line's label is absent.
func componentUID(r *clickhouse.LogRecord) string {
	if uid := r.Label(clickhouse.LabelComponentUID); uid != "" {
		return uid
	}
	return r.Label(clickhouse.LabelReleaseLineComponentUID)
}

func resourceLogsResponse(result *clickhouse.LogsResult) gen.ResourceLogsQueryResponse {
	entries := make([]gen.ResourceLogEntry, len(result.Records))
	for i := range result.Records {
		r := &result.Records[i]
		entries[i] = gen.ResourceLogEntry{Timestamp: r.Timestamp, Log: r.Body, Level: &r.Level}
		entries[i].Metadata = &struct {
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
			ContainerName:   strPtr(r.ContainerName),
			EnvironmentName: strPtr(r.Label(clickhouse.LabelEnvironment)),
			EnvironmentUid:  uuidPtr(r.Label(clickhouse.LabelEnvironmentUID)),
			NamespaceName:   strPtr(r.Label(clickhouse.LabelNamespace)),
			PodName:         strPtr(r.PodName),
			PodNamespace:    strPtr(r.PodNamespace),
			ProjectName:     strPtr(r.Label(clickhouse.LabelProject)),
			ProjectUid:      uuidPtr(r.Label(clickhouse.LabelProjectUID)),
			ResourceName:    strPtr(r.Label(clickhouse.LabelResource)),
			ResourceUid:     strPtr(r.Label(clickhouse.LabelResourceUID)),
		}
	}
	return gen.ResourceLogsQueryResponse{
		Logs: &entries, Total: ptr(min(result.Total, maxTotal)), TookMs: tookMs(result.Took),
	}
}

// releaseLineApplied is the OpenChoreo-Release-Line-Applied header, set for every component scope.
func releaseLineApplied(componentUID, releaseLineUID string) string {
	if componentUID == "" && releaseLineUID == "" {
		return ""
	}
	return "true"
}

func invalidWindow(start, end time.Time) string {
	if start.IsZero() || end.IsZero() {
		return "startTime and endTime are required"
	}
	if !end.After(start) {
		return "endTime must be after startTime"
	}
	return ""
}

func badRequest(message string) gen.ErrorResponse { return errorResponse(gen.BadRequest, message) }

// internalError logs the cause and returns a response that does not reveal it.
func (h *LogsHandler) internalError(function string, err error) gen.ErrorResponse {
	h.logger.Error("Request failed", slog.String("function", function), slog.Any("error", err))
	return errorResponse(gen.InternalServerError, "internal server error")
}

func errorResponse(title gen.ErrorResponseTitle, message string) gen.ErrorResponse {
	return gen.ErrorResponse{Title: &title, Message: &message}
}

func uuidPtr(s string) *openapi_types.UUID {
	parsed, err := uuid.Parse(s)
	if err != nil {
		return nil
	}
	return &parsed
}

func tookMs(d time.Duration) *int { return ptr(int(d.Milliseconds())) }

func isBlank(s string) bool { return strings.TrimSpace(s) == "" }

func ptr[T any](v T) *T { return &v }

func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/alerting"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/api/gen"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/clickhouse"
)

// CreateAlertRule implements POST /api/v1alpha1/alerts/rules.
func (h *LogsHandler) CreateAlertRule(ctx context.Context, request gen.CreateAlertRuleRequestObject) (gen.CreateAlertRuleResponseObject, error) {
	if request.Body == nil {
		return gen.CreateAlertRule400JSONResponse(badRequest("request body is required")), nil
	}
	rule := alertRule(request.Body)
	if err := rule.Validate(); err != nil {
		return gen.CreateAlertRule400JSONResponse(badRequest(err.Error())), nil
	}

	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	id, err := h.store.CreateAlertRule(ctx, rule)
	switch {
	case errors.Is(err, clickhouse.ErrRuleExists):
		return gen.CreateAlertRule409JSONResponse(errorResponse(gen.Conflict, err.Error())), nil
	case err != nil:
		return gen.CreateAlertRule500JSONResponse(h.internalError("CreateAlertRule", err)), nil
	}
	return gen.CreateAlertRule201JSONResponse{
		Body:    syncResponse(gen.Created, rule.Name, id),
		Headers: gen.CreateAlertRule201ResponseHeaders{OpenChoreoReleaseLineApplied: "true"},
	}, nil
}

// GetAlertRule implements GET /api/v1alpha1/alerts/rules/{ruleName}.
func (h *LogsHandler) GetAlertRule(ctx context.Context, request gen.GetAlertRuleRequestObject) (gen.GetAlertRuleResponseObject, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rule, err := h.store.GetAlertRule(ctx, deref(request.Params.Namespace), request.RuleName)
	switch {
	case errors.Is(err, clickhouse.ErrRuleNotFound):
		return gen.GetAlertRule404JSONResponse(errorResponse(gen.NotFound, err.Error())), nil
	case errors.Is(err, clickhouse.ErrRuleAmbiguous):
		return gen.GetAlertRule400JSONResponse(badRequest(err.Error())), nil
	case err != nil:
		return gen.GetAlertRule500JSONResponse(h.internalError("GetAlertRule", err)), nil
	}
	return gen.GetAlertRule200JSONResponse(alertRuleResponse(rule)), nil
}

// UpdateAlertRule implements PUT /api/v1alpha1/alerts/rules/{ruleName}.
func (h *LogsHandler) UpdateAlertRule(ctx context.Context, request gen.UpdateAlertRuleRequestObject) (gen.UpdateAlertRuleResponseObject, error) {
	if request.Body == nil {
		return gen.UpdateAlertRule400JSONResponse(badRequest("request body is required")), nil
	}
	rule := alertRule(request.Body)
	if err := rule.Validate(); err != nil {
		return gen.UpdateAlertRule400JSONResponse(badRequest(err.Error())), nil
	}
	// The body always names the namespace, so an observer that leaves the parameter out is still exact.
	namespace := deref(request.Params.Namespace)
	if namespace == "" {
		namespace = rule.Namespace
	}

	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	id, err := h.store.UpdateAlertRule(ctx, namespace, request.RuleName, rule)
	switch {
	case errors.Is(err, clickhouse.ErrRuleNotFound):
		return gen.UpdateAlertRule404JSONResponse(errorResponse(gen.NotFound, err.Error())), nil
	case err != nil:
		return gen.UpdateAlertRule500JSONResponse(h.internalError("UpdateAlertRule", err)), nil
	}
	return gen.UpdateAlertRule200JSONResponse{
		Body:    syncResponse(gen.Updated, request.RuleName, id),
		Headers: gen.UpdateAlertRule200ResponseHeaders{OpenChoreoReleaseLineApplied: "true"},
	}, nil
}

// DeleteAlertRule implements DELETE /api/v1alpha1/alerts/rules/{ruleName}.
func (h *LogsHandler) DeleteAlertRule(ctx context.Context, request gen.DeleteAlertRuleRequestObject) (gen.DeleteAlertRuleResponseObject, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	id, err := h.store.DeleteAlertRule(ctx, deref(request.Params.Namespace), request.RuleName)
	switch {
	case errors.Is(err, clickhouse.ErrRuleNotFound):
		return gen.DeleteAlertRule404JSONResponse(errorResponse(gen.NotFound, err.Error())), nil
	case errors.Is(err, clickhouse.ErrRuleAmbiguous):
		return gen.DeleteAlertRule400JSONResponse(badRequest(err.Error())), nil
	case err != nil:
		return gen.DeleteAlertRule500JSONResponse(h.internalError("DeleteAlertRule", err)), nil
	}
	return gen.DeleteAlertRule200JSONResponse(syncResponse(gen.Deleted, request.RuleName, id)), nil
}

// HandleAlertWebhook implements POST /api/v1alpha1/alerts/webhook. The adapter evaluates the rules
// itself and calls the observer directly, so nothing should call this.
func (h *LogsHandler) HandleAlertWebhook(_ context.Context, _ gen.HandleAlertWebhookRequestObject) (gen.HandleAlertWebhookResponseObject, error) {
	return gen.HandleAlertWebhook400JSONResponse(badRequest("the ClickHouse adapter evaluates alert rules itself and takes no webhooks")), nil
}

func alertRule(body *gen.AlertRuleRequest) alerting.Rule {
	rule := alerting.Rule{
		Namespace:      body.Metadata.Namespace,
		Name:           body.Metadata.Name,
		ProjectUID:     body.Metadata.ProjectUid.String(),
		EnvironmentUID: body.Metadata.EnvironmentUid.String(),
		ComponentUID:   body.Metadata.ComponentUid.String(),
		Query:          body.Source.Query,
		Operator:       string(body.Condition.Operator),
		Threshold:      float64(body.Condition.Threshold),
		Window:         body.Condition.Window,
		Interval:       body.Condition.Interval,
		Enabled:        body.Condition.Enabled,
	}
	if body.Metadata.ReleaseLineUid != nil {
		rule.ReleaseLineUID = body.Metadata.ReleaseLineUid.String()
	}
	return rule
}

func alertRuleResponse(rule *alerting.Rule) gen.AlertRuleResponse {
	operator := gen.AlertRuleResponseConditionOperator(rule.Operator)
	response := gen.AlertRuleResponse{}
	response.Metadata = &struct {
		ComponentUid   *openapi_types.UUID `json:"componentUid,omitempty"`
		EnvironmentUid *openapi_types.UUID `json:"environmentUid,omitempty"`
		Name           *string             `json:"name,omitempty"`
		Namespace      *string             `json:"namespace,omitempty"`
		ProjectUid     *openapi_types.UUID `json:"projectUid,omitempty"`
	}{
		ComponentUid:   uuidPtr(rule.ComponentUID),
		EnvironmentUid: uuidPtr(rule.EnvironmentUID),
		Name:           &rule.Name,
		Namespace:      &rule.Namespace,
		ProjectUid:     uuidPtr(rule.ProjectUID),
	}
	response.Source = &struct {
		Metric *gen.AlertRuleResponseSourceMetric `json:"metric,omitempty"`
		Query  *string                            `json:"query,omitempty"`
	}{Query: &rule.Query}
	response.Condition = &struct {
		Enabled   *bool                                   `json:"enabled,omitempty"`
		Interval  *string                                 `json:"interval,omitempty"`
		Operator  *gen.AlertRuleResponseConditionOperator `json:"operator,omitempty"`
		Threshold *float32                                `json:"threshold,omitempty"`
		Window    *string                                 `json:"window,omitempty"`
	}{
		Enabled:   &rule.Enabled,
		Interval:  &rule.Interval,
		Operator:  &operator,
		Threshold: ptr(float32(rule.Threshold)),
		Window:    &rule.Window,
	}
	return response
}

func syncResponse(action gen.AlertingRuleSyncResponseAction, name, id string) gen.AlertingRuleSyncResponse {
	return gen.AlertingRuleSyncResponse{
		Action:        &action,
		Status:        ptr(gen.Synced),
		RuleLogicalId: &name,
		RuleBackendId: &id,
		LastSyncedAt:  ptr(time.Now().UTC().Format(time.RFC3339)),
	}
}

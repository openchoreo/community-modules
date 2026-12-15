// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/alerting"
)

var (
	// ErrRuleNotFound means no alert rule has the name.
	ErrRuleNotFound = errors.New("alert rule not found")
	// ErrRuleExists means an alert rule has the name already.
	ErrRuleExists = errors.New("alert rule already exists")
	// ErrRuleAmbiguous means rules of several namespaces have the name and none was given.
	ErrRuleAmbiguous = errors.New("several namespaces have an alert rule with this name; set the namespace")
)

const alertRuleColumns = "Namespace, Name, ID, ProjectUid, EnvironmentUid, ComponentUid, ReleaseLineUid, " +
	"Query, Operator, Threshold, Window, Interval, Enabled, UpdatedAt"

// CreateAlertRule stores a new rule and returns its ID.
func (c *Client) CreateAlertRule(ctx context.Context, rule alerting.Rule) (string, error) {
	_, err := c.GetAlertRule(ctx, rule.Namespace, rule.Name)
	if err == nil {
		return "", ErrRuleExists
	}
	if !errors.Is(err, ErrRuleNotFound) {
		return "", err
	}
	rule.ID = uuid.NewString()
	return rule.ID, c.writeAlertRule(ctx, rule, false)
}

// UpdateAlertRule replaces a rule and returns its ID. The stored rule keeps its name and namespace.
func (c *Client) UpdateAlertRule(ctx context.Context, namespace, name string, rule alerting.Rule) (string, error) {
	existing, err := c.GetAlertRule(ctx, namespace, name)
	if err != nil {
		return "", err
	}
	rule.Namespace, rule.Name, rule.ID = existing.Namespace, existing.Name, existing.ID
	return rule.ID, c.writeAlertRule(ctx, rule, false)
}

// DeleteAlertRule deletes a rule and returns the ID it had.
func (c *Client) DeleteAlertRule(ctx context.Context, namespace, name string) (string, error) {
	existing, err := c.GetAlertRule(ctx, namespace, name)
	if err != nil {
		return "", err
	}
	return existing.ID, c.writeAlertRule(ctx, *existing, true)
}

// GetAlertRule returns a rule. Observers released before the namespace parameter leave the namespace
// empty, and the rule is then looked up by name as long as only one namespace has it.
func (c *Client) GetAlertRule(ctx context.Context, namespace, name string) (*alerting.Rule, error) {
	var conds conditions
	conds.add("Name = " + conds.param("String", name))
	conds.equal("Namespace", namespace)
	rules, err := c.queryAlertRules(ctx, conds)
	if err != nil {
		return nil, err
	}
	switch len(rules) {
	case 0:
		return nil, ErrRuleNotFound
	case 1:
		return &rules[0], nil
	default:
		return nil, ErrRuleAmbiguous
	}
}

// ListEnabledAlertRules returns the rules to evaluate.
func (c *Client) ListEnabledAlertRules(ctx context.Context) ([]alerting.Rule, error) {
	var conds conditions
	conds.add("Enabled")
	return c.queryAlertRules(ctx, conds)
}

// CountAlertMatches counts the records a rule matches in [start, end).
func (c *Client) CountAlertMatches(ctx context.Context, rule alerting.Rule, start, end time.Time) (uint64, error) {
	var conds conditions
	conds.equal("EnvironmentUid", rule.EnvironmentUID)
	conds.releaseLines(rule.ComponentUID, rule.ReleaseLineUID, false)
	conds.within(start, end)
	conds.contains(rule.Query)
	return c.countLogs(ctx, conds)
}

func (c *Client) queryAlertRules(ctx context.Context, conds conditions) ([]alerting.Rule, error) {
	conds.add("NOT Deleted")
	// FINAL keeps only the latest version of each rule. The setting makes a rule written through one
	// ClickHouse Cloud replica visible on the others at once.
	rows, err := c.conn.Query(ctx, "SELECT "+alertRuleColumns+" FROM "+c.alertRulesTableRef()+" FINAL"+
		conds.where()+" ORDER BY Namespace, Name SETTINGS select_sequential_consistency = 1", conds.args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query alert rules: %w", err)
	}
	defer rows.Close()

	var rules []alerting.Rule
	for rows.Next() {
		var r alerting.Rule
		if err := rows.Scan(&r.Namespace, &r.Name, &r.ID, &r.ProjectUID, &r.EnvironmentUID, &r.ComponentUID,
			&r.ReleaseLineUID, &r.Query, &r.Operator, &r.Threshold, &r.Window, &r.Interval, &r.Enabled, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("failed to read an alert rule: %w", err)
		}
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read alert rules: %w", err)
	}
	return rules, nil
}

func (c *Client) writeAlertRule(ctx context.Context, r alerting.Rule, deleted bool) error {
	batch, err := c.conn.PrepareBatch(ctx, "INSERT INTO "+c.alertRulesTableRef()+" ("+alertRuleColumns+", Deleted)")
	if err != nil {
		return fmt.Errorf("failed to write the alert rule: %w", err)
	}
	if err := batch.Append(r.Namespace, r.Name, r.ID, r.ProjectUID, r.EnvironmentUID, r.ComponentUID,
		r.ReleaseLineUID, r.Query, r.Operator, r.Threshold, r.Window, r.Interval, r.Enabled, time.Now().UTC(), deleted); err != nil {
		_ = batch.Abort()
		return fmt.Errorf("failed to write the alert rule: %w", err)
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("failed to write the alert rule: %w", err)
	}
	return nil
}

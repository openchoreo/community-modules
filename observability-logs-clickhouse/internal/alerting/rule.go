// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

// Package alerting evaluates log alert rules. ClickHouse has no alerting of its own.
package alerting

import (
	"fmt"
	"strings"
	"time"
)

// minDuration is the shortest window and interval a rule can have.
const minDuration = time.Minute

// Rule alerts when the number of matching log records in a window meets a condition.
type Rule struct {
	ID             string
	Namespace      string
	Name           string
	ProjectUID     string
	EnvironmentUID string
	ComponentUID   string
	// ReleaseLineUID restricts the rule to a release line instead of the component's main line.
	ReleaseLineUID string
	// Query is the text a record's message must contain.
	Query     string
	Operator  string
	Threshold float64
	Window    string
	Interval  string
	Enabled   bool
	UpdatedAt time.Time
}

// Validate reports why a rule cannot be evaluated, or nil.
func (r Rule) Validate() error {
	if strings.TrimSpace(r.Name) == "" || strings.TrimSpace(r.Namespace) == "" {
		return fmt.Errorf("metadata.name and metadata.namespace are required")
	}
	if r.Query == "" {
		return fmt.Errorf("source.query is required")
	}
	if _, err := r.met(0); err != nil {
		return err
	}
	if _, err := parseDuration("condition.window", r.Window); err != nil {
		return err
	}
	_, err := parseDuration("condition.interval", r.Interval)
	return err
}

// met reports whether a count meets the rule's condition.
func (r Rule) met(count uint64) (bool, error) {
	value := float64(count)
	switch r.Operator {
	case "gt":
		return value > r.Threshold, nil
	case "gte":
		return value >= r.Threshold, nil
	case "lt":
		return value < r.Threshold, nil
	case "lte":
		return value <= r.Threshold, nil
	case "eq":
		return value == r.Threshold, nil
	case "neq":
		return value != r.Threshold, nil
	default:
		return false, fmt.Errorf("condition.operator %q must be one of gt, gte, lt, lte, eq, neq", r.Operator)
	}
}

func parseDuration(field, value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s %q is not a duration such as 5m or 1h", field, value)
	}
	if d < minDuration {
		return 0, fmt.Errorf("%s %q must be at least %s", field, value, minDuration)
	}
	return d, nil
}

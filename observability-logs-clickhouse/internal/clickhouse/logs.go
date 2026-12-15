// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// Pod labels the adapter reads.
const (
	LabelNamespace               = "openchoreo.dev/namespace"
	LabelProject                 = "openchoreo.dev/project"
	LabelProjectUID              = "openchoreo.dev/project-uid"
	LabelEnvironment             = "openchoreo.dev/environment"
	LabelEnvironmentUID          = "openchoreo.dev/environment-uid"
	LabelComponent               = "openchoreo.dev/component"
	LabelComponentUID            = "openchoreo.dev/component-uid"
	LabelReleaseLine             = "openchoreo.dev/release-line"
	LabelReleaseLineUID          = "openchoreo.dev/release-line-uid"
	LabelReleaseLineComponentUID = "openchoreo.dev/release-line-component-uid"
	LabelResource                = "openchoreo.dev/resource"
	LabelResourceUID             = "openchoreo.dev/resource-uid"
	LabelWorkflowRun             = "workflows.argoproj.io/workflow"
)

// workflowNamespacePrefix names the Kubernetes namespace an OpenChoreo namespace's workflows run in.
const workflowNamespacePrefix = "workflows-"

const (
	defaultLimit = 100
	maxLimit     = 1000
)

// LogFilter is the part of a query that is the same for every scope.
type LogFilter struct {
	StartTime    time.Time
	EndTime      time.Time
	SearchPhrase string
	Levels       []string
	Limit        int
	Ascending    bool
}

// ComponentScope selects the logs of components.
type ComponentScope struct {
	Namespace       string
	ProjectUID      string
	EnvironmentUID  string
	ComponentUID    string
	ReleaseLineUID  string
	AllReleaseLines bool
}

// WorkflowScope selects the logs of workflow runs.
type WorkflowScope struct {
	Namespace string
	RunName   string
}

// ResourceScope selects the logs of one Resource in one environment.
type ResourceScope struct {
	Namespace      string
	ProjectUID     string
	EnvironmentUID string
	ResourceUID    string
}

// PlatformScope selects logs by Kubernetes coordinates.
type PlatformScope struct {
	ClusterInstances []string
	Namespaces       []string
	PodNames         []string
	ContainerNames   []string
	Labels           map[string]string
}

// LogRecord is one stored log line.
type LogRecord struct {
	Timestamp       time.Time
	Body            string
	Level           string
	ClusterInstance string
	PodNamespace    string
	PodName         string
	ContainerName   string
	Attributes      map[string]string
}

// Label returns a pod label of the record, or "".
func (r *LogRecord) Label(key string) string { return r.Attributes[AttrPodLabelPrefix+key] }

// Labels returns every pod label of the record.
func (r *LogRecord) Labels() map[string]string {
	labels := make(map[string]string)
	for key, value := range r.Attributes {
		if label, ok := strings.CutPrefix(key, AttrPodLabelPrefix); ok {
			labels[label] = value
		}
	}
	return labels
}

// ContainerImage returns the image of the record's container with its tag, or "".
func (r *LogRecord) ContainerImage() string {
	image := r.Attributes[attrContainerImage]
	var tags []string
	if err := json.Unmarshal([]byte(r.Attributes[attrContainerImageTags]), &tags); err != nil || image == "" || len(tags) == 0 {
		return image
	}
	return image + ":" + tags[0]
}

// LogsResult is a page of logs. Total counts every match, not only the page.
type LogsResult struct {
	Records []LogRecord
	Total   int
	Took    time.Duration
}

// ComponentLogs queries the logs of components.
func (c *Client) ComponentLogs(ctx context.Context, scope ComponentScope, filter LogFilter) (*LogsResult, error) {
	if scope.Namespace == "" {
		return nil, fmt.Errorf("namespace is required")
	}
	var conds conditions
	conds.equal("Namespace", scope.Namespace)
	conds.equal("ProjectUid", scope.ProjectUID)
	conds.equal("EnvironmentUid", scope.EnvironmentUID)
	conds.releaseLines(scope.ComponentUID, scope.ReleaseLineUID, scope.AllReleaseLines)
	return c.queryLogs(ctx, conds, filter)
}

// WorkflowLogs queries the logs of workflow runs.
func (c *Client) WorkflowLogs(ctx context.Context, scope WorkflowScope, filter LogFilter) (*LogsResult, error) {
	if scope.Namespace == "" {
		return nil, fmt.Errorf("namespace is required")
	}
	var conds conditions
	conds.equal("PodNamespace", workflowNamespacePrefix+scope.Namespace)
	conds.equal("WorkflowRun", scope.RunName)
	return c.queryLogs(ctx, conds, filter)
}

// ResourceLogs queries the logs of a Resource. Every field of the scope is required.
func (c *Client) ResourceLogs(ctx context.Context, scope ResourceScope, filter LogFilter) (*LogsResult, error) {
	if scope.Namespace == "" || scope.ProjectUID == "" || scope.EnvironmentUID == "" || scope.ResourceUID == "" {
		return nil, fmt.Errorf("namespace, project, environment and resource are required")
	}
	var conds conditions
	conds.equal("Namespace", scope.Namespace)
	conds.equal("ProjectUid", scope.ProjectUID)
	conds.equal("EnvironmentUid", scope.EnvironmentUID)
	conds.equal("ResourceUid", scope.ResourceUID)
	return c.queryLogs(ctx, conds, filter)
}

// PlatformLogs queries logs by Kubernetes coordinates.
func (c *Client) PlatformLogs(ctx context.Context, scope PlatformScope, filter LogFilter) (*LogsResult, error) {
	return c.queryLogs(ctx, scope.conditions(), filter)
}

func (s PlatformScope) conditions() conditions {
	var conds conditions
	conds.in("ClusterInstance", s.ClusterInstances)
	conds.in("PodNamespace", s.Namespaces)
	conds.in("PodName", s.PodNames)
	conds.in("ContainerName", s.ContainerNames)
	conds.labels(s.Labels)
	return conds
}

func (f LogFilter) apply(conds *conditions) {
	conds.within(f.StartTime, f.EndTime)
	conds.in("Level", f.Levels)
	conds.contains(f.SearchPhrase)
}

func (c *Client) queryLogs(ctx context.Context, conds conditions, filter LogFilter) (*LogsResult, error) {
	started := time.Now()
	filter.apply(&conds)

	direction := "DESC"
	if filter.Ascending {
		direction = "ASC"
	}
	sql := "SELECT Timestamp, Body, Level, ClusterInstance, PodNamespace, PodName, ContainerName, ResourceAttributes FROM " +
		c.logsTableRef() + conds.where() +
		" ORDER BY Timestamp " + direction + " LIMIT " + strconv.Itoa(clampLimit(filter.Limit))
	c.logger.Debug("Querying logs", slog.String("sql", sql))

	rows, err := c.conn.Query(ctx, sql, conds.args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query logs: %w", err)
	}
	defer rows.Close()

	result := &LogsResult{Records: []LogRecord{}}
	for rows.Next() {
		var r LogRecord
		if err := rows.Scan(&r.Timestamp, &r.Body, &r.Level, &r.ClusterInstance, &r.PodNamespace,
			&r.PodName, &r.ContainerName, &r.Attributes); err != nil {
			return nil, fmt.Errorf("failed to read a log record: %w", err)
		}
		r.Timestamp = r.Timestamp.UTC()
		result.Records = append(result.Records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read logs: %w", err)
	}

	total, err := c.countLogs(ctx, conds)
	if err != nil {
		return nil, err
	}
	result.Total = int(total)
	result.Took = time.Since(started)
	return result, nil
}

func (c *Client) countLogs(ctx context.Context, conds conditions) (uint64, error) {
	var total uint64
	if err := c.conn.QueryRow(ctx, "SELECT count() FROM "+c.logsTableRef()+conds.where(), conds.args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("failed to count logs: %w", err)
	}
	return total, nil
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	return min(limit, maxLimit)
}

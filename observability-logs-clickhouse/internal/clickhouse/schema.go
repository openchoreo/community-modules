// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// AttrPodLabelPrefix prefixes a pod label key in ResourceAttributes. The collector config in the
// Helm chart writes the labels under it, so the two must stay in step.
const AttrPodLabelPrefix = "k8s.pod.label."

// MaxRetentionDays bounds the retention. The TTL is a DateTime, which ends in 2106. A longer retention
// could pass that and wrap around, and ClickHouse would then delete the records as expired.
const MaxRetentionDays = 3650

// Resource attributes that are read from a record without a column of their own.
const (
	AttrPodIP          = "k8s.pod.ip"
	AttrNodeName       = "k8s.node.name"
	attrContainerImage = "container.image.name"
	// attrContainerImageTags is a list, which the exporter stores as JSON.
	attrContainerImageTags = "container.image.tags"
)

// labelExpr is the SQL expression for a pod label of a record.
func labelExpr(key string) string {
	return "ResourceAttributes['" + AttrPodLabelPrefix + key + "']"
}

// levelExpr classifies a record once, at insert. The filter and the level in a response both read
// the resulting column, so they cannot disagree. A severity set by the collector wins; otherwise the
// first marker found in the message decides, in the order the other logs modules use.
const levelExpr = `multiIf(
        upper(SeverityText) = 'WARNING', 'WARN',
        SeverityText != '', upper(SeverityText),
        positionCaseInsensitive(Body, 'error') > 0, 'ERROR',
        positionCaseInsensitive(Body, 'fatal') > 0, 'FATAL',
        positionCaseInsensitive(Body, 'severe') > 0, 'SEVERE',
        positionCaseInsensitive(Body, 'warn') > 0, 'WARN',
        positionCaseInsensitive(Body, 'info') > 0, 'INFO',
        positionCaseInsensitive(Body, 'debug') > 0, 'DEBUG',
        'INFO')`

// logsTableDDL creates the logs table.
//
// The first block is the layout the OpenTelemetry Collector's ClickHouse exporter inserts into, so
// the exporter runs with create_schema off and ClickStack can read the table. The MATERIALIZED
// columns are what the adapter filters on. Inserts name their columns, so the extra ones are filled
// in by ClickHouse.
func logsTableDDL(database, table string, retentionDays int) string {
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.%s (
    Timestamp DateTime64(9) CODEC(Delta(8), ZSTD(1)),
    TraceId String CODEC(ZSTD(1)),
    SpanId String CODEC(ZSTD(1)),
    TraceFlags UInt8,
    SeverityText LowCardinality(String) CODEC(ZSTD(1)),
    SeverityNumber UInt8,
    ServiceName LowCardinality(String) CODEC(ZSTD(1)),
    Body String CODEC(ZSTD(1)),
    ResourceSchemaUrl LowCardinality(String) CODEC(ZSTD(1)),
    ResourceAttributes Map(LowCardinality(String), String) CODEC(ZSTD(1)),
    ScopeSchemaUrl LowCardinality(String) CODEC(ZSTD(1)),
    ScopeName String CODEC(ZSTD(1)),
    ScopeVersion LowCardinality(String) CODEC(ZSTD(1)),
    ScopeAttributes Map(LowCardinality(String), String) CODEC(ZSTD(1)),
    LogAttributes Map(LowCardinality(String), String) CODEC(ZSTD(1)),
    EventName String CODEC(ZSTD(1)),

    Level LowCardinality(String) MATERIALIZED %s,
    ClusterInstance LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.cluster.name'],
    PodNamespace LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.namespace.name'],
    PodName String MATERIALIZED ResourceAttributes['k8s.pod.name'] CODEC(ZSTD(1)),
    ContainerName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.container.name'],
    Namespace LowCardinality(String) MATERIALIZED %s,
    ProjectUid LowCardinality(String) MATERIALIZED %s,
    EnvironmentUid LowCardinality(String) MATERIALIZED %s,
    ComponentUid LowCardinality(String) MATERIALIZED %s,
    ReleaseLineUid LowCardinality(String) MATERIALIZED %s,
    ReleaseLineComponentUid LowCardinality(String) MATERIALIZED %s,
    ResourceUid LowCardinality(String) MATERIALIZED %s,
    WorkflowRun String MATERIALIZED %s CODEC(ZSTD(1)),

    INDEX idx_trace_id TraceId TYPE bloom_filter(0.001) GRANULARITY 1,
    INDEX idx_pod_name PodName TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_workflow_run WorkflowRun TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_value mapValues(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_body Body TYPE ngrambf_v1(4, 65536, 2, 0) GRANULARITY 1
) ENGINE = MergeTree
PARTITION BY toDate(Timestamp)
ORDER BY (toStartOfHour(Timestamp), Namespace, ComponentUid, PodNamespace, Timestamp)
TTL %s
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 1`,
		quoteIdentifier(database), quoteIdentifier(table), levelExpr,
		labelExpr(LabelNamespace), labelExpr(LabelProjectUID), labelExpr(LabelEnvironmentUID),
		labelExpr(LabelComponentUID), labelExpr(LabelReleaseLineUID), labelExpr(LabelReleaseLineComponentUID),
		labelExpr(LabelResourceUID), labelExpr(LabelWorkflowRun),
		retentionTTL(retentionDays))
}

// retentionTTL is spelled the way ClickHouse prints it back, so Setup can tell whether a table
// already has it.
func retentionTTL(days int) string {
	return fmt.Sprintf("toDateTime(Timestamp) + toIntervalDay(%d)", days)
}

// alertRulesTableDDL creates the table the alert rules live in. ClickHouse has no updates cheap
// enough to prefer over inserting a new version, so each change is a row and a delete is a tombstone.
func alertRulesTableDDL(database, table string) string {
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.%s (
    Namespace String,
    Name String,
    ID String,
    ProjectUid String,
    EnvironmentUid String,
    ComponentUid String,
    ReleaseLineUid String,
    Query String,
    Operator LowCardinality(String),
    Threshold Float64,
    Window String,
    Interval String,
    Enabled Bool,
    Deleted Bool,
    UpdatedAt DateTime64(9)
) ENGINE = ReplacingMergeTree(UpdatedAt)
ORDER BY (Namespace, Name)`, quoteIdentifier(database), quoteIdentifier(table))
}

// Setup creates the database and tables, and applies the retention to a logs table that exists
// already. It is safe to run again.
func (c *Client) Setup(ctx context.Context, retentionDays int) error {
	if retentionDays < 1 || retentionDays > MaxRetentionDays {
		return fmt.Errorf("the logs retention must be from 1 to %d days, got %d", MaxRetentionDays, retentionDays)
	}
	statements := []string{
		"CREATE DATABASE IF NOT EXISTS " + quoteIdentifier(c.database),
		logsTableDDL(c.database, c.logsTable, retentionDays),
		alertRulesTableDDL(c.database, c.alertRulesTable),
	}
	for _, statement := range statements {
		if err := c.conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("failed to run %q: %w", firstLine(statement), err)
		}
	}

	var engine string
	if err := c.conn.QueryRow(ctx,
		"SELECT engine_full FROM system.tables WHERE database = {database:String} AND name = {name:String}",
		named("database", c.database), named("name", c.logsTable),
	).Scan(&engine); err != nil {
		return fmt.Errorf("failed to read the logs table definition: %w", err)
	}
	// Changing the TTL rewrites every part's TTL, so only do it when the retention changed.
	if ttl := retentionTTL(retentionDays); !strings.Contains(engine, ttl) {
		c.logger.Info("Changing the logs retention", slog.Int("days", retentionDays))
		if err := c.conn.Exec(ctx, "ALTER TABLE "+c.logsTableRef()+" MODIFY TTL "+ttl); err != nil {
			return fmt.Errorf("failed to change the logs retention: %w", err)
		}
	}
	return nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

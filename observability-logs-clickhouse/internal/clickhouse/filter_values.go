// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// platformFilterColumns maps a listable platform logs filter to its column.
var platformFilterColumns = map[string]string{
	"clusterInstance": "ClusterInstance",
	"namespace":       "PodNamespace",
	"podName":         "PodName",
	"containerName":   "ContainerName",
}

// IsPlatformFilter reports whether a filter's values can be listed.
func IsPlatformFilter(filter string) bool {
	_, ok := platformFilterColumns[filter]
	return ok
}

// FilterValue is a value a filter takes and the number of records that have it.
type FilterValue struct {
	Value string
	Count int64
}

// FilterValuesResult lists the busiest values. Total counts every distinct value.
type FilterValuesResult struct {
	Values []FilterValue
	Total  int64
	Took   time.Duration
}

// without drops the selections of one filter. Values are listed without it, or a caller would only be
// offered what is already selected.
func (s PlatformScope) without(filter string) PlatformScope {
	switch filter {
	case "clusterInstance":
		s.ClusterInstances = nil
	case "namespace":
		s.Namespaces = nil
	case "podName":
		s.PodNames = nil
	case "containerName":
		s.ContainerNames = nil
	}
	return s
}

// PlatformFilterValues lists the values one filter takes under the rest of the query.
func (c *Client) PlatformFilterValues(
	ctx context.Context, scope PlatformScope, filter LogFilter, name, valueSearch string, maxValues int,
) (*FilterValuesResult, error) {
	column, ok := platformFilterColumns[name]
	if !ok {
		return nil, fmt.Errorf("filter %q cannot be listed", name)
	}
	started := time.Now()

	conds := scope.without(name).conditions()
	filter.apply(&conds)
	conds.add(column + " != ''")
	if valueSearch != "" {
		conds.add("positionCaseInsensitiveUTF8(" + column + ", " + conds.param("String", valueSearch) + ") > 0")
	}

	// The window function runs before LIMIT, so it counts every distinct value.
	sql := "SELECT toString(" + column + ") AS value, count() AS records, count() OVER () AS distinct_values FROM " +
		c.logsTableRef() + conds.where() +
		" GROUP BY value ORDER BY records DESC, value ASC LIMIT " + strconv.Itoa(clampLimit(maxValues))

	rows, err := c.conn.Query(ctx, sql, conds.args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query filter values: %w", err)
	}
	defer rows.Close()

	result := &FilterValuesResult{Values: []FilterValue{}}
	for rows.Next() {
		var value string
		var count, total uint64
		if err := rows.Scan(&value, &count, &total); err != nil {
			return nil, fmt.Errorf("failed to read a filter value: %w", err)
		}
		result.Values = append(result.Values, FilterValue{Value: value, Count: int64(count)})
		result.Total = int64(total)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read filter values: %w", err)
	}
	result.Took = time.Since(started)
	return result, nil
}

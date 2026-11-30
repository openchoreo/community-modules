// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package opensearch

import "testing"

func TestResourceQueriesRequireEveryID(t *testing.T) {
	qb := NewQueryBuilder("prefix-")
	full := ResourceLogsQueryParams{
		StartTime:     "2026-11-16T10:00:00Z",
		EndTime:       "2026-11-16T11:00:00Z",
		NamespaceName: "default",
		ProjectID:     "project-uid",
		ResourceID:    "resource-uid",
		EnvironmentID: "environment-uid",
	}

	for name, edit := range map[string]func(*ResourceLogsQueryParams){
		"namespace":   func(p *ResourceLogsQueryParams) { p.NamespaceName = "" },
		"project":     func(p *ResourceLogsQueryParams) { p.ProjectID = "" },
		"resource":    func(p *ResourceLogsQueryParams) { p.ResourceID = "" },
		"environment": func(p *ResourceLogsQueryParams) { p.EnvironmentID = "" },
		"start time":  func(p *ResourceLogsQueryParams) { p.StartTime = "" },
	} {
		t.Run(name, func(t *testing.T) {
			params := full
			edit(&params)
			if _, err := qb.BuildResourceLogsQuery(params); err == nil {
				t.Errorf("logs query without %s: expected an error", name)
			}
			if _, err := qb.BuildResourceEventsQuery(ResourceEventsQueryParams{
				StartTime: params.StartTime, EndTime: params.EndTime, NamespaceName: params.NamespaceName,
				ProjectID: params.ProjectID, ResourceID: params.ResourceID, EnvironmentID: params.EnvironmentID,
			}); err == nil {
				t.Errorf("events query without %s: expected an error", name)
			}
		})
	}
}

func TestBuildResourceLogsQuery_Defaults(t *testing.T) {
	query, err := NewQueryBuilder("prefix-").BuildResourceLogsQuery(ResourceLogsQueryParams{
		StartTime:     "2026-11-16T10:00:00Z",
		EndTime:       "2026-11-16T11:00:00Z",
		NamespaceName: "default",
		ProjectID:     "project-uid",
		ResourceID:    "resource-uid",
		EnvironmentID: "environment-uid",
		LogLevels:     []string{"ERROR"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if query["size"] != 100 {
		t.Errorf("expected default size 100, got %v", query["size"])
	}
	if query["track_total_hits"] != 1000 {
		t.Errorf("expected the total to be counted to 1000, the contract's cap, got %v", query["track_total_hits"])
	}
	sort := query["sort"].([]map[string]interface{})
	if order := sort[0]["@timestamp"].(map[string]interface{})["order"]; order != "desc" {
		t.Errorf("expected default sort desc, got %v", order)
	}
	// time range, 4 scope terms, and the log level filter
	if must := query["query"].(map[string]interface{})["bool"].(map[string]interface{})["must"].([]map[string]interface{}); len(must) != 6 {
		t.Errorf("expected 6 must conditions, got %d: %v", len(must), must)
	}
}

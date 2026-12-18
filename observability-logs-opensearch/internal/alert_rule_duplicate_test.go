// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/openriti-platform/ecosystem-modules/observability-logs-opensearch/internal/api/gen"
	osearch "github.com/openriti-platform/ecosystem-modules/observability-logs-opensearch/internal/opensearch"
)

// addDuplicateMonitor adds a second monitor of the namespace's rule under its current name, the way
// two overlapping creates of the same rule leave it.
func addDuplicateMonitor(t *testing.T, f *fakeAlerting, namespace string) {
	t.Helper()
	req := ruleRequest(namespace, "duplicate")
	body, err := osearch.NewQueryBuilder("logs-").BuildLogAlertingRuleMonitorBody(toAlertingRuleRequest(&req))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.add(body)
}

func deleteRule(t *testing.T, h *LogsHandler, namespace string) {
	t.Helper()
	resp, err := h.DeleteAlertRule(context.Background(), gen.DeleteAlertRuleRequestObject{
		RuleName: sharedRuleName, Params: gen.DeleteAlertRuleParams{Namespace: &namespace},
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok := resp.(gen.DeleteAlertRule200JSONResponse); !ok {
		t.Fatalf("expected 200, got %T", resp)
	}
}

func updateRule(t *testing.T, h *LogsHandler, req gen.AlertRuleRequest) {
	t.Helper()
	resp, err := h.UpdateAlertRule(context.Background(), gen.UpdateAlertRuleRequestObject{
		RuleName: sharedRuleName, Params: gen.UpdateAlertRuleParams{Namespace: &req.Metadata.Namespace}, Body: &req,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, ok := resp.(gen.UpdateAlertRule200JSONResponse); !ok {
		t.Fatalf("expected 200, got %T", resp)
	}
}

// A monitor that outlives its rule keeps evaluating the query and calling the webhook, so deleting a
// rule has to remove every monitor it has, not only the first one found.
func TestDeleteAlertRule_RemovesEveryMonitorOfTheRule(t *testing.T) {
	h, f := newNamespaceTestHandler(t)
	mustCreateRule(t, h, ruleRequest("tenant-a", "timeout"))
	addDuplicateMonitor(t, f, "tenant-a")
	mustCreateRule(t, h, ruleRequest("tenant-b", "panic"))

	deleteRule(t, h, "tenant-a")

	if names := f.names(); len(names) != 1 || names[0] != "tenant-b/"+sharedRuleName {
		t.Fatalf("expected only tenant-b's monitor to remain, got %v", names)
	}
}

// Two monitors of one rule send every alert twice, and updating only one of them leaves the other
// evaluating the old query. An update has to leave the rule with a single, updated monitor.
func TestUpdateAlertRule_CollapsesDuplicateMonitors(t *testing.T) {
	h, f := newNamespaceTestHandler(t)
	mustCreateRule(t, h, ruleRequest("tenant-a", "timeout"))
	addDuplicateMonitor(t, f, "tenant-a")

	updateRule(t, h, ruleRequest("tenant-a", "oom"))

	names := f.names()
	if len(names) != 1 || names[0] != "tenant-a/"+sharedRuleName {
		t.Fatalf("expected a single monitor of the rule, got %v", names)
	}
	if query := monitorQuery(f.monitorNamed(names[0])); !strings.Contains(query, "oom") {
		t.Fatalf("expected the remaining monitor to hold the updated query, got %s", query)
	}
}

// Duplicates made before monitors carried the namespace in their name are all legacy monitors.
// Migrating the rule has to replace all of them, or the ones left would keep firing next to the new
// monitor.
func TestUpdateAlertRule_ReplacesEveryLegacyMonitorOfTheRule(t *testing.T) {
	h, f := newNamespaceTestHandler(t)
	addLegacyMonitor(t, f, "tenant-a")
	addLegacyMonitor(t, f, "tenant-a")
	addLegacyMonitor(t, f, "tenant-b")

	updateRule(t, h, ruleRequest("tenant-a", "oom"))

	counts := map[string]int{}
	for _, name := range f.names() {
		counts[name]++
	}
	if len(counts) != 2 || counts["tenant-a/"+sharedRuleName] != 1 || counts[sharedRuleName] != 1 {
		t.Fatalf("expected tenant-a's new monitor and tenant-b's legacy monitor, got %v", counts)
	}
}

func TestDeleteAlertRule_RemovesEveryLegacyMonitorOfTheRule(t *testing.T) {
	h, f := newNamespaceTestHandler(t)
	addLegacyMonitor(t, f, "tenant-a")
	addLegacyMonitor(t, f, "tenant-a")
	addLegacyMonitor(t, f, "tenant-b")

	deleteRule(t, h, "tenant-a")

	names := f.names()
	if len(names) != 1 {
		t.Fatalf("expected only tenant-b's legacy monitor to remain, got %v", names)
	}
	if ns, _ := ruleIdentity(f.monitorNamed(names[0])); ns != "tenant-b" {
		t.Fatalf("expected the remaining monitor to be tenant-b's, got one of %q", ns)
	}
}

// Search hits of the same name come back in no fixed order. An update keeps the first monitor the
// lookup returns and deletes the rest, so if that order followed the search, two concurrent updates
// could each delete the monitor the other kept and leave the rule with none. The lookup therefore
// has to return the same order whatever order the search returns.
func TestFindRuleMonitors_OrderDoesNotFollowTheSearchOrder(t *testing.T) {
	current := "tenant-a/" + sharedRuleName
	for _, searchOrder := range [][]string{
		{"monitor-a", "monitor-b", "monitor-c"},
		{"monitor-c", "monitor-a", "monitor-b"},
		{"monitor-b", "monitor-c", "monitor-a"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var q struct {
				Query struct {
					Bool struct {
						Should []map[string]map[string]string `json:"should"`
					} `json:"bool"`
				} `json:"query"`
			}
			_ = json.NewDecoder(r.Body).Decode(&q)
			hits := []map[string]interface{}{}
			if q.Query.Bool.Should[1]["match_phrase"]["monitor.name"] == current {
				for _, id := range searchOrder {
					hits = append(hits, map[string]interface{}{"_id": id, "_source": map[string]interface{}{"name": current}})
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"hits": map[string]interface{}{"total": map[string]interface{}{"value": len(hits)}, "hits": hits},
			})
		}))
		h := NewLogsHandler(newTestOSClient(t, server.URL), osearch.NewQueryBuilder("logs-"), nil, nil, nil, testLogger())

		monitors, err := h.findRuleMonitors(context.Background(), "tenant-a", sharedRuleName)
		server.Close()
		if err != nil {
			t.Fatalf("find: %v", err)
		}
		var ids []string
		for _, m := range monitors {
			ids = append(ids, m.id)
		}
		if want := []string{"monitor-a", "monitor-b", "monitor-c"}; !slices.Equal(ids, want) {
			t.Fatalf("search order %v: expected %v, got %v", searchOrder, want, ids)
		}
	}
}

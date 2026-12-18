// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/alerting"
)

// The tests in this file need a ClickHouse server and are skipped without one. See "make
// integration-test". Each test creates a database of its own and drops it.

var base = time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)

func newTestClient(t *testing.T) *Client {
	t.Helper()
	endpoint := os.Getenv("CLICKHOUSE_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("CLICKHOUSE_TEST_ENDPOINT is not set")
	}
	username := os.Getenv("CLICKHOUSE_TEST_USERNAME")
	if username == "" {
		username = "default"
	}
	client, err := NewClient(Options{
		Endpoint:        endpoint,
		Username:        username,
		Password:        os.Getenv("CLICKHOUSE_TEST_PASSWORD"),
		Database:        fmt.Sprintf("openchoreo_test_%d", time.Now().UnixNano()),
		LogsTable:       "otel_logs",
		AlertRulesTable: "log_alert_rules",
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+quoteIdentifier(client.database)); err != nil {
			t.Errorf("failed to drop the test database: %v", err)
		}
		client.Close()
	})
	// The test records are old, so the retention has to be long enough to keep them.
	if err := client.Setup(t.Context(), MaxRetentionDays); err != nil {
		t.Fatal(err)
	}
	return client
}

type testRecord struct {
	at       time.Time
	body     string
	severity string
	attrs    map[string]string
}

func labels(kv ...string) map[string]string {
	attrs := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		attrs[AttrPodLabelPrefix+kv[i]] = kv[i+1]
	}
	return attrs
}

func with(attrs map[string]string, kv ...string) map[string]string {
	attrs = maps.Clone(attrs)
	for i := 0; i < len(kv); i += 2 {
		attrs[kv[i]] = kv[i+1]
	}
	return attrs
}

// insert writes records naming the same columns as the collector's exporter.
func insert(t *testing.T, c *Client, records ...testRecord) {
	t.Helper()
	batch, err := c.conn.PrepareBatch(t.Context(), "INSERT INTO "+c.logsTableRef()+
		" (Timestamp, SeverityText, Body, ResourceAttributes)")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if err := batch.Append(r.at, r.severity, r.body, r.attrs); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
}

func window() LogFilter {
	return LogFilter{StartTime: base, EndTime: base.Add(time.Hour)}
}

func bodies(t *testing.T, result *LogsResult, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(result.Records))
	for i, r := range result.Records {
		got[i] = r.Body
	}
	return got
}

func TestIntegrationComponentLogs(t *testing.T) {
	c := newTestClient(t)
	main := labels(LabelNamespace, "acme", LabelProjectUID, "p1", LabelEnvironmentUID, "e1", LabelComponentUID, "c1")
	line := labels(LabelNamespace, "acme", LabelProjectUID, "p1", LabelEnvironmentUID, "e1",
		LabelReleaseLineUID, "l1", LabelReleaseLineComponentUID, "c1")
	insert(t, c,
		testRecord{at: base, body: "first", attrs: with(main, "k8s.pod.name", "api-0")},
		testRecord{at: base.Add(time.Nanosecond), body: "second", attrs: main},
		testRecord{at: base.Add(time.Minute), body: "line", attrs: line},
		testRecord{at: base.Add(time.Hour), body: "past the end", attrs: main},
		testRecord{at: base.Add(time.Minute), body: "other tenant", attrs: with(main, AttrPodLabelPrefix+LabelNamespace, "other")},
	)

	for _, tt := range []struct {
		name  string
		scope ComponentScope
		want  []string
	}{
		{"namespace", ComponentScope{Namespace: "acme"}, []string{"line", "second", "first"}},
		{"main line", ComponentScope{Namespace: "acme", ComponentUID: "c1"}, []string{"second", "first"}},
		{"every line", ComponentScope{Namespace: "acme", ComponentUID: "c1", AllReleaseLines: true}, []string{"line", "second", "first"}},
		{"one line", ComponentScope{Namespace: "acme", ComponentUID: "c1", ReleaseLineUID: "l1"}, []string{"line"}},
		{"other project", ComponentScope{Namespace: "acme", ProjectUID: "p2"}, []string{}},
		{"other environment", ComponentScope{Namespace: "acme", EnvironmentUID: "e2"}, []string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := c.ComponentLogs(t.Context(), tt.scope, window())
			if got := bodies(t, result, err); !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("total counts past the limit", func(t *testing.T) {
		filter := window()
		filter.Limit, filter.Ascending = 1, true
		result, err := c.ComponentLogs(t.Context(), ComponentScope{Namespace: "acme"}, filter)
		if got := bodies(t, result, err); !slices.Equal(got, []string{"first"}) || result.Total != 3 {
			t.Fatalf("got %q with total %d, want [first] with total 3", got, result.Total)
		}
		r := result.Records[0]
		if !r.Timestamp.Equal(base) || r.PodName != "api-0" || r.Label(LabelComponentUID) != "c1" {
			t.Errorf("unexpected record: %+v", r)
		}
	})

	if _, err := c.ComponentLogs(t.Context(), ComponentScope{}, window()); err == nil {
		t.Error("a scope without a namespace must be refused")
	}
}

func TestIntegrationSearchIsLiteral(t *testing.T) {
	c := newTestClient(t)
	attrs := labels(LabelNamespace, "acme")
	messages := []string{"100% done", "100 done", "snake_case", "snakeXcase", `C:\temp`, "it's {p0:String}", "tab\there", "日本語ログ"}
	for i, body := range messages {
		insert(t, c, testRecord{at: base.Add(time.Duration(i) * time.Second), body: body, attrs: attrs})
	}
	for phrase, want := range map[string]string{
		"100%": "100% done", "snake_": "snake_case", `:\t`: `C:\temp`, "it's {p0": "it's {p0:String}", "tab\t": "tab\there", "本語": "日本語ログ",
	} {
		filter := window()
		filter.SearchPhrase = phrase
		result, err := c.ComponentLogs(t.Context(), ComponentScope{Namespace: "acme"}, filter)
		if got := bodies(t, result, err); !slices.Equal(got, []string{want}) {
			t.Errorf("search %q: got %q, want [%q]", phrase, got, want)
		}
	}
}

func TestIntegrationLevels(t *testing.T) {
	c := newTestClient(t)
	attrs := labels(LabelNamespace, "acme")
	cases := []struct{ severity, body, want string }{
		{"", "ERROR: boom", "ERROR"},
		{"", "INFO: retrying after error", "ERROR"},
		{"", "Warning: slow", "WARN"},
		{"", "debug trace", "DEBUG"},
		{"", "plain line", "INFO"},
		{"", "fatal crash", "FATAL"},
		{"warning", "an error in the text", "WARN"},
		{"debug", "an error in the text", "DEBUG"},
	}
	for i, tc := range cases {
		insert(t, c, testRecord{at: base.Add(time.Duration(i) * time.Second), body: tc.body, severity: tc.severity, attrs: attrs})
	}

	filter := window()
	filter.Ascending = true
	result, err := c.ComponentLogs(t.Context(), ComponentScope{Namespace: "acme"}, filter)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range result.Records {
		if r.Level != cases[i].want {
			t.Errorf("%q with severity %q: level %s, want %s", r.Body, cases[i].severity, r.Level, cases[i].want)
		}
	}

	filter.Levels = []string{"WARN", "DEBUG"}
	result, err = c.ComponentLogs(t.Context(), ComponentScope{Namespace: "acme"}, filter)
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 4 {
		t.Errorf("WARN or DEBUG matched %d records, want 4", result.Total)
	}
}

func TestIntegrationWorkflowAndResourceLogs(t *testing.T) {
	c := newTestClient(t)
	insert(t, c,
		testRecord{at: base, body: "run 1", attrs: with(labels(LabelWorkflowRun, "run-1"), "k8s.namespace.name", "workflows-acme")},
		testRecord{at: base, body: "run 2", attrs: with(labels(LabelWorkflowRun, "run-2"), "k8s.namespace.name", "workflows-acme")},
		testRecord{at: base, body: "same run elsewhere", attrs: with(labels(LabelWorkflowRun, "run-1"), "k8s.namespace.name", "workflows-other")},
		testRecord{at: base, body: "database", attrs: labels(LabelNamespace, "acme", LabelProjectUID, "p1", LabelEnvironmentUID, "e1", LabelResourceUID, "r1")},
		testRecord{at: base, body: "database in another environment", attrs: labels(LabelNamespace, "acme", LabelProjectUID, "p1", LabelEnvironmentUID, "e2", LabelResourceUID, "r1")},
	)

	result, err := c.WorkflowLogs(t.Context(), WorkflowScope{Namespace: "acme", RunName: "run-1"}, window())
	if got := bodies(t, result, err); !slices.Equal(got, []string{"run 1"}) {
		t.Errorf("workflow logs: got %q", got)
	}

	scope := ResourceScope{Namespace: "acme", ProjectUID: "p1", EnvironmentUID: "e1", ResourceUID: "r1"}
	result, err = c.ResourceLogs(t.Context(), scope, window())
	if got := bodies(t, result, err); !slices.Equal(got, []string{"database"}) {
		t.Errorf("resource logs: got %q", got)
	}
	scope.EnvironmentUID = ""
	if _, err := c.ResourceLogs(t.Context(), scope, window()); err == nil {
		t.Error("an incomplete resource scope must be refused")
	}
}

func TestIntegrationPlatformLogs(t *testing.T) {
	c := newTestClient(t)
	pod := func(cluster, namespace, name string, podLabels map[string]string) map[string]string {
		return with(podLabels, "k8s.cluster.name", cluster, "k8s.namespace.name", namespace, "k8s.pod.name", name, "k8s.container.name", "main")
	}
	insert(t, c,
		testRecord{at: base, body: "a", attrs: pod("east", "kube", "dns-1", labels("app", "dns", "empty", ""))},
		testRecord{at: base.Add(1), body: "b", attrs: pod("east", "kube", "dns-2", labels("app", "dns"))},
		testRecord{at: base.Add(2), body: "c", attrs: pod("west", "kube", "dns-1", labels("app", "dns"))},
		testRecord{at: base.Add(3), body: "d", attrs: pod("east", "web", "shop-1", labels("app", "it's"))},
		testRecord{at: base.Add(4), body: "e", attrs: map[string]string{}},
	)

	for _, tt := range []struct {
		name  string
		scope PlatformScope
		want  string
	}{
		{"unfiltered", PlatformScope{}, "edcba"},
		{"fields are ANDed", PlatformScope{ClusterInstances: []string{"east"}, Namespaces: []string{"kube"}}, "ba"},
		{"values are ORed", PlatformScope{PodNames: []string{"shop-1", "dns-2"}}, "db"},
		{"label", PlatformScope{Labels: map[string]string{"app": "it's"}}, "d"},
		{"empty label value needs the label", PlatformScope{Labels: map[string]string{"empty": ""}}, "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := c.PlatformLogs(t.Context(), tt.scope, window())
			if got := strings.Join(bodies(t, result, err), ""); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("filter values", func(t *testing.T) {
		// The selection of podName itself is ignored, the one of clusterInstance is not.
		scope := PlatformScope{ClusterInstances: []string{"east"}, PodNames: []string{"dns-1"}}
		result, err := c.PlatformFilterValues(t.Context(), scope, window(), "podName", "", 2)
		if err != nil {
			t.Fatal(err)
		}
		if want := []FilterValue{{"dns-1", 1}, {"dns-2", 1}}; !slices.Equal(result.Values, want) || result.Total != 3 {
			t.Errorf("got %v of %d, want %v of 3", result.Values, result.Total, want)
		}

		result, err = c.PlatformFilterValues(t.Context(), PlatformScope{}, window(), "podName", "DNS", 100)
		if err != nil {
			t.Fatal(err)
		}
		if want := []FilterValue{{"dns-1", 2}, {"dns-2", 1}}; !slices.Equal(result.Values, want) {
			t.Errorf("searched values: got %v, want %v", result.Values, want)
		}
	})
}

func TestIntegrationAlertRules(t *testing.T) {
	c := newTestClient(t)
	ctx := t.Context()
	rule := alerting.Rule{Namespace: "acme", Name: "errors", EnvironmentUID: "e1", ComponentUID: "c1",
		Query: "50% failed", Operator: "gt", Threshold: 0.5, Window: "5m", Interval: "1m", Enabled: true}

	id, err := c.CreateAlertRule(ctx, rule)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateAlertRule(ctx, rule); !errors.Is(err, ErrRuleExists) {
		t.Errorf("second create: %v, want ErrRuleExists", err)
	}

	other := rule
	other.Namespace = "other"
	if _, err := c.CreateAlertRule(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetAlertRule(ctx, "", "errors"); !errors.Is(err, ErrRuleAmbiguous) {
		t.Errorf("lookup by name alone: %v, want ErrRuleAmbiguous", err)
	}

	rule.Threshold, rule.Enabled = 7, false
	if updated, err := c.UpdateAlertRule(ctx, "acme", "errors", rule); err != nil || updated != id {
		t.Errorf("update: id %q, error %v, want id %q", updated, err, id)
	}
	stored, err := c.GetAlertRule(ctx, "acme", "errors")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Threshold != 7 || stored.Enabled || stored.ID != id || stored.UpdatedAt.IsZero() {
		t.Errorf("unexpected stored rule: %+v", stored)
	}
	enabled, err := c.ListEnabledAlertRules(ctx)
	if err != nil || len(enabled) != 1 || enabled[0].Namespace != "other" {
		t.Errorf("enabled rules: %+v, error %v", enabled, err)
	}

	if _, err := c.DeleteAlertRule(ctx, "acme", "errors"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteAlertRule(ctx, "acme", "errors"); !errors.Is(err, ErrRuleNotFound) {
		t.Errorf("second delete: %v, want ErrRuleNotFound", err)
	}
	if _, err := c.CreateAlertRule(ctx, rule); err != nil {
		t.Errorf("a deleted rule could not be created again: %v", err)
	}

	attrs := labels(LabelEnvironmentUID, "e1", LabelComponentUID, "c1")
	insert(t, c,
		testRecord{at: base, body: "50% failed", attrs: attrs},
		testRecord{at: base.Add(time.Minute), body: "50% failed", attrs: attrs},
		testRecord{at: base, body: "50 failed", attrs: attrs},
		testRecord{at: base, body: "50% failed", attrs: with(attrs, AttrPodLabelPrefix+LabelEnvironmentUID, "e2")},
	)
	if n, err := c.CountAlertMatches(ctx, rule, base, base.Add(time.Minute)); err != nil || n != 1 {
		t.Errorf("matches = %d, error %v, want 1", n, err)
	}
}

// A rule must be changed even if an adapter whose clock was ahead wrote it.
func TestIntegrationAlertRuleClockGoesBack(t *testing.T) {
	c := newTestClient(t)
	ctx := t.Context()
	rule := alerting.Rule{Namespace: "acme", Name: "errors", Query: "old", Operator: "gt", Window: "5m", Interval: "1m", Enabled: true}
	if _, err := c.CreateAlertRule(ctx, rule); err != nil {
		t.Fatal(err)
	}
	ahead := time.Now().UTC().Add(24 * time.Hour)
	if err := c.conn.Exec(ctx, "INSERT INTO "+c.alertRulesTableRef()+" SELECT * REPLACE ({ahead:DateTime64(9)} AS UpdatedAt) FROM "+
		c.alertRulesTableRef(), ch.DateNamed("ahead", ahead, ch.NanoSeconds)); err != nil {
		t.Fatal(err)
	}

	rule.Query = "new"
	if _, err := c.UpdateAlertRule(ctx, "acme", "errors", rule); err != nil {
		t.Fatal(err)
	}
	if stored, err := c.GetAlertRule(ctx, "acme", "errors"); err != nil || stored.Query != "new" || !stored.UpdatedAt.After(ahead) {
		t.Errorf("after the update: %+v, error %v", stored, err)
	}
	if _, err := c.DeleteAlertRule(ctx, "acme", "errors"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetAlertRule(ctx, "acme", "errors"); !errors.Is(err, ErrRuleNotFound) {
		t.Errorf("after the delete: %v, want ErrRuleNotFound", err)
	}
	if _, err := c.CreateAlertRule(ctx, rule); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetAlertRule(ctx, "acme", "errors"); err != nil {
		t.Errorf("after creating it again: %v", err)
	}
}

// lateConn fails the first write to the caller, and keeps it so that it can reach the server later.
type lateConn struct {
	driver.Conn
	late driver.Batch
}

type lateBatch struct{ driver.Batch }

func (lateBatch) Send() error { return errFake }

func (l *lateConn) PrepareBatch(ctx context.Context, sql string, opts ...driver.PrepareBatchOption) (driver.Batch, error) {
	batch, err := l.Conn.PrepareBatch(ctx, sql, opts...)
	if err != nil || l.late != nil {
		return batch, err
	}
	l.late = batch
	return lateBatch{batch}, nil
}

// An update that failed for the caller but is stored after a delete must not bring the rule back.
func TestIntegrationAlertRuleLateUpdate(t *testing.T) {
	c := newTestClient(t)
	ctx := t.Context()
	rule := alerting.Rule{Namespace: "acme", Name: "errors", Query: "old", Operator: "gt", Window: "5m", Interval: "1m", Enabled: true}
	// The stored version is ahead of the clock, or the update and the delete could not get the same one.
	c.lastVersion = time.Now().UTC().Add(24 * time.Hour)
	if _, err := c.CreateAlertRule(ctx, rule); err != nil {
		t.Fatal(err)
	}

	conn := &lateConn{Conn: c.conn}
	c.conn = conn
	if _, err := c.UpdateAlertRule(ctx, "acme", "errors", rule); !errors.Is(err, errFake) {
		t.Fatalf("update: %v, want %v", err, errFake)
	}
	if _, err := c.DeleteAlertRule(ctx, "acme", "errors"); err != nil {
		t.Fatal(err)
	}
	if err := conn.late.Send(); err != nil {
		t.Fatal(err)
	}
	if rule, err := c.GetAlertRule(ctx, "acme", "errors"); !errors.Is(err, ErrRuleNotFound) {
		t.Errorf("after the late update: %+v, error %v, want ErrRuleNotFound", rule, err)
	}
}

func TestIntegrationSetupCanRunAgain(t *testing.T) {
	c := newTestClient(t)
	if err := c.Setup(t.Context(), MaxRetentionDays); err != nil {
		t.Fatal(err)
	}
	if err := c.Setup(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if err := c.Setup(t.Context(), MaxRetentionDays+1); err == nil {
		t.Error("a retention past the limit must be refused")
	}
	var engine string
	if err := c.conn.QueryRow(t.Context(), "SELECT engine_full FROM system.tables WHERE database = {d:String} AND name = 'otel_logs'",
		named("d", c.database)).Scan(&engine); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(engine, retentionTTL(7)) {
		t.Errorf("the retention was not changed: %s", engine)
	}
}

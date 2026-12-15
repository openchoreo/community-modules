// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/alerting"
)

const inWindow = "Timestamp >= <2026-01-15T10:00:00Z> AND Timestamp < <2026-01-15T11:00:00Z>"

func testFilter() LogFilter { return LogFilter{StartTime: base, EndTime: base.Add(time.Hour)} }

func logRow(body any) []any {
	local := base.In(time.FixedZone("elsewhere", 5*3600))
	return []any{local, body, "INFO", "east", "dp-acme", "api-0", "main", map[string]string{AttrPodLabelPrefix + LabelProject: "shop"}}
}

func count(n uint64) fakeResult { return fakeResult{rows: [][]any{{n}}} }

func TestLogQueries(t *testing.T) {
	tests := []struct {
		name  string
		query func(*Client) (*LogsResult, error)
		where string
		tail  string
	}{
		{
			"component", func(c *Client) (*LogsResult, error) {
				return c.ComponentLogs(t.Context(), ComponentScope{Namespace: "acme", ProjectUID: "p", EnvironmentUID: "e", ComponentUID: "c"}, testFilter())
			},
			"Namespace = <acme> AND ProjectUid = <p> AND EnvironmentUid = <e> AND ComponentUid = <c> AND ReleaseLineUid = '' AND " + inWindow,
			" ORDER BY Timestamp DESC LIMIT 100",
		},
		{
			"workflow", func(c *Client) (*LogsResult, error) {
				return c.WorkflowLogs(t.Context(), WorkflowScope{Namespace: "acme", RunName: "run-1"}, testFilter())
			},
			"PodNamespace = <workflows-acme> AND WorkflowRun = <run-1> AND " + inWindow,
			" ORDER BY Timestamp DESC LIMIT 100",
		},
		{
			"resource", func(c *Client) (*LogsResult, error) {
				return c.ResourceLogs(t.Context(), ResourceScope{Namespace: "acme", ProjectUID: "p", EnvironmentUID: "e", ResourceUID: "r"}, testFilter())
			},
			"Namespace = <acme> AND ProjectUid = <p> AND EnvironmentUid = <e> AND ResourceUid = <r> AND " + inWindow,
			" ORDER BY Timestamp DESC LIMIT 100",
		},
		{
			"platform with every filter", func(c *Client) (*LogsResult, error) {
				filter := testFilter()
				filter.Levels, filter.SearchPhrase, filter.Limit, filter.Ascending = []string{"ERROR", "WARN"}, "100%", 5000, true
				return c.PlatformLogs(t.Context(), PlatformScope{
					ClusterInstances: []string{"east"}, Namespaces: []string{"a", "b"}, PodNames: []string{"p"}, ContainerNames: []string{"main"},
				}, filter)
			},
			"ClusterInstance IN <[east]> AND PodNamespace IN <[a b]> AND PodName IN <[p]> AND ContainerName IN <[main]> AND " +
				inWindow + ` AND Level IN <[ERROR WARN]> AND Body LIKE <%100\%%>`,
			" ORDER BY Timestamp ASC LIMIT 1000",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, conn := newFakeClient(fakeResult{rows: [][]any{logRow("hello")}}, count(42))
			result, err := tt.query(client)
			if err != nil {
				t.Fatal(err)
			}
			if result.Total != 42 || len(result.Records) != 1 {
				t.Fatalf("%d records of %d, want 1 of 42", len(result.Records), result.Total)
			}
			r := result.Records[0]
			if r.Body != "hello" || r.PodName != "api-0" || r.Label(LabelProject) != "shop" || r.Labels()[LabelProject] != "shop" {
				t.Errorf("record = %+v", r)
			}
			if r.Timestamp.Location() != time.UTC || !r.Timestamp.Equal(base) {
				t.Errorf("timestamp = %s, want %s in UTC", r.Timestamp, base)
			}

			from := " FROM `openchoreo`.`otel_logs` WHERE " + tt.where
			if len(conn.statements) != 2 || !strings.HasSuffix(conn.statements[0], from+tt.tail) {
				t.Errorf("statements = %q\nwant the first to end in %q", conn.statements, from+tt.tail)
			}
			// The total has to count what the page is taken from.
			if want := "SELECT count()" + from; conn.statements[len(conn.statements)-1] != want {
				t.Errorf("count = %q\nwant    %q", conn.statements[len(conn.statements)-1], want)
			}
		})
	}
}

func TestLogQueriesNeedAScope(t *testing.T) {
	client, conn := newFakeClient()
	_, component := client.ComponentLogs(t.Context(), ComponentScope{ComponentUID: "c"}, testFilter())
	_, workflow := client.WorkflowLogs(t.Context(), WorkflowScope{RunName: "run-1"}, testFilter())
	_, resource := client.ResourceLogs(t.Context(), ResourceScope{Namespace: "acme", ProjectUID: "p", EnvironmentUID: "e"}, testFilter())
	if component == nil || workflow == nil || resource == nil {
		t.Errorf("errors = %v, %v, %v, want three", component, workflow, resource)
	}
	if len(conn.statements) != 0 {
		t.Errorf("an unscoped query was sent: %q", conn.statements)
	}
}

func TestLogQueryFailures(t *testing.T) {
	page := fakeResult{rows: [][]any{logRow("hello")}}
	for name, results := range map[string][]fakeResult{
		"query":       {{err: errFake}},
		"record":      {{rows: [][]any{logRow(errFake)}}},
		"end of page": {{rows: page.rows, end: errFake}},
		"count":       {page, {err: errFake}},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := newFakeClient(results...)
			if result, err := client.PlatformLogs(t.Context(), PlatformScope{}, testFilter()); !errors.Is(err, errFake) || result != nil {
				t.Errorf("result = %v, error = %v, want only the error", result, err)
			}
		})
	}
}

func TestPlatformFilterValues(t *testing.T) {
	client, conn := newFakeClient(fakeResult{rows: [][]any{{"api-0", uint64(7), uint64(12)}, {"api-1", uint64(3), uint64(12)}}})
	scope := PlatformScope{Namespaces: []string{"dp-acme"}, PodNames: []string{"api-0"}}
	result, err := client.PlatformFilterValues(t.Context(), scope, testFilter(), "podName", "API", 2)
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 12 || len(result.Values) != 2 || result.Values[0] != (FilterValue{"api-0", 7}) {
		t.Errorf("result = %+v", result)
	}
	want := " WHERE PodNamespace IN <[dp-acme]> AND " + inWindow + " AND PodName != ''" +
		" AND positionCaseInsensitiveUTF8(PodName, <API>) > 0 GROUP BY value ORDER BY records DESC, value ASC LIMIT 2"
	if !strings.HasSuffix(conn.statements[0], want) {
		t.Errorf("statement = %q\nwant it to end in %q", conn.statements[0], want)
	}
}

func TestPlatformFilterValuesIgnoreOnlyTheirOwnSelection(t *testing.T) {
	scope := PlatformScope{
		ClusterInstances: []string{"x"}, Namespaces: []string{"x"}, PodNames: []string{"x"}, ContainerNames: []string{"x"},
	}
	for filter, column := range platformFilterColumns {
		client, conn := newFakeClient()
		if _, err := client.PlatformFilterValues(t.Context(), scope, testFilter(), filter, "", 0); err != nil {
			t.Fatal(err)
		}
		for _, other := range platformFilterColumns {
			if got := strings.Contains(conn.statements[0], other+" IN "); got != (other != column) {
				t.Errorf("listing %s: filtered on %s = %v", filter, other, got)
			}
		}
	}
}

func TestPlatformFilterValuesFailures(t *testing.T) {
	client, conn := newFakeClient()
	if _, err := client.PlatformFilterValues(t.Context(), PlatformScope{}, testFilter(), "Body", "", 0); err == nil || len(conn.statements) != 0 {
		t.Errorf("error = %v, statements = %q, want an unknown filter refused", err, conn.statements)
	}
	for name, result := range map[string]fakeResult{
		"query": {err: errFake}, "value": {rows: [][]any{{errFake}}}, "end": {end: errFake},
	} {
		client, _ := newFakeClient(result)
		if _, err := client.PlatformFilterValues(t.Context(), PlatformScope{}, testFilter(), "podName", "", 0); !errors.Is(err, errFake) {
			t.Errorf("%s: error = %v, want %v", name, err, errFake)
		}
	}
}

func storedRule(namespace string) []any {
	return []any{namespace, "errors", "id-1", "p", "e", "c", "", "boom", "gt", 3.0, "5m", "1m", true, base}
}

func stored(namespaces ...string) fakeResult {
	var result fakeResult
	for _, namespace := range namespaces {
		result.rows = append(result.rows, storedRule(namespace))
	}
	return result
}

// latest is the answer to the query for the latest version of a rule.
func latest(version time.Time) fakeResult { return fakeResult{rows: [][]any{{version}}} }

func TestGetAlertRule(t *testing.T) {
	client, conn := newFakeClient(stored("acme"), stored(), stored("acme", "other"), fakeResult{err: errFake})
	rule, err := client.GetAlertRule(t.Context(), "acme", "errors")
	if err != nil {
		t.Fatal(err)
	}
	if rule.Namespace != "acme" || rule.ID != "id-1" || rule.Threshold != 3 || !rule.Enabled || !rule.UpdatedAt.Equal(base) {
		t.Errorf("rule = %+v", rule)
	}
	if want := " FINAL WHERE Name = <errors> AND Namespace = <acme> AND NOT Deleted ORDER BY"; !strings.Contains(conn.statements[0], want) {
		t.Errorf("statement = %q, want %q in it", conn.statements[0], want)
	}
	for _, want := range []error{ErrRuleNotFound, ErrRuleAmbiguous, errFake} {
		if _, err := client.GetAlertRule(t.Context(), "", "errors"); !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
}

func TestListEnabledAlertRules(t *testing.T) {
	client, conn := newFakeClient(stored("acme", "other"), fakeResult{rows: [][]any{{errFake}}}, fakeResult{end: errFake})
	rules, err := client.ListEnabledAlertRules(t.Context())
	if err != nil || len(rules) != 2 {
		t.Fatalf("%d rules, error %v, want 2", len(rules), err)
	}
	if !strings.Contains(conn.statements[0], " WHERE Enabled AND NOT Deleted ") {
		t.Errorf("statement = %q", conn.statements[0])
	}
	for range 2 {
		if rules, err := client.ListEnabledAlertRules(t.Context()); !errors.Is(err, errFake) || rules != nil {
			t.Errorf("rules = %v, error = %v, want only the error", rules, err)
		}
	}
}

// written returns the values of the columns of the last alert rule that was inserted.
func written(t *testing.T, conn *fakeConn) map[string]any {
	t.Helper()
	insert := conn.statements[len(conn.statements)-1]
	_, list, ok := strings.Cut(strings.TrimSuffix(insert, ")"), "(")
	columns := strings.Split(list, ", ")
	if !ok || !conn.batch.sent || len(columns) != len(conn.batch.row) {
		t.Fatalf("statement %q with %d values, sent = %v", insert, len(conn.batch.row), conn.batch.sent)
	}
	row := map[string]any{}
	for i, column := range columns {
		row[column] = conn.batch.row[i]
	}
	return row
}

func TestCreateAlertRule(t *testing.T) {
	rule := alerting.Rule{Namespace: "acme", Name: "errors", Query: "boom", ReleaseLineUID: "l", Operator: "gt", Threshold: 3, Enabled: true}
	client, conn := newFakeClient(stored(), latest(time.Unix(0, 0)))
	id, err := client.CreateAlertRule(t.Context(), rule)
	if err != nil || id == "" {
		t.Fatalf("id = %q, error = %v", id, err)
	}
	row := written(t, conn)
	if row["ID"] != id || row["Namespace"] != "acme" || row["ReleaseLineUid"] != "l" || row["Query"] != "boom" || row["Deleted"] != false {
		t.Errorf("row = %v", row)
	}

	for want, result := range map[error]fakeResult{ErrRuleExists: stored("acme"), errFake: {err: errFake}} {
		client, conn := newFakeClient(result)
		if _, err := client.CreateAlertRule(t.Context(), rule); !errors.Is(err, want) || conn.batch.sent {
			t.Errorf("error = %v, written = %v, want %v and nothing written", err, conn.batch.sent, want)
		}
	}
}

func TestUpdateAlertRuleKeepsItsIdentity(t *testing.T) {
	client, conn := newFakeClient(stored("acme"), latest(base), stored())
	id, err := client.UpdateAlertRule(t.Context(), "acme", "errors", alerting.Rule{Namespace: "other", Name: "renamed", Query: "new"})
	if err != nil || id != "id-1" {
		t.Fatalf("id = %q, error = %v", id, err)
	}
	row := written(t, conn)
	if row["ID"] != "id-1" || row["Namespace"] != "acme" || row["Name"] != "errors" || row["Query"] != "new" || row["Deleted"] != false {
		t.Errorf("row = %v", row)
	}
	// ClickHouse keeps the row with the latest UpdatedAt.
	if updated := row["UpdatedAt"].(time.Time); !updated.After(base) {
		t.Errorf("UpdatedAt = %s, want it after the stored %s", updated, base)
	}
	if _, err := client.UpdateAlertRule(t.Context(), "acme", "errors", alerting.Rule{}); !errors.Is(err, ErrRuleNotFound) {
		t.Errorf("error = %v, want %v", err, ErrRuleNotFound)
	}
}

func TestDeleteAlertRuleWritesATombstone(t *testing.T) {
	client, conn := newFakeClient(stored("acme"), latest(base), stored())
	id, err := client.DeleteAlertRule(t.Context(), "", "errors")
	if err != nil || id != "id-1" {
		t.Fatalf("id = %q, error = %v", id, err)
	}
	if row := written(t, conn); row["Deleted"] != true || row["Namespace"] != "acme" || row["Name"] != "errors" {
		t.Errorf("row = %v", row)
	}
	if _, err := client.DeleteAlertRule(t.Context(), "", "errors"); !errors.Is(err, ErrRuleNotFound) {
		t.Errorf("error = %v, want %v", err, ErrRuleNotFound)
	}
}

func TestAlertRuleVersionsIncreaseWhenTheClockIsBehind(t *testing.T) {
	ahead := time.Now().UTC().Add(time.Hour)
	rule := alerting.Rule{Namespace: "acme", Name: "errors"}
	for name, tt := range map[string]struct {
		existing fakeResult
		write    func(*Client) (string, error)
	}{
		"create": {stored(), func(c *Client) (string, error) { return c.CreateAlertRule(t.Context(), rule) }},
		"update": {stored("acme"), func(c *Client) (string, error) { return c.UpdateAlertRule(t.Context(), "acme", "errors", rule) }},
		"delete": {stored("acme"), func(c *Client) (string, error) { return c.DeleteAlertRule(t.Context(), "", "errors") }},
	} {
		client, conn := newFakeClient(tt.existing, latest(ahead))
		if _, err := tt.write(client); err != nil {
			t.Fatal(err)
		}
		if got := written(t, conn)["UpdatedAt"].(time.Time); !got.After(ahead) {
			t.Errorf("%s: UpdatedAt = %s, want it after the stored %s", name, got, ahead)
		}
		// Deleted versions count too, so the query must not leave them out.
		want := "SELECT max(UpdatedAt) FROM `openchoreo`.`log_alert_rules` WHERE Namespace = <acme> AND Name = <errors> SETTINGS select_sequential_consistency = 1"
		if conn.statements[1] != want {
			t.Errorf("%s: statement = %q\nwant %q", name, conn.statements[1], want)
		}

		client, conn = newFakeClient(tt.existing, fakeResult{err: errFake})
		if _, err := tt.write(client); !errors.Is(err, errFake) || conn.batch.sent {
			t.Errorf("%s: error = %v, written = %v, want %v and nothing written", name, err, conn.batch.sent, errFake)
		}
	}
}

// ClickHouse can store a write after it failed here, so the next one needs a later version even though
// the stored version it reads has not changed.
func TestAlertRuleVersionsIncreaseAfterAFailedWrite(t *testing.T) {
	ahead := time.Now().UTC().Add(time.Hour)
	client, conn := newFakeClient(stored("acme"), latest(ahead), stored("acme"), latest(ahead))
	conn.batch.sendErr = errFake
	if _, err := client.UpdateAlertRule(t.Context(), "acme", "errors", alerting.Rule{}); !errors.Is(err, errFake) {
		t.Fatalf("error = %v, want %v", err, errFake)
	}
	failed := written(t, conn)["UpdatedAt"].(time.Time)
	conn.batch.sendErr = nil
	if _, err := client.DeleteAlertRule(t.Context(), "acme", "errors"); err != nil {
		t.Fatal(err)
	}
	if got := written(t, conn)["UpdatedAt"].(time.Time); !got.After(failed) {
		t.Errorf("UpdatedAt = %s, want it after the failed write's %s", got, failed)
	}
}

// lockedRules holds one alert rule, and checks that ruleWrites is held from the read to the write.
type lockedRules struct {
	fakeConn
	t       *testing.T
	client  *Client
	reading chan struct{} // closed by the first read
	once    sync.Once
	exists  bool
	writes  int
}

func (s *lockedRules) checkLocked(when string) {
	if s.client.ruleWrites.TryLock() {
		s.client.ruleWrites.Unlock()
		s.t.Errorf("ruleWrites is not held %s", when)
	}
}

func (s *lockedRules) Query(context.Context, string, ...any) (driver.Rows, error) {
	s.checkLocked("when the rule is read")
	s.once.Do(func() { close(s.reading) })
	if s.exists {
		return &fakeRows{fakeResult: stored("acme")}, nil
	}
	return &fakeRows{}, nil
}

func (s *lockedRules) QueryRow(context.Context, string, ...any) driver.Row {
	return fakeRow{rows: &fakeRows{fakeResult: latest(base), read: 1}}
}

func (s *lockedRules) PrepareBatch(context.Context, string, ...driver.PrepareBatchOption) (driver.Batch, error) {
	return &lockedBatch{rules: s}, nil
}

type lockedBatch struct {
	driver.Batch
	rules   *lockedRules
	deleted bool
}

func (b *lockedBatch) Append(values ...any) error {
	b.deleted = values[len(values)-1].(bool)
	return nil
}

func (b *lockedBatch) Send() error {
	b.rules.checkLocked("when the rule is written")
	b.rules.exists = !b.deleted
	b.rules.writes++
	return nil
}

func TestAlertRuleChangesDoNotInterleave(t *testing.T) {
	rule := alerting.Rule{Namespace: "acme", Name: "errors"}
	create := func(c *Client) error { _, err := c.CreateAlertRule(t.Context(), rule); return err }
	update := func(c *Client) error { _, err := c.UpdateAlertRule(t.Context(), "acme", "errors", rule); return err }
	remove := func(c *Client) error { _, err := c.DeleteAlertRule(t.Context(), "acme", "errors"); return err }

	for name, tt := range map[string]struct {
		exists        bool
		first, second func(*Client) error
		want          error // of the second, which starts while the first is reading
	}{
		"two creates":         {false, create, create, ErrRuleExists},
		"update after delete": {true, remove, update, ErrRuleNotFound},
		"two deletes":         {true, remove, remove, ErrRuleNotFound},
		"delete after update": {true, update, remove, nil},
	} {
		client, _ := newFakeClient()
		rules := &lockedRules{t: t, client: client, exists: tt.exists, reading: make(chan struct{})}
		client.conn = rules
		var firstErr, secondErr error
		var wg sync.WaitGroup
		wg.Go(func() { firstErr = tt.first(client) })
		wg.Go(func() {
			<-rules.reading
			secondErr = tt.second(client)
		})
		wg.Wait()
		if firstErr != nil || !errors.Is(secondErr, tt.want) {
			t.Errorf("%s: errors = %v and %v, want none and %v", name, firstErr, secondErr, tt.want)
		}
		if want := map[bool]int{true: 2, false: 1}[tt.want == nil]; rules.writes != want {
			t.Errorf("%s: %d writes, want %d", name, rules.writes, want)
		}
	}
}

func TestAlertRuleWriteFailures(t *testing.T) {
	for name, fail := range map[string]func(*fakeConn){
		"prepare": func(f *fakeConn) { f.batchErr = errFake },
		"append":  func(f *fakeConn) { f.batch.appendErr = errFake },
		"send":    func(f *fakeConn) { f.batch.sendErr = errFake },
	} {
		client, conn := newFakeClient(stored(), latest(base))
		fail(conn)
		if _, err := client.CreateAlertRule(t.Context(), alerting.Rule{Namespace: "acme", Name: "errors"}); !errors.Is(err, errFake) {
			t.Errorf("%s: error = %v, want %v", name, err, errFake)
		}
		if conn.batch.aborted != (name == "append") {
			t.Errorf("%s: aborted = %v", name, conn.batch.aborted)
		}
	}
}

func TestCountAlertMatches(t *testing.T) {
	client, conn := newFakeClient(count(7), fakeResult{err: errFake})
	rule := alerting.Rule{EnvironmentUID: "e", ComponentUID: "c", Query: "boom"}
	n, err := client.CountAlertMatches(t.Context(), rule, base, base.Add(time.Hour))
	if err != nil || n != 7 {
		t.Errorf("count = %d, error = %v, want 7", n, err)
	}
	want := "SELECT count() FROM `openchoreo`.`otel_logs` WHERE EnvironmentUid = <e> AND ComponentUid = <c> AND ReleaseLineUid = '' AND " +
		inWindow + " AND Body LIKE <%boom%>"
	if conn.statements[0] != want {
		t.Errorf("statement = %q\nwant        %q", conn.statements[0], want)
	}
	if _, err := client.CountAlertMatches(t.Context(), rule, base, base); !errors.Is(err, errFake) {
		t.Errorf("error = %v, want %v", err, errFake)
	}
}

func TestSetup(t *testing.T) {
	const engine = "MergeTree ORDER BY Timestamp TTL toDateTime(Timestamp) + toIntervalDay(30) SETTINGS index_granularity = 8192"
	for _, tt := range []struct {
		name   string
		days   int
		alters int
	}{{"same retention", 30, 0}, {"changed retention", 7, 1}, {"retention that starts with the same digits", 3, 1}} {
		t.Run(tt.name, func(t *testing.T) {
			client, conn := newFakeClient(fakeResult{rows: [][]any{{engine}}})
			if err := client.Setup(t.Context(), tt.days); err != nil {
				t.Fatal(err)
			}
			for i, prefix := range []string{
				"CREATE DATABASE IF NOT EXISTS `openchoreo`",
				"CREATE TABLE IF NOT EXISTS `openchoreo`.`otel_logs` (",
				"CREATE TABLE IF NOT EXISTS `openchoreo`.`log_alert_rules` (",
				"SELECT engine_full FROM system.tables WHERE database = <openchoreo> AND name = <otel_logs>",
			} {
				if !strings.HasPrefix(conn.statements[i], prefix) {
					t.Errorf("statement %d = %q, want it to start with %q", i, conn.statements[i], prefix)
				}
			}
			if !strings.Contains(conn.statements[1], "TTL "+retentionTTL(tt.days)) {
				t.Errorf("the logs table has no TTL of %d days: %s", tt.days, conn.statements[1])
			}
			if got := len(conn.statements) - 4; got != tt.alters {
				t.Errorf("%d statements after the check, want %d: %q", got, tt.alters, conn.statements[4:])
			}
			if tt.alters == 1 && conn.statements[4] != "ALTER TABLE `openchoreo`.`otel_logs` MODIFY TTL "+retentionTTL(tt.days) {
				t.Errorf("statement = %q", conn.statements[4])
			}
		})
	}
}

func TestLogsTableHasTheColumnsThatAreFiltered(t *testing.T) {
	ddl := logsTableDDL("openchoreo", "otel_logs", 30)
	for column, label := range map[string]string{
		"Namespace": LabelNamespace, "ProjectUid": LabelProjectUID, "EnvironmentUid": LabelEnvironmentUID,
		"ComponentUid": LabelComponentUID, "ReleaseLineUid": LabelReleaseLineUID,
		"ReleaseLineComponentUid": LabelReleaseLineComponentUID, "ResourceUid": LabelResourceUID, "WorkflowRun": LabelWorkflowRun,
	} {
		found := false
		for line := range strings.Lines(ddl) {
			fields := strings.Fields(line)
			if len(fields) > 0 && fields[0] == column && strings.Contains(line, "MATERIALIZED "+labelExpr(label)) {
				found = true
			}
		}
		if !found {
			t.Errorf("column %s is not computed from the label %s", column, label)
		}
	}
}

func TestSetupFailures(t *testing.T) {
	for _, days := range []int{0, MaxRetentionDays + 1} {
		client, conn := newFakeClient()
		if err := client.Setup(t.Context(), days); err == nil || len(conn.statements) != 0 {
			t.Errorf("%d days: error = %v, statements = %q, want it refused", days, err, conn.statements)
		}
	}
	for _, part := range []string{"CREATE DATABASE", "log_alert_rules", "MODIFY TTL"} {
		client, conn := newFakeClient(fakeResult{rows: [][]any{{"MergeTree"}}})
		conn.execErrs = map[string]error{part: errFake}
		if err := client.Setup(t.Context(), 30); !errors.Is(err, errFake) {
			t.Errorf("%s: error = %v, want %v", part, err, errFake)
		}
	}
	client, _ := newFakeClient(fakeResult{err: errFake})
	if err := client.Setup(t.Context(), 30); !errors.Is(err, errFake) {
		t.Errorf("table definition: error = %v, want %v", err, errFake)
	}
}

func TestWaitUntilReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, conn := newFakeClient()
		conn.pingErrs = []error{errFake, errFake}
		started := time.Now()
		if err := client.WaitUntilReady(t.Context()); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(started); waited != 6*time.Second {
			t.Errorf("waited %s for the third attempt, want 6s", waited)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		client, conn := newFakeClient()
		for range 100 {
			conn.pingErrs = append(conn.pingErrs, errFake)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := client.WaitUntilReady(ctx); !errors.Is(err, errFake) {
			t.Errorf("error = %v, want the reason %v", err, errFake)
		}
	})
}

func TestNewClient(t *testing.T) {
	// No connection is made until the first query, so no server is needed.
	client, err := NewClient(Options{Endpoint: "https://example.clickhouse.cloud:8443", Username: "openchoreo", Database: "db`x", LogsTable: "logs"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := client.logsTableRef(), "`db\\`x`.`logs`"; got != want {
		t.Errorf("table = %s, want %s", got, want)
	}
	if err := client.Close(); err != nil {
		t.Error(err)
	}
}

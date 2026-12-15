// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/alerting"
	"github.com/openchoreo/community-modules/observability-logs-clickhouse/internal/clickhouse"
)

const (
	componentUID1 = "11111111-1111-1111-1111-111111111111"
	lineUID1      = "22222222-2222-2222-2222-222222222222"
	timeRange     = `"startTime":"2026-01-15T10:00:00Z","endTime":"2026-01-15T11:00:00Z"`
)

// fakeStore records the last call and answers with canned results.
type fakeStore struct {
	err    error
	logs   clickhouse.LogsResult
	values clickhouse.FilterValuesResult
	rule   *alerting.Rule

	called    string
	scope     any
	filter    clickhouse.LogFilter
	namespace string
}

func (f *fakeStore) record(call string, scope any, filter clickhouse.LogFilter) (*clickhouse.LogsResult, error) {
	f.called, f.scope, f.filter = call, scope, filter
	return &f.logs, f.err
}

func (f *fakeStore) Ping(context.Context) error { return f.err }
func (f *fakeStore) ComponentLogs(_ context.Context, s clickhouse.ComponentScope, l clickhouse.LogFilter) (*clickhouse.LogsResult, error) {
	return f.record("component", s, l)
}
func (f *fakeStore) WorkflowLogs(_ context.Context, s clickhouse.WorkflowScope, l clickhouse.LogFilter) (*clickhouse.LogsResult, error) {
	return f.record("workflow", s, l)
}
func (f *fakeStore) ResourceLogs(_ context.Context, s clickhouse.ResourceScope, l clickhouse.LogFilter) (*clickhouse.LogsResult, error) {
	return f.record("resource", s, l)
}
func (f *fakeStore) PlatformLogs(_ context.Context, s clickhouse.PlatformScope, l clickhouse.LogFilter) (*clickhouse.LogsResult, error) {
	return f.record("platform", s, l)
}
func (f *fakeStore) PlatformFilterValues(_ context.Context, s clickhouse.PlatformScope, l clickhouse.LogFilter, _, _ string, _ int) (*clickhouse.FilterValuesResult, error) {
	_, err := f.record("values", s, l)
	return &f.values, err
}
func (f *fakeStore) CreateAlertRule(_ context.Context, r alerting.Rule) (string, error) {
	f.called, f.rule = "create", &r
	return "id-1", f.err
}
func (f *fakeStore) GetAlertRule(_ context.Context, namespace, _ string) (*alerting.Rule, error) {
	f.called, f.namespace = "get", namespace
	return f.rule, f.err
}
func (f *fakeStore) UpdateAlertRule(_ context.Context, namespace, _ string, r alerting.Rule) (string, error) {
	f.called, f.namespace, f.rule = "update", namespace, &r
	return "id-1", f.err
}
func (f *fakeStore) DeleteAlertRule(_ context.Context, namespace, _ string) (string, error) {
	f.called, f.namespace = "delete", namespace
	return "id-1", f.err
}

func request(t *testing.T, store Store, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	server := NewServer("0", NewLogsHandler(store, logger), logger)
	recorder := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	server.httpServer.Handler.ServeHTTP(recorder, r)
	return recorder
}

func TestQueryLogsComponentScope(t *testing.T) {
	store := &fakeStore{logs: clickhouse.LogsResult{Total: 42, Records: []clickhouse.LogRecord{{
		Timestamp: time.Date(2026, 1, 15, 10, 30, 0, 0, time.UTC), Body: "boom", Level: "ERROR", PodName: "api-0",
		Attributes: map[string]string{
			"k8s.pod.label.openchoreo.dev/release-line-component-uid": componentUID1,
			"k8s.pod.label.openchoreo.dev/release-line-uid":           lineUID1,
			"k8s.pod.label.openchoreo.dev/project-uid":                "not-a-uuid",
		},
	}}}}
	res := request(t, store, http.MethodPost, "/api/v1/logs/query", `{`+timeRange+`,"limit":5,"sortOrder":"asc",
		"logLevels":["ERROR"],"searchPhrase":"oom","searchScope":{"namespace":"acme","componentUid":"`+componentUID1+`","allReleaseLines":true}}`)

	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body)
	}
	if want := (clickhouse.ComponentScope{Namespace: "acme", ComponentUID: componentUID1, AllReleaseLines: true}); store.scope != want {
		t.Errorf("scope = %+v, want %+v", store.scope, want)
	}
	if f := store.filter; f.Limit != 5 || !f.Ascending || f.SearchPhrase != "oom" || len(f.Levels) != 1 || f.Levels[0] != "ERROR" {
		t.Errorf("filter = %+v", f)
	}
	if got := res.Header().Get("OpenChoreo-Release-Line-Applied"); got != "true" {
		t.Errorf("release line header = %q, want true", got)
	}

	var body struct {
		Total int
		Logs  []struct {
			Log, Level string
			Metadata   map[string]string
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Total != 42 || len(body.Logs) != 1 || body.Logs[0].Log != "boom" {
		t.Fatalf("unexpected body: %s", res.Body)
	}
	meta := body.Logs[0].Metadata
	if meta["componentUid"] != componentUID1 || meta["releaseLineUid"] != lineUID1 || meta["podName"] != "api-0" {
		t.Errorf("metadata = %v", meta)
	}
	if _, ok := meta["projectUid"]; ok {
		t.Error("a malformed UID must be left out")
	}
}

func TestQueryLogsWorkflowScope(t *testing.T) {
	store := &fakeStore{}
	res := request(t, store, http.MethodPost, "/api/v1/logs/query",
		`{`+timeRange+`,"searchScope":{"namespace":"acme","workflowRunName":"run-1"}}`)
	if want := (clickhouse.WorkflowScope{Namespace: "acme", RunName: "run-1"}); res.Code != http.StatusOK || store.scope != want {
		t.Errorf("status %d, scope %+v, want %+v", res.Code, store.scope, want)
	}
}

func TestInvalidRequests(t *testing.T) {
	const reversed = `"startTime":"2026-01-15T11:00:00Z","endTime":"2026-01-15T10:00:00Z"`
	for name, tt := range map[string]struct{ path, body string }{
		"no time range":             {"/api/v1/logs/query", `{"searchScope":{"namespace":"acme"}}`},
		"reversed time range":       {"/api/v1/logs/query", `{` + reversed + `,"searchScope":{"namespace":"acme"}}`},
		"no namespace":              {"/api/v1/logs/query", `{` + timeRange + `,"searchScope":{"componentUid":"c"}}`},
		"blank workflow run":        {"/api/v1/logs/query", `{` + timeRange + `,"searchScope":{"namespace":"acme","workflowRunName":" "}}`},
		"incomplete resource scope": {"/api/v1alpha1/resources/logs/query", `{` + timeRange + `,"searchScope":{"namespace":"acme","projectUid":"p","resourceUid":"r"}}`},
		"platform time range":       {"/api/v1alpha1/platform-logs/query", `{}`},
		"unlistable filter":         {"/api/v1alpha1/platform-logs/filter-values", `{"filter":"labels","query":{` + timeRange + `}}`},
		"unscoped events":           {"/api/v1/events/query", `{` + timeRange + `}`},
		"webhook":                   {"/api/v1alpha1/alerts/webhook", `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{}
			res := request(t, store, http.MethodPost, tt.path, tt.body)
			if res.Code != http.StatusBadRequest {
				t.Errorf("status %d, want 400: %s", res.Code, res.Body)
			}
			if store.called != "" {
				t.Errorf("the store was queried: %s", store.called)
			}
		})
	}
}

func TestUnsupportedEndpointsAnswer501(t *testing.T) {
	for path, body := range map[string]string{
		"/api/v1/events/query":                   `{` + timeRange + `,"searchScope":{"namespace":"acme"}}`,
		"/api/v1alpha1/resources/events/query":   `{` + timeRange + `,"searchScope":{"namespace":"a","projectUid":"p","resourceUid":"r","environmentUid":"e"}}`,
		"/api/v1alpha1/audit-logs/query":         `{` + timeRange + `}`,
		"/api/v1alpha1/audit-logs/filter-values": `{"filter":"action","query":{` + timeRange + `}}`,
	} {
		if res := request(t, &fakeStore{}, http.MethodPost, path, body); res.Code != http.StatusNotImplemented {
			t.Errorf("%s: status %d, want 501", path, res.Code)
		}
	}
}

func TestStoreErrorsAreNotRevealed(t *testing.T) {
	store := &fakeStore{err: errors.New("secret detail")}
	for path, body := range map[string]string{
		"/api/v1/logs/query":                        `{` + timeRange + `,"searchScope":{"namespace":"acme"}}`,
		"/api/v1alpha1/resources/logs/query":        `{` + timeRange + `,"searchScope":{"namespace":"a","projectUid":"p","resourceUid":"r","environmentUid":"e"}}`,
		"/api/v1alpha1/platform-logs/query":         `{` + timeRange + `}`,
		"/api/v1alpha1/platform-logs/filter-values": `{"filter":"podName","query":{` + timeRange + `}}`,
		"/api/v1alpha1/alerts/rules":                ruleBody("gt"),
	} {
		res := request(t, store, http.MethodPost, path, body)
		if res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), "secret") {
			t.Errorf("%s: status %d, body %s", path, res.Code, res.Body)
		}
	}
	if res := request(t, store, http.MethodGet, "/health", ""); res.Code != http.StatusServiceUnavailable {
		t.Errorf("health: status %d, want 503", res.Code)
	}
}

func TestPlatformLogs(t *testing.T) {
	store := &fakeStore{logs: clickhouse.LogsResult{Total: 1, Records: []clickhouse.LogRecord{{
		Body: "x", Level: "INFO", ClusterInstance: "east", Attributes: map[string]string{
			"container.image.name": "nginx", "container.image.tags": `["1.29"]`, "k8s.pod.label.app.kubernetes.io/name": "web",
		},
	}}}}
	res := request(t, store, http.MethodPost, "/api/v1alpha1/platform-logs/query",
		`{`+timeRange+`,"clusterInstance":["east"],"labels":{"app.kubernetes.io/name":"web"}}`)
	for _, want := range []string{`"containerImage":"nginx:1.29"`, `"labels":{"app.kubernetes.io/name":"web"}`, `"clusterInstance":"east"`} {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("body has no %s: %s", want, res.Body)
		}
	}
	scope := store.scope.(clickhouse.PlatformScope)
	if len(scope.ClusterInstances) != 1 || scope.Labels["app.kubernetes.io/name"] != "web" {
		t.Errorf("scope = %+v", scope)
	}
}

func ruleBody(operator string) string {
	return `{"metadata":{"name":"errors","namespace":"acme","projectUid":"` + componentUID1 + `","environmentUid":"` + componentUID1 +
		`","componentUid":"` + componentUID1 + `","releaseLineUid":"` + lineUID1 + `"},"source":{"query":"boom"},
		"condition":{"enabled":true,"window":"5m","interval":"1m","operator":"` + operator + `","threshold":3}}`
}

func TestAlertRules(t *testing.T) {
	const rules = "/api/v1alpha1/alerts/rules"
	for _, tt := range []struct {
		name, method, path, body string
		err                      error
		want                     int
		namespace                string
	}{
		{"create", http.MethodPost, rules, ruleBody("gt"), nil, 201, ""},
		{"create invalid", http.MethodPost, rules, ruleBody("approximately"), nil, 400, ""},
		{"create twice", http.MethodPost, rules, ruleBody("gt"), clickhouse.ErrRuleExists, 409, ""},
		{"get", http.MethodGet, rules + "/errors?namespace=acme", "", nil, 200, "acme"},
		{"get missing", http.MethodGet, rules + "/errors", "", clickhouse.ErrRuleNotFound, 404, ""},
		{"get ambiguous", http.MethodGet, rules + "/errors", "", clickhouse.ErrRuleAmbiguous, 400, ""},
		{"update takes the namespace of the body", http.MethodPut, rules + "/errors", ruleBody("gt"), nil, 200, "acme"},
		{"update missing", http.MethodPut, rules + "/errors?namespace=other", ruleBody("gt"), clickhouse.ErrRuleNotFound, 404, "other"},
		{"delete", http.MethodDelete, rules + "/errors?namespace=acme", "", nil, 200, "acme"},
		{"delete missing", http.MethodDelete, rules + "/errors", "", clickhouse.ErrRuleNotFound, 404, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{err: tt.err, rule: &alerting.Rule{Name: "errors", Namespace: "acme", Operator: "gt"}}
			res := request(t, store, tt.method, tt.path, tt.body)
			if res.Code != tt.want {
				t.Errorf("status %d, want %d: %s", res.Code, tt.want, res.Body)
			}
			if store.namespace != tt.namespace {
				t.Errorf("namespace = %q, want %q", store.namespace, tt.namespace)
			}
			if tt.name == "create" && (store.rule.ReleaseLineUID != lineUID1 || store.rule.Threshold != 3) {
				t.Errorf("rule = %+v", store.rule)
			}
		})
	}
}

// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package prometheus

import (
	"strings"
	"testing"
)

func TestPrometheusLabelName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"openchoreo.dev/component-uid", "label_openchoreo_dev_component_uid"},
		{"openchoreo.dev/project-uid", "label_openchoreo_dev_project_uid"},
		{"openchoreo.dev/environment-uid", "label_openchoreo_dev_environment_uid"},
		{"openchoreo.dev/namespace", "label_openchoreo_dev_namespace"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := prometheusLabelName(tt.input)
			if got != tt.expected {
				t.Errorf("prometheusLabelName(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestBuildPodLabels(t *testing.T) {
	tests := []struct {
		name           string
		namespace      string
		componentUID   string
		projectUID     string
		environmentUID string
		wantContains   []string
		wantNotContain []string
	}{
		{
			name:         "namespace only",
			namespace:    "test-ns",
			wantContains: []string{`label_openchoreo_dev_namespace="test-ns"`},
			wantNotContain: []string{
				"label_openchoreo_dev_component_uid=",
				"label_openchoreo_dev_project_uid=",
				"label_openchoreo_dev_environment_uid=",
			},
		},
		{
			name:           "all fields",
			namespace:      "test-ns",
			componentUID:   "c5f0a8d3-7e2b-4d9c-a1f4-6b8e3c0d5a7f",
			projectUID:     "d6a1b9e4-8f3c-4e0d-b2a5-7c9f4d1e6b8a",
			environmentUID: "e7b2c0f5-9a4d-4f1e-c3b6-8d0a5e2f7c9b",
			wantContains: []string{
				`label_openchoreo_dev_namespace="test-ns"`,
				`label_openchoreo_dev_component_uid="c5f0a8d3-7e2b-4d9c-a1f4-6b8e3c0d5a7f"`,
				`label_openchoreo_dev_project_uid="d6a1b9e4-8f3c-4e0d-b2a5-7c9f4d1e6b8a"`,
				`label_openchoreo_dev_environment_uid="e7b2c0f5-9a4d-4f1e-c3b6-8d0a5e2f7c9b"`,
			},
		},
		{
			name:         "partial - only component",
			namespace:    "test-ns",
			componentUID: "c5f0a8d3-7e2b-4d9c-a1f4-6b8e3c0d5a7f",
			wantContains: []string{
				`label_openchoreo_dev_namespace="test-ns"`,
				`label_openchoreo_dev_component_uid="c5f0a8d3-7e2b-4d9c-a1f4-6b8e3c0d5a7f"`,
			},
			wantNotContain: []string{
				"label_openchoreo_dev_project_uid=",
				"label_openchoreo_dev_environment_uid=",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildPodLabels(tt.namespace, tt.componentUID, tt.projectUID, tt.environmentUID, "", false)
			for _, want := range tt.wantContains {
				if !strings.Contains(got, want) {
					t.Errorf("BuildPodLabels() = %q, want to contain %q", got, want)
				}
			}
			for _, notWant := range tt.wantNotContain {
				if strings.Contains(got, notWant) {
					t.Errorf("BuildPodLabels() = %q, should not contain %q", got, notWant)
				}
			}
		})
	}
}

func TestBuildScopeLabelNames(t *testing.T) {
	tests := []struct {
		name           string
		componentUID   string
		projectUID     string
		environmentUID string
		wantLen        int
	}{
		{"none", "", "", "", 0},
		{"component only", "comp-1", "", "", 1},
		{"all", "comp-1", "proj-1", "env-1", 3},
		{"project and env", "", "proj-1", "env-1", 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildScopeLabelNames(tt.componentUID, tt.projectUID, tt.environmentUID)
			if len(got) != tt.wantLen {
				t.Errorf("BuildScopeLabelNames() returned %d labels, want %d", len(got), tt.wantLen)
			}
		})
	}
}

func TestBuildSumByClause(t *testing.T) {
	tests := []struct {
		name        string
		metricLabel string
		scopeLabels []string
		want        string
	}{
		{"empty", "", nil, ""},
		{"metric only", "container", nil, "container"},
		{"scope only", "", []string{"label_a", "label_b"}, "label_a, label_b"},
		{"both", "container", []string{"label_a"}, "label_a, container"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildSumByClause(tt.metricLabel, tt.scopeLabels)
			if got != tt.want {
				t.Errorf("BuildSumByClause() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildHistogramSumByClause(t *testing.T) {
	tests := []struct {
		name        string
		sumByClause string
		want        string
	}{
		{"empty", "", "le"},
		{"whitespace", "   ", "le"},
		{"with labels", "label_a, label_b", "label_a, label_b, le"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildHistogramSumByClause(tt.sumByClause)
			if got != tt.want {
				t.Errorf("BuildHistogramSumByClause() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildGroupLeftClause(t *testing.T) {
	tests := []struct {
		name        string
		scopeLabels []string
		want        string
	}{
		{"empty", nil, "group_left"},
		{"one label", []string{"label_a"}, "group_left (label_a)"},
		{"two labels", []string{"label_a", "label_b"}, "group_left (label_a, label_b)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildGroupLeftClause(tt.scopeLabels)
			if got != tt.want {
				t.Errorf("BuildGroupLeftClause() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildPodLabels_ReleaseLines(t *testing.T) {
	const base = `label_openchoreo_dev_namespace="ns",label_openchoreo_dev_project_uid="p",label_openchoreo_dev_environment_uid="e"`
	tests := []struct {
		name     string
		line     string
		allLines bool
		want     string
	}{
		{name: "main line", want: onePerPodPrefix + `kube_pod_labels{job="kube-state-metrics",` + base +
			`,label_openchoreo_dev_component_uid="c",label_openchoreo_dev_release_line_uid=""})`},
		{name: "one release line matches on its UID alone", line: "l1", want: onePerPodPrefix + `kube_pod_labels{job="kube-state-metrics",` + base +
			`,label_openchoreo_dev_release_line_uid="l1"})`},
		{name: "every line", allLines: true, want: onePerPodPrefix + `kube_pod_labels{job="kube-state-metrics",` + base +
			`,label_openchoreo_dev_component_uid="c"} or ` +
			`kube_pod_labels{job="kube-state-metrics",` + base + `,label_openchoreo_dev_release_line_component_uid="c"})`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := BuildPodLabels("ns", "c", "p", "e", tt.line, tt.allLines); got != tt.want {
				t.Errorf("BuildPodLabels() =\n %s\nwant\n %s", got, tt.want)
			}
		})
	}
}

func TestBuildComponentPodLabels(t *testing.T) {
	got := BuildComponentPodLabels("comp-1", "proj-1", "env-1", "")
	wantParts := []string{
		`label_openchoreo_dev_component_uid="comp-1"`,
		`label_openchoreo_dev_project_uid="proj-1"`,
		`label_openchoreo_dev_environment_uid="env-1"`,
		`label_openchoreo_dev_release_line_uid=""`,
	}
	for _, want := range wantParts {
		if !strings.Contains(got, want) {
			t.Errorf("BuildComponentPodLabels() = %q, want to contain %q", got, want)
		}
	}

	got = BuildComponentPodLabels("comp-1", "proj-1", "env-1", "line-1")
	if strings.Contains(got, "component_uid=") || !strings.Contains(got, `label_openchoreo_dev_release_line_uid="line-1"`) {
		t.Errorf("a release line's rule must match its UID alone: %q", got)
	}
}

// Memory is read as an instant value, so it must skip a restarted container's retired series;
// CPU uses rate() over a range and is left as it was.
func TestCurrentContainerFilter(t *testing.T) {
	filter := currentContainer(memoryWorkingSet)
	usage := func(metric string) string {
		expr, err := buildAlertExpression(AlertRuleParams{
			ComponentUID: "c", ProjectUID: "p", EnvironmentUID: "e",
			Metric: metric, Window: "5m", Operator: "gt", Threshold: 80,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return expr
	}

	for name, query := range map[string]string{
		"memory usage query": BuildMemoryUsageQuery("podLabels", "sumBy", "group_left ()"),
		"memory alert":       usage(MetricTypeMemoryUsage),
	} {
		if !strings.Contains(query, perContainer(filter)) {
			t.Errorf("%s must read the current container only:\n%s", name, query)
		}
	}
	for name, query := range map[string]string{
		"CPU usage query": BuildCPUUsageQuery("podLabels", "sumBy", "group_left ()"),
		"CPU alert":       usage(MetricTypeCPUUsage),
	} {
		if strings.Contains(query, "timestamp(") {
			t.Errorf("%s must not filter by sample timestamp:\n%s", name, query)
		}
	}
}

func TestResourceQueryBuilders(t *testing.T) {
	labelFilter := BuildPodLabels("test-ns", "", "", "", "", false)
	sumByClause := "label_openchoreo_dev_component_uid"
	groupLeftClause := "group_left (label_openchoreo_dev_component_uid)"

	tests := []struct {
		name     string
		queryFn  func(string, string, string) string
		contains []string
	}{
		{"CPUUsage", BuildCPUUsageQuery, []string{`max by (namespace, pod, container) (rate(container_cpu_usage_seconds_total{container!=""}[2m]))`, labelFilter}},
		{"CPURequests", BuildCPURequestsQuery, []string{`max by (namespace, pod, container) (kube_pod_container_resource_requests{resource="cpu",job="kube-state-metrics"})`, labelFilter}},
		{"CPULimits", BuildCPULimitsQuery, []string{`max by (namespace, pod, container) (kube_pod_container_resource_limits{resource="cpu",job="kube-state-metrics"})`, labelFilter}},
		{"MemoryUsage", BuildMemoryUsageQuery, []string{`max by (namespace, pod, container) (container_memory_working_set_bytes{container!=""} and (timestamp(container_memory_working_set_bytes{container!=""}) == on (namespace, pod, container) group_left max by (namespace, pod, container) (timestamp(container_memory_working_set_bytes{container!=""}))))`, labelFilter}},
		{"MemoryRequests", BuildMemoryRequestsQuery, []string{`max by (namespace, pod, container) (kube_pod_container_resource_requests{resource="memory",job="kube-state-metrics"})`, labelFilter}},
		{"MemoryLimits", BuildMemoryLimitsQuery, []string{`max by (namespace, pod, container) (kube_pod_container_resource_limits{resource="memory",job="kube-state-metrics"})`, labelFilter}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := tt.queryFn(labelFilter, sumByClause, groupLeftClause)
			for _, want := range tt.contains {
				if !strings.Contains(query, want) {
					t.Errorf("%s query = %q, want to contain %q", tt.name, query, want)
				}
			}
		})
	}
}

func TestHTTPQueryBuilders(t *testing.T) {
	labelFilter := BuildPodLabels("test-ns", "", "", "", "", false)
	sumByClause := "label_openchoreo_dev_component_uid"
	groupLeftClause := "group_left (label_openchoreo_dev_component_uid)"

	serverReporter := `reporter="server"`
	podJoin := "destination_namespace, destination_pod"
	kubePodLabels := "kube_pod_labels"

	tests := []struct {
		name     string
		queryFn  func(string, string, string) string
		contains []string
	}{
		{"HTTPRequestCount", BuildHTTPRequestCountQuery, []string{"hubble_http_requests_total", serverReporter, podJoin, kubePodLabels, labelFilter}},
		{"SuccessfulHTTPRequestCount", BuildSuccessfulHTTPRequestCountQuery, []string{"hubble_http_requests_total", serverReporter, `status=~"^[123]..?$"`, podJoin, kubePodLabels, labelFilter}},
		{"UnsuccessfulHTTPRequestCount", BuildUnsuccessfulHTTPRequestCountQuery, []string{"hubble_http_requests_total", serverReporter, `status=~"^[45]..?$"`, podJoin, kubePodLabels, labelFilter}},
		{"MeanHTTPRequestLatency", BuildMeanHTTPRequestLatencyQuery, []string{"hubble_http_request_duration_seconds_sum", serverReporter, podJoin, kubePodLabels, labelFilter}},
		{"P50Latency", Build50thPercentileHTTPRequestLatencyQuery, []string{"histogram_quantile", "0.5", serverReporter, podJoin, kubePodLabels, labelFilter}},
		{"P90Latency", Build90thPercentileHTTPRequestLatencyQuery, []string{"histogram_quantile", "0.9", serverReporter, podJoin, kubePodLabels, labelFilter}},
		{"P99Latency", Build99thPercentileHTTPRequestLatencyQuery, []string{"histogram_quantile", "0.99", serverReporter, podJoin, kubePodLabels, labelFilter}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := tt.queryFn(labelFilter, sumByClause, groupLeftClause)
			for _, want := range tt.contains {
				if !strings.Contains(query, want) {
					t.Errorf("%s query = %q, want to contain %q", tt.name, query, want)
				}
			}
		})
	}
}

// onePerPodPrefix is the onePerPod wrapper.
const onePerPodPrefix = "topk by (namespace, pod) (1, "

func TestPodLabelSelectors_OnePerPod(t *testing.T) {
	selectors := map[string]string{
		"query":    BuildPodLabels("ns", "c", "p", "e", "", true),
		"alert":    BuildComponentPodLabels("c", "p", "e", ""),
		"topology": BuildRuntimeTopologyComponentEdgeRequestCountQuery("3600s", `label_openchoreo_dev_namespace="ns"`),
	}
	for name, expr := range selectors {
		t.Run(name, func(t *testing.T) {
			wrapped := strings.Count(expr, onePerPodPrefix+"kube_pod_labels{")
			chained := strings.Count(expr, " or kube_pod_labels{")
			if total := strings.Count(expr, "kube_pod_labels{"); wrapped == 0 || wrapped+chained != total {
				t.Errorf("every kube_pod_labels join must keep one series per pod (%d of %d wrapped):\n%s", wrapped+chained, total, expr)
			}
		})
	}
}

// TestRuntimeTopologyMapping_SeriesWithComponentUID keeps a release line pod's series without its
// release line labels, from a kube-state-metrics that doesn't export them, out of the topology mapping.
func TestRuntimeTopologyMapping_SeriesWithComponentUID(t *testing.T) {
	filter := `label_openchoreo_dev_namespace="ns"`
	want := onePerPodPrefix +
		`kube_pod_labels{job="kube-state-metrics",` + filter + `,label_openchoreo_dev_component_uid!=""} or ` +
		`kube_pod_labels{job="kube-state-metrics",` + filter + `,label_openchoreo_dev_release_line_component_uid!=""})`
	expr := BuildRuntimeTopologyComponentEdgeRequestCountQuery("3600s", filter)
	if got := strings.Count(expr, want); got != 2 {
		t.Errorf("want both Hubble sides mapped from %q, found %d:\n%s", want, got, expr)
	}
}

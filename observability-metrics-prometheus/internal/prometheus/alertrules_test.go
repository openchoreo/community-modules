// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package prometheus

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
)

func TestBuildPrometheusRule_CPUUsage(t *testing.T) {
	params := AlertRuleParams{
		Name:           "test-cpu-alert",
		Namespace:      "test-ns",
		ComponentUID:   "c5f0a8d3-7e2b-4d9c-a1f4-6b8e3c0d5a7f",
		ProjectUID:     "d6a1b9e4-8f3c-4e0d-b2a5-7c9f4d1e6b8a",
		EnvironmentUID: "e7b2c0f5-9a4d-4f1e-c3b6-8d0a5e2f7c9b",
		Metric:         MetricTypeCPUUsage,
		Enabled:        true,
		Window:         "5m",
		Interval:       "1m",
		Operator:       "gt",
		Threshold:      80.0,
	}

	rule, err := BuildPrometheusRule(params, "monitoring")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if want := ObjectName(params.Namespace, params.Name); rule.Name != want {
		t.Errorf("expected name %q, got %q", want, rule.Name)
	}
	if rule.Labels[RuleNamespaceLabel] != params.Namespace {
		t.Errorf("expected %s label %q, got %q", RuleNamespaceLabel, params.Namespace, rule.Labels[RuleNamespaceLabel])
	}
	if rule.Namespace != "monitoring" {
		t.Errorf("expected namespace %q, got %q", "monitoring", rule.Namespace)
	}
	if len(rule.Spec.Groups) != 1 {
		t.Fatalf("expected 1 rule group, got %d", len(rule.Spec.Groups))
	}
	if len(rule.Spec.Groups[0].Rules) != 1 {
		t.Fatalf("expected 1 rule, got %d", len(rule.Spec.Groups[0].Rules))
	}

	alertRule := rule.Spec.Groups[0].Rules[0]
	expr := alertRule.Expr.String()
	if !strings.Contains(expr, "container_cpu_usage_seconds_total") {
		t.Errorf("expected CPU usage metric in expression, got %q", expr)
	}
	if !strings.Contains(expr, "> 80") {
		t.Errorf("expected threshold in expression, got %q", expr)
	}
	if alertRule.Annotations["rule_name"] != "test-cpu-alert" {
		t.Errorf("expected rule_name annotation, got %q", alertRule.Annotations["rule_name"])
	}
	if alertRule.Annotations["rule_namespace"] != "test-ns" {
		t.Errorf("expected rule_namespace annotation, got %q", alertRule.Annotations["rule_namespace"])
	}
	if alertRule.Labels["openchoreo_alert"] != "true" {
		t.Errorf("expected openchoreo_alert label, got %q", alertRule.Labels["openchoreo_alert"])
	}
	if alertRule.Labels[RuleNamespaceAlertLabel] != "test-ns" {
		t.Errorf("expected %s label %q, got %q", RuleNamespaceAlertLabel, "test-ns", alertRule.Labels[RuleNamespaceAlertLabel])
	}
}

func TestBuildPrometheusRule_MemoryUsage(t *testing.T) {
	params := AlertRuleParams{
		Name:           "test-memory-alert",
		Namespace:      "test-ns",
		ComponentUID:   "c5f0a8d3-7e2b-4d9c-a1f4-6b8e3c0d5a7f",
		ProjectUID:     "d6a1b9e4-8f3c-4e0d-b2a5-7c9f4d1e6b8a",
		EnvironmentUID: "e7b2c0f5-9a4d-4f1e-c3b6-8d0a5e2f7c9b",
		Metric:         MetricTypeMemoryUsage,
		Enabled:        true,
		Window:         "10m",
		Interval:       "2m",
		Operator:       "gte",
		Threshold:      90.0,
	}

	rule, err := BuildPrometheusRule(params, "monitoring")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	alertRule := rule.Spec.Groups[0].Rules[0]
	expr := alertRule.Expr.String()
	if !strings.Contains(expr, "container_memory_working_set_bytes") {
		t.Errorf("expected memory usage metric in expression, got %q", expr)
	}
	if !strings.Contains(expr, ">= 90") {
		t.Errorf("expected threshold in expression, got %q", expr)
	}
}

func TestBuildPrometheusRule_Budget(t *testing.T) {
	params := AlertRuleParams{
		Name:           "test-budget-alert",
		Namespace:      "test-ns",
		ComponentUID:   "c5f0a8d3-7e2b-4d9c-a1f4-6b8e3c0d5a7f",
		ProjectUID:     "d6a1b9e4-8f3c-4e0d-b2a5-7c9f4d1e6b8a",
		EnvironmentUID: "e7b2c0f5-9a4d-4f1e-c3b6-8d0a5e2f7c9b",
		Metric:         MetricTypeBudget,
		Enabled:        true,
		Window:         "1h",
		Interval:       "5m",
		Operator:       "gt",
		Threshold:      5.0, // $5.00 USD
	}

	rule, err := BuildPrometheusRule(params, "monitoring")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if want := ObjectName(params.Namespace, params.Name); rule.Name != want {
		t.Errorf("expected name %q, got %q", want, rule.Name)
	}
	if rule.Labels[RuleNamespaceLabel] != params.Namespace {
		t.Errorf("expected %s label %q, got %q", RuleNamespaceLabel, params.Namespace, rule.Labels[RuleNamespaceLabel])
	}

	alertRule := rule.Spec.Groups[0].Rules[0]
	expr := alertRule.Expr.String()

	// Verify the expression contains both CPU and RAM cost calculations
	if !strings.Contains(expr, "node_cpu_hourly_cost") {
		t.Errorf("expected CPU cost metric in expression, got %q", expr)
	}
	if !strings.Contains(expr, "node_ram_hourly_cost") {
		t.Errorf("expected RAM cost metric in expression, got %q", expr)
	}
	if !strings.Contains(expr, `max by (namespace, pod, container, node) (avg_over_time(kube_pod_container_resource_requests{resource="cpu"`) {
		t.Errorf("expected CPU requests metric in expression, got %q", expr)
	}
	if !strings.Contains(expr, `max by (namespace, pod, container, node) (avg_over_time(kube_pod_container_resource_requests{resource="memory"`) {
		t.Errorf("expected memory requests metric in expression, got %q", expr)
	}
	if !strings.Contains(expr, "> 5") {
		t.Errorf("expected threshold in expression, got %q", expr)
	}
	if !strings.Contains(expr, "[1h]") {
		t.Errorf("expected window in expression, got %q", expr)
	}
}

func TestBuildPrometheusRule_Budget_DifferentOperators(t *testing.T) {
	tests := []struct {
		operator string
		expected string
	}{
		{"gt", "> 10"},
		{"gte", ">= 10"},
		{"lt", "< 10"},
		{"lte", "<= 10"},
		{"eq", "== 10"},
	}

	for _, tt := range tests {
		t.Run(tt.operator, func(t *testing.T) {
			params := AlertRuleParams{
				Name:           "test-budget",
				Namespace:      "test-ns",
				ComponentUID:   "comp-uid",
				ProjectUID:     "proj-uid",
				EnvironmentUID: "env-uid",
				Metric:         MetricTypeBudget,
				Window:         "1h",
				Interval:       "5m",
				Operator:       tt.operator,
				Threshold:      10.0,
			}

			rule, err := BuildPrometheusRule(params, "monitoring")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			expr := rule.Spec.Groups[0].Rules[0].Expr.String()
			if !strings.Contains(expr, tt.expected) {
				t.Errorf("expected %q in expression, got %q", tt.expected, expr)
			}
		})
	}
}

func TestBuildPrometheusRule_UnsupportedMetric(t *testing.T) {
	params := AlertRuleParams{
		Name:     "test-invalid",
		Metric:   "unsupported_metric",
		Window:   "5m",
		Interval: "1m",
		Operator: "gt",
	}

	_, err := BuildPrometheusRule(params, "monitoring")
	if err == nil {
		t.Fatal("expected error for unsupported metric type")
	}
	if !strings.Contains(err.Error(), "unsupported metric type") {
		t.Errorf("expected unsupported metric type error, got: %v", err)
	}
}

func TestBuildPrometheusRule_InvalidWindow(t *testing.T) {
	params := AlertRuleParams{
		Name:     "test-invalid-window",
		Metric:   MetricTypeCPUUsage,
		Window:   "invalid",
		Interval: "1m",
		Operator: "gt",
	}

	_, err := BuildPrometheusRule(params, "monitoring")
	if err == nil {
		t.Fatal("expected error for invalid window duration")
	}
}

func TestBuildPrometheusRule_InvalidInterval(t *testing.T) {
	tests := []struct {
		name     string
		interval string
	}{
		{"invalid format", "invalid"},
		{"empty interval", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := AlertRuleParams{
				Name:     "test-invalid-interval",
				Metric:   MetricTypeCPUUsage,
				Window:   "5m",
				Interval: tt.interval,
				Operator: "gt",
			}

			_, err := BuildPrometheusRule(params, "monitoring")
			if err == nil {
				t.Fatal("expected error for invalid interval duration")
			}
			if !strings.Contains(err.Error(), "failed to parse interval duration") {
				t.Errorf("expected interval duration error, got: %v", err)
			}
		})
	}
}

func TestBuildPrometheusRule_InvalidOperator(t *testing.T) {
	params := AlertRuleParams{
		Name:     "test-invalid-op",
		Metric:   MetricTypeCPUUsage,
		Window:   "5m",
		Interval: "1m",
		Operator: "invalid",
	}

	_, err := BuildPrometheusRule(params, "monitoring")
	if err == nil {
		t.Fatal("expected error for invalid operator")
	}
}

func TestConvertOperator(t *testing.T) {
	tests := []struct {
		input    string
		expected string
		wantErr  bool
	}{
		{"gt", ">", false},
		{"lt", "<", false},
		{"gte", ">=", false},
		{"lte", "<=", false},
		{"eq", "==", false},
		{"invalid", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := convertOperator(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("convertOperator(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
				return
			}
			if got != tt.expected {
				t.Errorf("convertOperator(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestParseDuration(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"5m", "5m", false},
		{"1h", "1h", false},
		{"30s", "30s", false},
		{"invalid", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := parseDuration(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseDuration(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("parseDuration(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestBuildCPUUsageAlertExpression_UsesWindow(t *testing.T) {
	tests := []struct {
		name           string
		window         string
		expectedWindow string // The window that should appear in the rate expression
	}{
		{
			name:           "5m window",
			window:         "5m",
			expectedWindow: "[5m]",
		},
		{
			name:           "10m window",
			window:         "10m",
			expectedWindow: "[10m]",
		},
		{
			name:           "1m window enforces minimum 2m",
			window:         "1m",
			expectedWindow: "[2m]", // Should be enforced to minimum of 2m
		},
		{
			name:           "30s window enforces minimum 2m",
			window:         "30s",
			expectedWindow: "[2m]", // Should be enforced to minimum of 2m
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expr := buildCPUUsageAlertExpression(
				"comp-uid",
				"proj-uid",
				"env-uid",
				"",
				">",
				80.0,
				tt.window,
			)

			if !strings.Contains(expr, tt.expectedWindow) {
				t.Errorf("expected expression to contain %q, got %q", tt.expectedWindow, expr)
			}

			// Ensure it contains the CPU metric
			if !strings.Contains(expr, "container_cpu_usage_seconds_total") {
				t.Errorf("expected expression to contain CPU metric, got %q", expr)
			}

			// Ensure it contains rate() function
			if !strings.Contains(expr, "rate(") {
				t.Errorf("expected expression to contain rate() function, got %q", expr)
			}
		})
	}
}

func TestEnsureMinimumWindow(t *testing.T) {
	tests := []struct {
		name     string
		window   string
		minimum  string
		expected string
	}{
		{
			name:     "window exceeds minimum",
			window:   "5m",
			minimum:  "2m",
			expected: "5m",
		},
		{
			name:     "window equals minimum",
			window:   "2m",
			minimum:  "2m",
			expected: "2m",
		},
		{
			name:     "window below minimum",
			window:   "1m",
			minimum:  "2m",
			expected: "2m",
		},
		{
			name:     "window below minimum in seconds",
			window:   "30s",
			minimum:  "2m",
			expected: "2m",
		},
		{
			name:     "invalid window returns minimum",
			window:   "invalid",
			minimum:  "2m",
			expected: "2m",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ensureMinimumWindow(tt.window, tt.minimum)
			if got != tt.expected {
				t.Errorf("ensureMinimumWindow(%q, %q) = %q, want %q",
					tt.window, tt.minimum, got, tt.expected)
			}
		})
	}
}

func TestUsageAlertExpressions_DedupePerContainer(t *testing.T) {
	tests := []struct {
		metric string
		usage  string
		limits string
	}{
		{MetricTypeCPUUsage,
			`max by (namespace, pod, container) (rate(container_cpu_usage_seconds_total{container!=""}[5m]))`,
			`max by (namespace, pod, container) (kube_pod_container_resource_limits{resource="cpu",job="kube-state-metrics"})`},
		{MetricTypeMemoryUsage,
			`max by (namespace, pod, container) (container_memory_working_set_bytes{container!=""} and (timestamp(container_memory_working_set_bytes{container!=""}) == on (namespace, pod, container) group_left max by (namespace, pod, container) (timestamp(container_memory_working_set_bytes{container!=""}))))`,
			`max by (namespace, pod, container) (kube_pod_container_resource_limits{resource="memory",job="kube-state-metrics"})`},
	}
	for _, tt := range tests {
		t.Run(tt.metric, func(t *testing.T) {
			expr, err := buildAlertExpression(AlertRuleParams{
				ComponentUID: "c", ProjectUID: "p", EnvironmentUID: "e",
				Metric: tt.metric, Window: "5m", Operator: "lt", Threshold: 50,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			for _, want := range []string{tt.usage, tt.limits, " * 100 < 50"} {
				if !strings.Contains(expr, want) {
					t.Errorf("expression missing %q:\n%s", want, expr)
				}
			}
			if got := strings.Count(expr, "on (namespace, pod) group_left("); got != 2 {
				t.Errorf("expected both joins on (namespace, pod), got %d:\n%s", got, expr)
			}
			if strings.Contains(expr, "on (pod)") {
				t.Errorf("expression must not join on pod alone:\n%s", expr)
			}
		})
	}
}

func TestObjectName(t *testing.T) {
	a := ObjectName("tenant-a", "api-development-1a2b3c4d-cpu-high")
	b := ObjectName("tenant-b", "api-development-1a2b3c4d-cpu-high")
	if a == b {
		t.Fatalf("same rule name in different namespaces must map to different objects, both got %q", a)
	}
	if a != ObjectName("tenant-a", "api-development-1a2b3c4d-cpu-high") {
		t.Fatalf("ObjectName must be deterministic")
	}
	if !strings.HasPrefix(a, "api-development-1a2b3c4d-cpu-high-") {
		t.Errorf("expected the rule name as prefix, got %q", a)
	}

	long := ObjectName("ns", strings.Repeat("a", 250)+".b")
	if len(long) > maxObjectNameLength {
		t.Errorf("expected at most %d characters, got %d", maxObjectNameLength, len(long))
	}
	if errs := validation.IsDNS1123Subdomain(long); len(errs) > 0 {
		t.Errorf("expected a valid object name, got %q: %v", long, errs)
	}
	dotted := ObjectName("ns", strings.Repeat("a", 241)+".bcd")
	if errs := validation.IsDNS1123Subdomain(dotted); len(errs) > 0 {
		t.Errorf("expected a valid object name, got %q: %v", dotted, errs)
	}
}

func TestRuleIdentity(t *testing.T) {
	params := AlertRuleParams{
		Name: "cpu-high", Namespace: "tenant-a", ComponentUID: "c5f0a8d3-7e2b-4d9c-a1f4-6b8e3c0d5a7f",
		ProjectUID: "d6a1b9e4-8f3c-4e0d-b2a5-7c9f4d1e6b8a", EnvironmentUID: "e7b2c0f5-9a4d-4f1e-c3b6-8d0a5e2f7c9b",
		Metric: MetricTypeCPUUsage, Enabled: true, Window: "5m", Interval: "1m", Operator: "gt", Threshold: 80,
	}
	rule, err := BuildPrometheusRule(params, "monitoring")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	ns, name := RuleIdentity(rule)
	if ns != "tenant-a" || name != "cpu-high" {
		t.Errorf("expected tenant-a/cpu-high, got %s/%s", ns, name)
	}
}

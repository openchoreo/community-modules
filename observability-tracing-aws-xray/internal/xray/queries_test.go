// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package xray

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestBuildFilterExpression_AllFields(t *testing.T) {
	scope := Scope{
		Namespace:     "my-namespace",
		ProjectID:     "proj-123",
		ComponentID:   "comp-456",
		EnvironmentID: "env-789",
	}

	expr := buildFilterExpression(scope)

	expected := []string{
		`annotation[openchoreo.dev_namespace] = "my-namespace"`,
		`annotation[openchoreo.dev_project_uid] = "proj-123"`,
		`annotation[openchoreo.dev_component_uid] = "comp-456"`,
		`annotation[openchoreo.dev_environment_uid] = "env-789"`,
	}

	for _, want := range expected {
		if !contains(expr, want) {
			t.Errorf("expected filter expression to contain %q, got %q", want, expr)
		}
	}
}

func TestBuildFilterExpression_NamespaceOnly(t *testing.T) {
	scope := Scope{
		Namespace: "test-ns",
	}

	expr := buildFilterExpression(scope)
	want := `annotation[openchoreo.dev_namespace] = "test-ns"`
	if expr != want {
		t.Errorf("expected %q, got %q", want, expr)
	}
}

func TestBuildFilterExpression_Empty(t *testing.T) {
	scope := Scope{}
	expr := buildFilterExpression(scope)
	if expr != "" {
		t.Errorf("expected empty filter expression, got %q", expr)
	}
}

func TestToXRayTraceID_OTLPFormat(t *testing.T) {
	otlpID := "5759e988bd862e3fe1be46a994272793"
	got := toXRayTraceID(otlpID)
	want := "1-5759e988-bd862e3fe1be46a994272793"
	if got != want {
		t.Errorf("toXRayTraceID(%q) = %q, want %q", otlpID, got, want)
	}
}

func TestToXRayTraceID_AlreadyXRayFormat(t *testing.T) {
	xrayID := "1-5759e988-bd862e3fe1be46a994272793"
	got := toXRayTraceID(xrayID)
	if got != xrayID {
		t.Errorf("toXRayTraceID(%q) = %q, want %q", xrayID, got, xrayID)
	}
}

func TestFromXRayTraceID(t *testing.T) {
	xrayID := "1-5759e988-bd862e3fe1be46a994272793"
	got := fromXRayTraceID(xrayID)
	want := "5759e988bd862e3fe1be46a994272793"
	if got != want {
		t.Errorf("fromXRayTraceID(%q) = %q, want %q", xrayID, got, want)
	}
}

func TestFromXRayTraceID_NonXRayFormat(t *testing.T) {
	plainID := "5759e988bd862e3fe1be46a994272793"
	got := fromXRayTraceID(plainID)
	if got != plainID {
		t.Errorf("fromXRayTraceID(%q) = %q, want %q", plainID, got, plainID)
	}
}

func TestSegmentStatus(t *testing.T) {
	tests := []struct {
		name     string
		seg      xraySegment
		expected string
	}{
		{"fault", xraySegment{Fault: true, EndTime: json.Number("1.0")}, "error"},
		{"error", xraySegment{Error: true, EndTime: json.Number("1.0")}, "error"},
		{"throttle", xraySegment{Throttle: true, EndTime: json.Number("1.0")}, "error"},
		// X-Ray records no OK status, so only the collector-preserved status says ok.
		{"finished without error flag", xraySegment{EndTime: json.Number("1.0")}, "unset"},
		{"in progress", xraySegment{}, "unset"},
		{"preserved ok", xraySegment{Metadata: map[string]interface{}{"default": map[string]interface{}{spanStatusAttribute: "ok"}}}, "ok"},
		{"preserved unset wins over http fault", xraySegment{Fault: true, Metadata: map[string]interface{}{"default": map[string]interface{}{spanStatusAttribute: "unset"}}}, "unset"},
		{"preserved error", xraySegment{Metadata: map[string]interface{}{"default": map[string]interface{}{spanStatusAttribute: "error"}}}, "error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := segmentStatus(&tt.seg)
			if got != tt.expected {
				t.Errorf("segmentStatus() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestSegmentStatusMessage(t *testing.T) {
	tests := []struct {
		name     string
		seg      xraySegment
		expected string
	}{
		{
			name:     "no cause",
			seg:      xraySegment{},
			expected: "",
		},
		{
			name:     "cause is a segment reference string",
			seg:      xraySegment{Cause: json.RawMessage(`"3f8a1c9e2b7d4a60"`)},
			expected: "",
		},
		{
			name:     "exception message",
			seg:      xraySegment{Cause: json.RawMessage(`{"exceptions":[{"id":"a1","message":"connection refused","type":"ConnectionError"}]}`)},
			expected: "connection refused",
		},
		{
			name:     "falls back to exception type",
			seg:      xraySegment{Cause: json.RawMessage(`{"exceptions":[{"id":"a1","type":"java.lang.RuntimeException"}]}`)},
			expected: "java.lang.RuntimeException",
		},
		{
			name:     "first populated exception wins",
			seg:      xraySegment{Cause: json.RawMessage(`{"exceptions":[{"id":"a1"},{"id":"a2","message":"downstream 503"}]}`)},
			expected: "downstream 503",
		},
		{
			name:     "cause object without exceptions",
			seg:      xraySegment{Cause: json.RawMessage(`{"working_directory":"/app"}`)},
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := segmentStatusMessage(&tt.seg)
			if got != tt.expected {
				t.Errorf("segmentStatusMessage() = %q, want %q", got, tt.expected)
			}
		})
	}
}

// Span details return the span attributes under the keys the span was exported
// with, as the OpenSearch adapter does, and keep the segment metadata out of the
// resource attributes.
func TestSegmentToSpanDetail_AttributeMaps(t *testing.T) {
	seg := xraySegment{
		ID:        "sub1",
		Name:      "api.openai.com",
		Type:      "subsegment",
		Namespace: "remote",
		StartTime: json.Number("1465510988.1"),
		EndTime:   json.Number("1465510988.3"),
		Error:     true,
		Cause:     json.RawMessage(`{"exceptions":[{"id":"a1","message":"404 Not Found"}]}`),
		User:      "alice",
		Annotations: map[string]interface{}{
			"openchoreo.dev_namespace": "default",
			"tenant_tier":              "gold",
		},
		HTTP: map[string]interface{}{
			"request":  map[string]interface{}{"method": "POST", "url": "https://api.openai.com/v1/chat"},
			"response": map[string]interface{}{"status": 404},
		},
		SQL: map[string]interface{}{
			"database_type": "postgresql", "sanitized_query": "SELECT 1", "connection_string": "localhost/orders",
		},
		AWS: map[string]interface{}{"xray": map[string]interface{}{"sdk": "opentelemetry"}},
		Metadata: map[string]interface{}{
			"default": map[string]interface{}{
				"otel.resource.service.name": "frontend",
				"gen_ai.request.model":       "gpt-4o",
				"gen_ai.usage.input_tokens":  float64(12),
				"gen_ai.prompt.0.content":    "hello",
				"crewai.crew.tasks":          []interface{}{"a", "b"},
				"traceloop.entity.input":     map[string]interface{}{"q": "hi"},
				spanNameAttribute:            "openai.chat",
				spanKindAttribute:            "Client",
				spanStatusAttribute:          "error",
				spanStatusMessageAttribute:   "model not found",
			},
			"custom": map[string]interface{}{"ignored": true},
		},
	}

	detail := segmentToSpanDetail(&seg, "seg1", segmentResource{}, true)

	if detail.SpanName != "openai.chat" || detail.SpanKind != "CLIENT" {
		t.Errorf("name, kind = %q, %q, want the preserved openai.chat, CLIENT", detail.SpanName, detail.SpanKind)
	}
	if detail.Status != "error" || detail.StatusMessage != "model not found" {
		t.Errorf("status = %q/%q, want error with the preserved description", detail.Status, detail.StatusMessage)
	}

	want := map[string]interface{}{
		"gen_ai.request.model":      "gpt-4o",
		"gen_ai.usage.input_tokens": float64(12),
		"gen_ai.prompt.0.content":   "hello",
		"crewai.crew.tasks":         []interface{}{"a", "b"},
		"traceloop.entity.input":    map[string]interface{}{"q": "hi"},
		"tenant_tier":               "gold",
		"http.request.method":       "POST",
		"url.full":                  "https://api.openai.com/v1/chat",
		"http.response.status_code": 404,
		"db.system.name":            "postgresql",
		"db.query.text":             "SELECT 1",
		"db.namespace":              "orders",
		"enduser.id":                "alice",
	}
	if !reflect.DeepEqual(detail.Attributes, want) {
		t.Errorf("attributes =\n%#v\nwant\n%#v", detail.Attributes, want)
	}

	wantResource := map[string]interface{}{
		"aws.xray.sdk":             "opentelemetry",
		"openchoreo.dev/namespace": "default",
	}
	if !reflect.DeepEqual(detail.ResourceAttributes, wantResource) {
		t.Errorf("resource attributes = %#v, want %#v", detail.ResourceAttributes, wantResource)
	}
}

// preservedSegment is a client span's segment as the exporter writes it once
// the collector preserves the consumed attributes: the http block renames them,
// the snapshot holds them as they were exported.
func preservedSegment(snapshot map[string]interface{}) xraySegment {
	return xraySegment{
		ID:        "sub1",
		Name:      "db.local",
		Namespace: "remote",
		User:      "alice",
		Annotations: map[string]interface{}{
			"openchoreo.dev_namespace": "default",
		},
		HTTP: map[string]interface{}{
			"request":  map[string]interface{}{"method": "GET", "url": "https://tools.example.com/search", "client_ip": "10.0.0.5"},
			"response": map[string]interface{}{"status": 200},
		},
		Metadata: map[string]interface{}{
			"default": map[string]interface{}{
				"otel.resource.service.name": "frontend",
				"gen_ai.request.model":       "gpt-4o",
				spanKindAttribute:            "Client",
				spanAttributesAttribute:      snapshot,
			},
		},
	}
}

// With the copy the collector preserves, the consumed attributes come back
// under the keys and with the values the span was exported with, and the http
// and sql blocks and the user are not mapped back a second time.
func TestBuildSpanAttributes_PreservedAttributes(t *testing.T) {
	seg := preservedSegment(map[string]interface{}{
		"http.method":          "GET",
		"http.url":             "https://tools.example.com/search",
		"http.status_code":     float64(200),
		"network.peer.address": "10.0.0.5",
		"server.address":       "tools.example.com",
		"server.port":          float64(443),
		"rpc.method":           "Do",
		"enduser.id":           "alice",
	})

	want := map[string]interface{}{
		"http.method":          "GET",
		"http.url":             "https://tools.example.com/search",
		"http.status_code":     float64(200),
		"network.peer.address": "10.0.0.5",
		"server.address":       "tools.example.com",
		"server.port":          float64(443),
		"rpc.method":           "Do",
		"enduser.id":           "alice",
		"gen_ai.request.model": "gpt-4o",
	}
	if got := buildSpanAttributes(&seg, spanKindClient); !reflect.DeepEqual(got, want) {
		t.Errorf("attributes =\n%#v\nwant\n%#v", got, want)
	}
}

// The exporter moves the AWS SDK attributes of a span into the segment's aws
// block, which is returned in the resource attributes. With the copy the
// collector preserves, they also come back in the span attributes under the
// keys the span was exported with, next to the attributes the exporter leaves
// in place.
func TestSegmentToSpanDetail_AWSSDKAttributes(t *testing.T) {
	seg := xraySegment{
		ID:        "sub1",
		Name:      "DynamoDB",
		Namespace: "aws",
		StartTime: json.Number("1465510988.1"),
		EndTime:   json.Number("1465510988.3"),
		Annotations: map[string]interface{}{
			"openchoreo.dev_namespace": "default",
		},
		AWS: map[string]interface{}{
			"operation": "GetItem", "region": "eu-north-1", "request_id": "REQ-123",
			"account_id": "123456789012", "table_name": "orders",
		},
		Metadata: map[string]interface{}{
			"default": map[string]interface{}{
				"rpc.system":      "aws-api",
				"rpc.service":     "DynamoDB",
				"aws.s3.bucket":   "left-in-place",
				spanNameAttribute: "DynamoDB.GetItem",
				spanKindAttribute: "Client",
				spanAttributesAttribute: map[string]interface{}{
					"rpc.method":     "GetItem",
					"aws.operation":  "GetItem",
					"aws.region":     "eu-north-1",
					"aws.request_id": "REQ-123",
					"aws.account_id": "123456789012",
					"aws.table.name": "orders",
				},
			},
		},
	}

	detail := segmentToSpanDetail(&seg, "seg1", segmentResource{}, true)

	want := map[string]interface{}{
		"rpc.system":     "aws-api",
		"rpc.service":    "DynamoDB",
		"rpc.method":     "GetItem",
		"aws.operation":  "GetItem",
		"aws.region":     "eu-north-1",
		"aws.request_id": "REQ-123",
		"aws.account_id": "123456789012",
		"aws.table.name": "orders",
		"aws.s3.bucket":  "left-in-place",
	}
	if !reflect.DeepEqual(detail.Attributes, want) {
		t.Errorf("attributes =\n%#v\nwant\n%#v", detail.Attributes, want)
	}

	wantResource := map[string]interface{}{
		"aws.operation":            "GetItem",
		"aws.region":               "eu-north-1",
		"aws.request_id":           "REQ-123",
		"aws.account_id":           "123456789012",
		"aws.table_name":           "orders",
		"openchoreo.dev/namespace": "default",
	}
	if !reflect.DeepEqual(detail.ResourceAttributes, wantResource) {
		t.Errorf("resource attributes = %#v, want %#v", detail.ResourceAttributes, wantResource)
	}
}

// The collector keeps the SQL text keys with an empty value. The text comes
// back from the sql block for an SQL database, and from the segment metadata
// for any other database, where the exporter leaves the attribute in place.
func TestBuildSpanAttributes_RestoresSQLText(t *testing.T) {
	tests := []struct {
		name     string
		snapshot map[string]interface{}
		sql      map[string]interface{}
		metadata map[string]interface{}
		want     map[string]interface{}
	}{
		{
			name:     "sql database, earlier conventions",
			snapshot: map[string]interface{}{"db.system": "postgresql", "db.name": "orders", "db.user": "app", "db.statement": ""},
			sql:      map[string]interface{}{"database_type": "postgresql", "sanitized_query": "SELECT 1", "connection_string": "localhost/orders", "user": "app"},
			want:     map[string]interface{}{"db.system": "postgresql", "db.name": "orders", "db.user": "app", "db.statement": "SELECT 1"},
		},
		{
			name:     "sql database, current conventions",
			snapshot: map[string]interface{}{"db.system.name": "postgresql", "db.namespace": "orders", "db.query.text": ""},
			sql:      map[string]interface{}{"database_type": "postgresql", "sanitized_query": "SELECT 1", "connection_string": "localhost/orders"},
			want:     map[string]interface{}{"db.system.name": "postgresql", "db.namespace": "orders", "db.query.text": "SELECT 1"},
		},
		{
			name:     "sql database, both conventions",
			snapshot: map[string]interface{}{"db.system": "mysql", "db.system.name": "mysql", "db.statement": "", "db.query.text": ""},
			sql:      map[string]interface{}{"database_type": "mysql", "sanitized_query": "SELECT 1"},
			want:     map[string]interface{}{"db.system": "mysql", "db.system.name": "mysql", "db.statement": "SELECT 1", "db.query.text": "SELECT 1"},
		},
		{
			// The exporter stores db.query.text only, so the collector keeps a
			// db.statement that differs from it.
			name:     "sql database, both conventions with different text",
			snapshot: map[string]interface{}{"db.system": "mysql", "db.system.name": "mysql", "db.statement": "SELECT legacy", "db.query.text": ""},
			sql:      map[string]interface{}{"database_type": "mysql", "sanitized_query": "SELECT current"},
			want:     map[string]interface{}{"db.system": "mysql", "db.system.name": "mysql", "db.statement": "SELECT legacy", "db.query.text": "SELECT current"},
		},
		{
			name:     "other database",
			snapshot: map[string]interface{}{"db.system": "mongodb", "db.statement": ""},
			metadata: map[string]interface{}{"db.system": "mongodb", "db.statement": `{"find":"users"}`},
			want:     map[string]interface{}{"db.system": "mongodb", "db.statement": `{"find":"users"}`},
		},
		{
			name:     "no text recorded",
			snapshot: map[string]interface{}{"db.system": "postgresql", "db.statement": ""},
			sql:      map[string]interface{}{"database_type": "postgresql", "sanitized_query": ""},
			want:     map[string]interface{}{"db.system": "postgresql"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defaults := map[string]interface{}{spanAttributesAttribute: tt.snapshot}
			for k, v := range tt.metadata {
				defaults[k] = v
			}
			seg := xraySegment{SQL: tt.sql, Metadata: map[string]interface{}{"default": defaults}}
			if got := buildSpanAttributes(&seg, spanKindClient); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("attributes =\n%#v\nwant\n%#v", got, tt.want)
			}
		})
	}
}

// A span recorded without the preserved copy gets client_ip back as the
// attribute the exporter read it from: the client address on a server span or
// when the exporter marked it as forwarded, the network peer otherwise.
func TestHTTPAttributes_ClientIP(t *testing.T) {
	tests := []struct {
		name      string
		kind      string
		forwarded bool
		wantKey   string
	}{
		{"server span", spanKindServer, false, "client.address"},
		{"client span", spanKindClient, false, "network.peer.address"},
		{"client span with a forwarded address", spanKindClient, true, "client.address"},
		{"internal span", spanKindInternal, false, "network.peer.address"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := map[string]interface{}{"method": "GET", "client_ip": "10.0.0.5"}
			if tt.forwarded {
				request["x_forwarded_for"] = true
			}
			got := httpAttributes(map[string]interface{}{"request": request}, tt.kind)
			want := map[string]interface{}{"http.request.method": "GET", tt.wantKey: "10.0.0.5"}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("attributes = %#v, want %#v", got, want)
			}
		})
	}
}

// The exporter writes a cause for every exception event, also on a span that
// did not fail, and stores the exception in place of the status description.
// Only an error status carries a message, in the span list and in the span
// details. A span whose error status the collector preserved returns the
// description preserved with it, as the OpenSearch adapter returns it. A span
// recorded without them returns the message of its cause.
func TestStatusMessage(t *testing.T) {
	cause := json.RawMessage(`{"exceptions":[{"id":"a1","message":"connection reset","type":"SocketException"}]}`)
	preserved := func(fields map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"default": fields}
	}
	tests := []struct {
		name        string
		seg         xraySegment
		wantStatus  string
		wantMessage string
	}{
		{
			"unset with a handled exception",
			xraySegment{Cause: cause, Metadata: preserved(map[string]interface{}{spanStatusAttribute: "unset"})},
			"unset", "",
		},
		{
			"ok with a handled exception",
			xraySegment{Cause: cause, Metadata: preserved(map[string]interface{}{spanStatusAttribute: "ok"})},
			"ok", "",
		},
		{
			"error with a description and an exception",
			xraySegment{Cause: cause, Metadata: preserved(map[string]interface{}{
				spanStatusAttribute: "error", spanStatusMessageAttribute: "checkout failed",
			})},
			"error", "checkout failed",
		},
		{
			"error with an exception and no description",
			xraySegment{Cause: cause, Metadata: preserved(map[string]interface{}{spanStatusAttribute: "error"})},
			"error", "",
		},
		{
			"a description is not returned without an error status",
			xraySegment{Fault: true, Cause: cause, Metadata: preserved(map[string]interface{}{
				spanStatusAttribute: "unset", spanStatusMessageAttribute: "checkout failed",
			})},
			"unset", "",
		},
		{
			"recorded without the preserved fields",
			xraySegment{Fault: true, Cause: cause},
			"error", "connection reset",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.seg.ID = "sub1"
			entry := segmentToSpanEntry(&tt.seg, "seg1", false, segmentResource{}, true)
			if entry.Status != tt.wantStatus || entry.StatusMessage != tt.wantMessage {
				t.Errorf("span entry status = %q/%q, want %q/%q", entry.Status, entry.StatusMessage, tt.wantStatus, tt.wantMessage)
			}
			detail := segmentToSpanDetail(&tt.seg, "seg1", segmentResource{}, true)
			if detail.Status != tt.wantStatus || detail.StatusMessage != tt.wantMessage {
				t.Errorf("span detail status = %q/%q, want %q/%q", detail.Status, detail.StatusMessage, tt.wantStatus, tt.wantMessage)
			}
			if _, ok := detail.Attributes[spanStatusMessageAttribute]; ok {
				t.Errorf("the preserved status description is returned as a span attribute: %v", detail.Attributes)
			}
		})
	}
}

// Without the fields the collector preserves, the span keeps the segment name.
func TestSegmentSpanName(t *testing.T) {
	if got := segmentSpanName(&xraySegment{Name: "frontend-svc"}); got != "frontend-svc" {
		t.Errorf("segmentSpanName() = %q, want the segment name", got)
	}
	seg := xraySegment{Name: "frontend-svc", Metadata: map[string]interface{}{"default": map[string]interface{}{spanNameAttribute: "GET /api"}}}
	if got := segmentSpanName(&seg); got != "GET /api" {
		t.Errorf("segmentSpanName() = %q, want the preserved span name", got)
	}
}

func TestSegmentKind(t *testing.T) {
	tests := []struct {
		name         string
		seg          xraySegment
		isSubsegment bool
		expected     string
	}{
		{"server with origin", xraySegment{Origin: "AWS::EKS::Container"}, false, "SERVER"},
		{"client subsegment", xraySegment{Type: "subsegment", Namespace: "remote"}, false, "CLIENT"},
		{"aws subsegment", xraySegment{Type: "subsegment", Namespace: "aws"}, false, "CLIENT"},
		{"internal subsegment", xraySegment{Type: "subsegment"}, false, "INTERNAL"},
		{"default server", xraySegment{}, false, "SERVER"},
		// Subsegments nested in a parent segment document carry no `type` field,
		// so the structural position is the only signal.
		{"nested remote subsegment without type", xraySegment{Namespace: "remote"}, true, "CLIENT"},
		{"nested aws subsegment without type", xraySegment{Namespace: "aws"}, true, "CLIENT"},
		{"nested subsegment without type or namespace", xraySegment{}, true, "INTERNAL"},
		// A parentless client span is a top-level segment with the remote namespace.
		{"top-level remote segment", xraySegment{Namespace: "remote"}, false, "CLIENT"},
		// The exporter sets an AWS origin on every span of an AWS resource.
		{"subsegment with origin", xraySegment{Origin: "AWS::EKS::Container"}, true, "INTERNAL"},
		{"preserved kind wins", xraySegment{Metadata: map[string]interface{}{"default": map[string]interface{}{spanKindAttribute: "Internal"}}}, false, "INTERNAL"},
		{"preserved consumer", xraySegment{Namespace: "remote", Metadata: map[string]interface{}{"default": map[string]interface{}{spanKindAttribute: "Consumer"}}}, true, "CONSUMER"},
		// A span exported without a kind is internal, whatever its segment looks like.
		{"preserved unspecified", xraySegment{Metadata: map[string]interface{}{"default": map[string]interface{}{spanKindAttribute: "Unspecified"}}}, false, "INTERNAL"},
		// Anything that is not a span kind is ignored in favour of the segment.
		{"preserved unknown value", xraySegment{Namespace: "remote", Metadata: map[string]interface{}{"default": map[string]interface{}{spanKindAttribute: "sideways"}}}, true, "CLIENT"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := segmentKind(&tt.seg, tt.isSubsegment)
			if got != tt.expected {
				t.Errorf("segmentKind() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestExtractStartTimeFromXRayID(t *testing.T) {
	id := "1-5759e988-bd862e3fe1be46a994272793"
	ts := extractStartTimeFromXRayID(&id)
	if ts.IsZero() {
		t.Fatal("expected non-zero time")
	}
	if ts.Unix() != 0x5759e988 {
		t.Errorf("expected Unix timestamp 0x5759e988, got %d", ts.Unix())
	}
}

func TestExtractStartTimeFromXRayID_InvalidFormat(t *testing.T) {
	id := "not-an-xray-id"
	ts := extractStartTimeFromXRayID(&id)
	if !ts.IsZero() {
		t.Errorf("expected zero time for invalid format, got %v", ts)
	}
}

func TestJSONNumberToNanos(t *testing.T) {
	tests := []struct {
		name string
		in   json.Number
		want int64
	}{
		{
			name: "plain decimal",
			in:   json.Number("1778478205.001234567"),
			want: 1778478205001234567,
		},
		{
			name: "scientific notation",
			in:   json.Number("1.778478205001234567e+09"),
			want: 1778478205001234567,
		},
		{
			name: "truncates beyond nanoseconds",
			in:   json.Number("1778478205.0012345678"),
			want: 1778478205001234567,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := jsonNumberToNanos(tt.in); got != tt.want {
				t.Errorf("jsonNumberToNanos(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestFlattenMap(t *testing.T) {
	m := map[string]interface{}{
		"method":  "GET",
		"url":     "https://example.com",
		"request": map[string]interface{}{"content_length": 100},
	}

	result := flattenMap("http", m)

	if v, ok := result["http.method"]; !ok || v != "GET" {
		t.Errorf("expected http.method=GET, got %v", v)
	}
	if v, ok := result["http.url"]; !ok || v != "https://example.com" {
		t.Errorf("expected http.url, got %v", v)
	}
	if v, ok := result["http.request.content_length"]; !ok || v != 100 {
		t.Errorf("expected http.request.content_length=100, got %v", v)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchSubstring(s, substr)
}

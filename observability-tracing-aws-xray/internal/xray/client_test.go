// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/aws-sdk-go-v2/service/xray"
	xraytypes "github.com/aws/aws-sdk-go-v2/service/xray/types"
)

type mockXRayClient struct {
	getSummariesFn   func(context.Context, *xray.GetTraceSummariesInput, ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error)
	batchGetTracesFn func(context.Context, *xray.BatchGetTracesInput, ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error)
}

func (m *mockXRayClient) GetTraceSummaries(ctx context.Context, input *xray.GetTraceSummariesInput, opts ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
	if m.getSummariesFn != nil {
		return m.getSummariesFn(ctx, input, opts...)
	}
	return &xray.GetTraceSummariesOutput{}, nil
}

func (m *mockXRayClient) BatchGetTraces(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
	if m.batchGetTracesFn != nil {
		return m.batchGetTracesFn(ctx, input, opts...)
	}
	return &xray.BatchGetTracesOutput{}, nil
}

type mockSTSClient struct{}

func (m *mockSTSClient) GetCallerIdentity(ctx context.Context, input *sts.GetCallerIdentityInput, opts ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{
		Account: aws.String("123456789012"),
		Arn:     aws.String("arn:aws:iam::123456789012:user/test"),
		UserId:  aws.String("AIDEXAMPLE"),
	}, nil
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestPing(t *testing.T) {
	client := NewClientWithAWS(&mockXRayClient{}, &mockSTSClient{}, testLogger())
	err := client.Ping(context.Background())
	if err != nil {
		t.Fatalf("unexpected ping error: %v", err)
	}
}

func TestGetTraces_Empty(t *testing.T) {
	mock := &mockXRayClient{
		getSummariesFn: func(ctx context.Context, input *xray.GetTraceSummariesInput, opts ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
			return &xray.GetTraceSummariesOutput{
				TraceSummaries: []xraytypes.TraceSummary{},
			}, nil
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	result, err := client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Now().Add(-1 * time.Hour),
		EndTime:   time.Now(),
		Scope:     Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Traces) != 0 {
		t.Errorf("expected 0 traces, got %d", len(result.Traces))
	}
}

// summariesOf returns a GetTraceSummaries mock that lists the given X-Ray trace IDs.
func summariesOf(ids ...string) func(context.Context, *xray.GetTraceSummariesInput, ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
	return func(context.Context, *xray.GetTraceSummariesInput, ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
		out := &xray.GetTraceSummariesOutput{}
		for _, id := range ids {
			out.TraceSummaries = append(out.TraceSummaries, xraytypes.TraceSummary{Id: aws.String(id)})
		}
		return out, nil
	}
}

// tracesOf returns a BatchGetTraces mock that serves, for each requested ID in
// docs, a trace made of those segment documents.
func tracesOf(t *testing.T, docs map[string][]map[string]interface{}) func(context.Context, *xray.BatchGetTracesInput, ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
	t.Helper()
	return func(_ context.Context, input *xray.BatchGetTracesInput, _ ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
		out := &xray.BatchGetTracesOutput{}
		for _, id := range input.TraceIds {
			segs, ok := docs[id]
			if !ok {
				continue
			}
			trace := xraytypes.Trace{Id: aws.String(id)}
			for _, seg := range segs {
				doc, err := json.Marshal(seg)
				if err != nil {
					t.Fatalf("marshal segment: %v", err)
				}
				trace.Segments = append(trace.Segments, xraytypes.Segment{Document: aws.String(string(doc))})
			}
			out.Traces = append(out.Traces, trace)
		}
		return out, nil
	}
}

// rootSegmentTraces returns a BatchGetTraces mock that serves every requested
// trace as one parentless segment with the given annotations, starting at the
// time in its trace ID.
func rootSegmentTraces(annotations map[string]interface{}) func(context.Context, *xray.BatchGetTracesInput, ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
	return func(_ context.Context, input *xray.BatchGetTracesInput, _ ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
		out := &xray.BatchGetTracesOutput{}
		for _, id := range input.TraceIds {
			start := float64(extractStartTimeFromXRayID(aws.String(id)).Unix())
			doc, _ := json.Marshal(map[string]interface{}{
				"id": "root-" + id, "name": "root", "trace_id": id,
				"start_time": start, "end_time": start + 0.5, "annotations": annotations,
			})
			out.Traces = append(out.Traces, xraytypes.Trace{
				Id:       aws.String(id),
				Segments: []xraytypes.Segment{{Document: aws.String(string(doc))}},
			})
		}
		return out, nil
	}
}

const summaryTestTraceID = "1-5759e988-bd862e3fe1be46a994272793"

// The trace entry is built from the spans that match the scope and time range,
// as the OpenSearch adapter builds it: the root span is the parentless segment,
// named and typed from the span fields the collector preserves, and the count,
// times and errors cover only the matching spans.
func TestGetTraces_RootSpanAndScopedSummary(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	otherScope := map[string]interface{}{"openchoreo.dev_namespace": "other"}
	root := map[string]interface{}{
		"id": "root1", "name": "frontend-svc", "trace_id": summaryTestTraceID,
		"start_time": 100.0, "end_time": 101.0, "annotations": inScope,
		"metadata": map[string]interface{}{"default": map[string]interface{}{
			spanNameAttribute: "GET /api", spanKindAttribute: "Server", spanStatusAttribute: "unset",
		}},
		"subsegments": []map[string]interface{}{
			{
				"id": "call1", "name": "llm", "start_time": 100.2, "end_time": 100.8, "annotations": inScope,
				"fault":    true,
				"metadata": map[string]interface{}{"default": map[string]interface{}{spanStatusAttribute: "error"}},
			},
			// Another namespace's span widens nothing and is not counted.
			{"id": "foreign1", "name": "x", "start_time": 99.0, "end_time": 105.0, "annotations": otherScope},
		},
	}
	// A downstream service's segment has a parent in scope, so it is not the root.
	child := map[string]interface{}{
		"id": "child1", "name": "backend", "trace_id": summaryTestTraceID, "parent_id": "call1",
		"start_time": 100.3, "end_time": 100.7, "annotations": inScope,
	}

	client := NewClientWithAWS(&mockXRayClient{
		getSummariesFn:   summariesOf(summaryTestTraceID),
		batchGetTracesFn: tracesOf(t, map[string][]map[string]interface{}{summaryTestTraceID: {child, root}}),
	}, &mockSTSClient{}, testLogger())

	result, err := client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Limit: 10,
		Scope: Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Traces) != 1 {
		t.Fatalf("expected 1 trace, got %d", len(result.Traces))
	}
	tr := result.Traces[0]
	if tr.TraceID != "5759e988bd862e3fe1be46a994272793" {
		t.Errorf("trace ID = %q", tr.TraceID)
	}
	if tr.RootSpanID != "root1" || tr.RootSpanName != "GET /api" || tr.TraceName != "GET /api" || tr.RootSpanKind != "SERVER" {
		t.Errorf("root = %q %q %q %q, want root1, GET /api, GET /api, SERVER", tr.RootSpanID, tr.RootSpanName, tr.TraceName, tr.RootSpanKind)
	}
	if tr.SpanCount != 3 {
		t.Errorf("span count = %d, want 3", tr.SpanCount)
	}
	if !tr.StartTime.Equal(time.Unix(100, 0)) || !tr.EndTime.Equal(time.Unix(101, 0)) || tr.DurationNs != int64(time.Second) {
		t.Errorf("times = %s..%s (%d ns), want the root span's", tr.StartTime, tr.EndTime, tr.DurationNs)
	}
	if !tr.HasErrors {
		t.Error("expected the error span to mark the trace")
	}
	if result.Total != 1 {
		t.Errorf("total = %d, want 1", result.Total)
	}
}

// A trace without a root span in the time range is dropped and not counted:
// its parentless span ends after the range, its only recorded span belongs
// under a span X-Ray has not received, or X-Ray returns no segments for it.
func TestGetTraces_DropsTracesWithoutRootSpan(t *testing.T) {
	const (
		keptID       = "1-00000064-000000000000000000000001"
		lateID       = "1-00000064-000000000000000000000002"
		inProgressID = "1-00000064-000000000000000000000003"
		unfetchedID  = "1-00000064-000000000000000000000004"
	)
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	seg := func(id string, start, end float64, parent string) map[string]interface{} {
		s := map[string]interface{}{"id": id, "name": id, "start_time": start, "end_time": end, "annotations": inScope}
		if parent != "" {
			s["parent_id"] = parent
		}
		return s
	}
	inProgress := seg("c3", 100.2, 100.4, "missing")
	inProgress["type"] = "subsegment"
	docs := map[string][]map[string]interface{}{
		keptID: {seg("r1", 100, 101, "")},
		// The root ends after the queried window, and its child does not replace it.
		lateID: {seg("r2", 100, 2000, ""), seg("c2", 100.2, 100.4, "r2")},
		// Only a subsegment was recorded, and the segment it belongs to was not.
		inProgressID: {inProgress},
	}

	client := NewClientWithAWS(&mockXRayClient{
		getSummariesFn:   summariesOf(keptID, lateID, inProgressID, unfetchedID),
		batchGetTracesFn: tracesOf(t, docs),
	}, &mockSTSClient{}, testLogger())

	result, err := client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Limit: 10,
		Scope: Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Traces) != 1 || result.Traces[0].RootSpanID != "r1" {
		t.Fatalf("traces = %+v, want only the trace rooted at r1", result.Traces)
	}
	if result.Total != 1 {
		t.Errorf("total = %d, want 1", result.Total)
	}
}

// A trace that starts outside the search scope is listed with the span through
// which it enters the scope as its root span. The root is picked from the whole
// trace, so a time range that leaves it out drops the trace instead of turning
// one of its inner spans into the root.
func TestGetTraces_RootSpanOfTraceEnteringScope(t *testing.T) {
	compA := map[string]interface{}{"openchoreo.dev_namespace": "test", "openchoreo.dev_component_uid": "a"}
	compB := map[string]interface{}{"openchoreo.dev_namespace": "test", "openchoreo.dev_component_uid": "b"}
	type doc = map[string]interface{}
	seg := func(id, parent string, start, end float64, annotations map[string]interface{}, subsegments ...doc) doc {
		s := doc{"id": id, "name": id, "start_time": start, "end_time": end}
		if parent != "" {
			s["parent_id"] = parent
		}
		if annotations != nil {
			s["annotations"] = annotations
		}
		if len(subsegments) > 0 {
			s["subsegments"] = subsegments
		}
		return s
	}
	kind := func(d doc, kind string) doc {
		d["metadata"] = doc{"default": doc{spanKindAttribute: kind}}
		return d
	}
	subsegment := func(d doc) doc {
		d["type"] = "subsegment"
		return d
	}

	// A gateway without OpenChoreo labels calls component a, which calls component b.
	throughGateway := []doc{
		seg("b1", "a3", 100.4, 100.6, compB, seg("b2", "", 100.45, 100.5, compB)),
		seg("a1", "g2", 100.2, 100.8, compA,
			seg("a2", "", 100.25, 100.3, compA),
			seg("a3", "", 100.3, 100.7, compA)),
		seg("g1", "", 100, 101, nil, seg("g2", "", 100.1, 100.9, nil)),
	}

	tests := []struct {
		name      string
		scope     Scope
		docs      []doc
		wantRoot  string // "" when the trace is dropped
		wantSpans int
	}{
		{
			name: "namespace scope: the first component is the root", scope: Scope{Namespace: "test"},
			docs: throughGateway, wantRoot: "a1", wantSpans: 5,
		},
		{
			name: "scope of the first component", scope: Scope{Namespace: "test", ComponentID: "a"},
			docs: throughGateway, wantRoot: "a1", wantSpans: 3,
		},
		{
			name: "scope of a component that another component calls", scope: Scope{Namespace: "test", ComponentID: "b"},
			docs: throughGateway, wantRoot: "b1", wantSpans: 2,
		},
		{
			name: "the caller of a server span exported nothing", scope: Scope{Namespace: "test"},
			docs: []doc{seg("a1", "missing", 100, 101, compA)}, wantRoot: "a1", wantSpans: 1,
		},
		{
			name: "the producer of a consumer span exported nothing", scope: Scope{Namespace: "test"},
			docs: []doc{kind(seg("a1", "missing", 100, 101, compA), "Consumer")}, wantRoot: "a1", wantSpans: 1,
		},
		{
			name: "a client span whose parent is not recorded is not a root", scope: Scope{Namespace: "test"},
			docs: []doc{kind(subsegment(seg("a3", "missing", 100, 101, compA)), "Client")},
		},
		{
			name: "an internal span whose parent is not recorded is not a root, nor is its child", scope: Scope{Namespace: "test"},
			docs: []doc{subsegment(seg("a2", "missing", 100, 101, compA, seg("a4", "", 100.2, 100.4, compA)))},
		},
		{
			name: "the entry span ends after the time range", scope: Scope{Namespace: "test"},
			docs: []doc{
				seg("g1", "", 100, 101, nil),
				seg("a1", "g1", 100.2, 2000, compA,
					seg("a2", "", 100.25, 100.3, compA),
					seg("a3", "", 100.3, 2000, compA)),
				// In the time range, under a span of the scope that is not, and
				// first by a clock that runs behind.
				seg("b1", "a3", 100.1, 100.6, compB),
			},
		},
		{
			name: "the trace starts in scope with a span that ends after the time range", scope: Scope{Namespace: "test"},
			docs: []doc{
				seg("a1", "", 100, 2000, compA),
				seg("x1", "a1", 100.1, 100.9, nil),
				seg("b1", "x1", 100.2, 100.8, compB),
			},
		},
		{
			name: "the earliest of two entry spans is the root", scope: Scope{Namespace: "test"},
			docs: []doc{
				seg("g1", "", 100, 101, nil),
				seg("a1", "g1", 100.3, 100.8, compA),
				seg("b1", "g1", 100.2, 100.6, compB),
			},
			wantRoot: "b1", wantSpans: 2,
		},
		{
			name: "a parentless span in scope stays the root", scope: Scope{Namespace: "test"},
			docs: []doc{
				seg("a1", "", 100, 101, compA),
				seg("x1", "a1", 100.1, 100.9, nil),
				// A clock that runs behind puts the span that re-enters the scope first.
				seg("b1", "x1", 99.9, 100.5, compB),
			},
			wantRoot: "a1", wantSpans: 2,
		},
		{
			name: "the earliest of two parentless spans is the root", scope: Scope{Namespace: "test"},
			docs: []doc{
				seg("b1", "", 100.5, 100.8, compB),
				seg("a1", "", 100, 100.4, compA),
			},
			wantRoot: "a1", wantSpans: 2,
		},
		{
			name: "the earliest of two parentless spans ends after the time range", scope: Scope{Namespace: "test"},
			docs: []doc{
				seg("a1", "", 100, 2000, compA),
				// In the time range, and not the root in place of the first.
				seg("b1", "", 100.5, 100.8, compB),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := NewClientWithAWS(&mockXRayClient{
				getSummariesFn:   summariesOf(summaryTestTraceID),
				batchGetTracesFn: tracesOf(t, map[string][]map[string]interface{}{summaryTestTraceID: tt.docs}),
			}, &mockSTSClient{}, testLogger())

			result, err := client.GetTraces(context.Background(), TracesQueryParams{
				StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Limit: 10, Scope: tt.scope,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantRoot == "" {
				if len(result.Traces) != 0 || result.Total != 0 {
					t.Fatalf("traces, total = %+v, %d, want the trace dropped", result.Traces, result.Total)
				}
				return
			}
			if len(result.Traces) != 1 {
				t.Fatalf("traces = %+v, want one rooted at %s", result.Traces, tt.wantRoot)
			}
			if tr := result.Traces[0]; tr.RootSpanID != tt.wantRoot || tr.SpanCount != tt.wantSpans {
				t.Errorf("root, span count = %s, %d, want %s, %d", tr.RootSpanID, tr.SpanCount, tt.wantRoot, tt.wantSpans)
			}
		})
	}
}

// A BatchGetTraces call that keeps failing fails the list, after one retry.
func TestGetTraces_BatchGetTracesError(t *testing.T) {
	calls := 0
	client := NewClientWithAWS(&mockXRayClient{
		getSummariesFn: summariesOf(summaryTestTraceID),
		batchGetTracesFn: func(context.Context, *xray.BatchGetTracesInput, ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			calls++
			return nil, errors.New("throttled")
		},
	}, &mockSTSClient{}, testLogger())
	client.batchRetryDelay = 0

	if _, err := client.GetTraces(context.Background(), TracesQueryParams{Scope: Scope{Namespace: "test"}}); err == nil {
		t.Fatal("expected an error when the traces cannot be read")
	}
	if calls != 2 {
		t.Errorf("BatchGetTraces calls = %d, want the call and one retry", calls)
	}
}

// One failed BatchGetTraces call does not fail the list: it is retried once.
func TestGetTraces_RetriesFailedBatchOnce(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	serve := rootSegmentTraces(inScope)
	calls := 0
	client := NewClientWithAWS(&mockXRayClient{
		getSummariesFn: summariesOf(summaryTestTraceID),
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			calls++
			if calls == 1 {
				return nil, &xraytypes.ThrottledException{Message: aws.String("rate exceeded")}
			}
			return serve(ctx, input, opts...)
		},
	}, &mockSTSClient{}, testLogger())
	client.batchRetryDelay = 0

	result, err := client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Unix(0, 0), EndTime: time.Unix(1<<32, 0), Scope: Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 || len(result.Traces) != 1 || result.Total != 1 {
		t.Errorf("calls = %d, traces = %d, total = %d, want 2, 1, 1", calls, len(result.Traces), result.Total)
	}
}

// A request X-Ray rejects as invalid and a cancelled request are not retried.
func TestBatchGetTraces_DoesNotRetry(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{"invalid request", context.Background(), &xraytypes.InvalidRequestException{Message: aws.String("bad trace ID")}},
		{"cancelled request", cancelled, context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			client := NewClientWithAWS(&mockXRayClient{
				batchGetTracesFn: func(context.Context, *xray.BatchGetTracesInput, ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
					calls++
					return nil, tt.err
				},
			}, &mockSTSClient{}, testLogger())
			client.batchRetryDelay = 0

			if _, err := client.batchGetTraces(tt.ctx, []string{summaryTestTraceID}); !errors.Is(err, tt.err) {
				t.Fatalf("error = %v, want %v", err, tt.err)
			}
			if calls != 1 {
				t.Errorf("BatchGetTraces calls = %d, want 1", calls)
			}
		})
	}
}

// traceIDAt returns an X-Ray trace ID whose embedded start time is the given
// epoch second.
func traceIDAt(epoch int64) string {
	return fmt.Sprintf("1-%08x-%024x", epoch, epoch)
}

// The traces are read and summarized one BatchGetTraces call at a time, so the
// documents of only batchGetTracesMaxIDs traces are held at once.
func TestGetTraces_ReadsTracesBatchByBatch(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	const count = 2*batchGetTracesMaxIDs + 2
	var ids []string
	for i := count; i > 0; i-- {
		ids = append(ids, traceIDAt(int64(100+i)))
	}

	serve := rootSegmentTraces(inScope)
	var batchSizes []int
	client := NewClientWithAWS(&mockXRayClient{
		getSummariesFn: summariesOf(ids...),
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			batchSizes = append(batchSizes, len(input.TraceIds))
			return serve(ctx, input, opts...)
		},
	}, &mockSTSClient{}, testLogger())

	result, err := client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Limit: 100, Scope: Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []int{batchGetTracesMaxIDs, batchGetTracesMaxIDs, 2}; !reflect.DeepEqual(batchSizes, want) {
		t.Errorf("batch sizes = %v, want %v", batchSizes, want)
	}
	if len(result.Traces) != count || result.Total != count {
		t.Fatalf("traces = %d, total = %d, want %d", len(result.Traces), result.Total, count)
	}
	for i, tr := range result.Traces {
		if want := fromXRayTraceID(ids[i]); tr.TraceID != want || tr.RootSpanID == "" {
			t.Errorf("trace %d = %q (root %q), want %q with its root span", i, tr.TraceID, tr.RootSpanID, want)
		}
	}
}

// pagedSummaries returns a GetTraceSummaries mock that serves the given pages of
// X-Ray trace IDs in order, and records the NextToken of every call in tokens.
func pagedSummaries(tokens *[]string, pages ...[]string) func(context.Context, *xray.GetTraceSummariesInput, ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
	return func(_ context.Context, input *xray.GetTraceSummariesInput, _ ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
		*tokens = append(*tokens, aws.ToString(input.NextToken))
		page := 0
		if input.NextToken != nil {
			page, _ = strconv.Atoi(*input.NextToken)
		}
		out := &xray.GetTraceSummariesOutput{}
		for _, id := range pages[page] {
			start := extractStartTimeFromXRayID(aws.String(id))
			out.TraceSummaries = append(out.TraceSummaries, xraytypes.TraceSummary{
				Id: aws.String(id), StartTime: aws.Time(start),
				// A field the list does not use, which is not kept.
				Annotations: map[string][]xraytypes.ValueWithServiceIds{"k": {}},
			})
		}
		if page+1 < len(pages) {
			out.NextToken = aws.String(strconv.Itoa(page + 1))
		}
		return out, nil
	}
}

// X-Ray lists the newest traces first. An ascending list reads every page of
// summaries and returns the oldest traces, where a descending list stops at the
// first page that fills the limit.
func TestGetTraces_SortOrderSelectsOldestOrNewest(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	pages := [][]string{
		{traceIDAt(500), traceIDAt(400), traceIDAt(300)},
		{traceIDAt(200), traceIDAt(100)},
	}

	tests := []struct {
		sortOrder  string
		wantStarts []int64
		wantTokens []string
		wantTotal  int
	}{
		{"asc", []int64{100, 200}, []string{"", "1"}, 5},
		{"desc", []int64{500, 400}, []string{""}, 3},
		{"", []int64{500, 400}, []string{""}, 3},
	}
	for _, tt := range tests {
		t.Run("sortOrder="+tt.sortOrder, func(t *testing.T) {
			var tokens []string
			client := NewClientWithAWS(&mockXRayClient{
				getSummariesFn:   pagedSummaries(&tokens, pages...),
				batchGetTracesFn: rootSegmentTraces(inScope),
			}, &mockSTSClient{}, testLogger())

			result, err := client.GetTraces(context.Background(), TracesQueryParams{
				StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Limit: 2,
				SortOrder: tt.sortOrder, Scope: Scope{Namespace: "test"},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var starts []int64
			for _, tr := range result.Traces {
				starts = append(starts, tr.StartTime.Unix())
			}
			if !reflect.DeepEqual(starts, tt.wantStarts) {
				t.Errorf("trace start times = %v, want %v", starts, tt.wantStarts)
			}
			if !reflect.DeepEqual(tokens, tt.wantTokens) {
				t.Errorf("GetTraceSummaries tokens = %q, want %q", tokens, tt.wantTokens)
			}
			if result.Total != tt.wantTotal {
				t.Errorf("total = %d, want %d", result.Total, tt.wantTotal)
			}
		})
	}
}

// X-Ray documents no order for the summaries of a page, so they are sorted
// before the list is cut to the limit.
func TestGetTraces_SortsSummariesBeforeTheCut(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	page := []string{traceIDAt(300), traceIDAt(500), traceIDAt(100), traceIDAt(400), traceIDAt(200)}

	for sortOrder, wantStarts := range map[string][]int64{"desc": {500, 400}, "asc": {100, 200}} {
		t.Run("sortOrder="+sortOrder, func(t *testing.T) {
			var tokens []string
			client := NewClientWithAWS(&mockXRayClient{
				getSummariesFn:   pagedSummaries(&tokens, page),
				batchGetTracesFn: rootSegmentTraces(inScope),
			}, &mockSTSClient{}, testLogger())

			result, err := client.GetTraces(context.Background(), TracesQueryParams{
				StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Limit: 2,
				SortOrder: sortOrder, Scope: Scope{Namespace: "test"},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var starts []int64
			for _, tr := range result.Traces {
				starts = append(starts, tr.StartTime.Unix())
			}
			if !reflect.DeepEqual(starts, wantStarts) {
				t.Errorf("trace start times = %v, want %v", starts, wantStarts)
			}
		})
	}
}

// The list is cut by the start time of the trace summary, which can differ from
// the time in the trace ID, and by the time in the ID for a summary without a
// start time.
func TestGetTraces_SelectsBySummaryStartTime(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	oldest, middle, newest := traceIDAt(300), traceIDAt(200), traceIDAt(100)
	summaries := []xraytypes.TraceSummary{
		{Id: aws.String(middle)},
		{Id: aws.String(oldest), StartTime: aws.Time(time.Unix(100, 0))},
		{Id: aws.String(newest), StartTime: aws.Time(time.Unix(300, 0))},
	}

	for sortOrder, want := range map[string]string{"asc": oldest, "desc": newest} {
		t.Run("sortOrder="+sortOrder, func(t *testing.T) {
			client := NewClientWithAWS(&mockXRayClient{
				getSummariesFn: func(context.Context, *xray.GetTraceSummariesInput, ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
					return &xray.GetTraceSummariesOutput{TraceSummaries: summaries}, nil
				},
				batchGetTracesFn: rootSegmentTraces(inScope),
			}, &mockSTSClient{}, testLogger())

			result, err := client.GetTraces(context.Background(), TracesQueryParams{
				StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Limit: 1,
				SortOrder: sortOrder, Scope: Scope{Namespace: "test"},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(result.Traces) != 1 || result.Traces[0].TraceID != fromXRayTraceID(want) {
				t.Errorf("traces = %+v, want only %s", result.Traces, fromXRayTraceID(want))
			}
		})
	}
}

// An ascending list reads at most maxAscendingSummaries summaries. A range that
// holds more lists the oldest of the newest maxAscendingSummaries traces, with
// a total that shows there are more, and logs a warning.
func TestGetTraces_AscendingReadIsBounded(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	const pageSize = 1000
	tests := []struct {
		name        string
		count       int
		sortOrder   string
		wantStart   int64
		wantPages   int
		wantWarning bool
	}{
		{"more traces than an ascending list reads", maxAscendingSummaries + 1, "asc", 2, maxAscendingSummaries / pageSize, true},
		{"as many traces as an ascending list reads", maxAscendingSummaries, "asc", 1, maxAscendingSummaries / pageSize, false},
		{"descending order reads one page", maxAscendingSummaries + 1, "desc", maxAscendingSummaries + 1, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The newest trace is first, as X-Ray lists them.
			var pages [][]string
			for i := 0; i < tt.count; i++ {
				if i%pageSize == 0 {
					pages = append(pages, nil)
				}
				pages[len(pages)-1] = append(pages[len(pages)-1], traceIDAt(int64(tt.count-i)))
			}
			var tokens []string
			var logs bytes.Buffer
			client := NewClientWithAWS(&mockXRayClient{
				getSummariesFn:   pagedSummaries(&tokens, pages...),
				batchGetTracesFn: rootSegmentTraces(inScope),
			}, &mockSTSClient{}, slog.New(slog.NewTextHandler(&logs, nil)))

			result, err := client.GetTraces(context.Background(), TracesQueryParams{
				StartTime: time.Unix(0, 0), EndTime: time.Unix(100000, 0), Limit: 1,
				SortOrder: tt.sortOrder, Scope: Scope{Namespace: "test"},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(result.Traces) != 1 || result.Traces[0].StartTime.Unix() != tt.wantStart {
				t.Fatalf("traces = %+v, want the one that starts at %d", result.Traces, tt.wantStart)
			}
			if result.Total <= len(result.Traces) {
				t.Errorf("total = %d, want more than the %d trace returned", result.Total, len(result.Traces))
			}
			if len(tokens) != tt.wantPages {
				t.Errorf("read %d summary pages, want %d", len(tokens), tt.wantPages)
			}
			if got := strings.Contains(logs.String(), "older traces are left out"); got != tt.wantWarning {
				t.Errorf("warning logged = %v, want %v", got, tt.wantWarning)
			}
		})
	}
}

// A descending list reads one summary past the limit, so that total is larger
// than the number of traces returned whenever the range holds more traces. A
// caller that pages by raising the limit takes an equal total as the end of the
// range, also when a trace without a root span was dropped.
func TestGetTraces_TotalShowsMoreTraces(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	rootless := traceIDAt(400)
	docs := map[string][]map[string]interface{}{}
	for _, epoch := range []int64{500, 400, 300, 200} {
		id := traceIDAt(epoch)
		seg := map[string]interface{}{
			"id": "s-" + id, "name": "s", "start_time": float64(epoch), "end_time": float64(epoch) + 0.5, "annotations": inScope,
		}
		if id == rootless {
			seg["parent_id"], seg["type"] = "elsewhere", "subsegment"
		}
		docs[id] = []map[string]interface{}{seg}
	}

	tests := []struct {
		name       string
		pages      [][]string
		wantTokens []string
		wantTotal  int
	}{
		{
			name:       "a page ends on the limit and more follow",
			pages:      [][]string{{traceIDAt(500), rootless}, {traceIDAt(300), traceIDAt(200)}},
			wantTokens: []string{"", "1"},
			wantTotal:  3,
		},
		{
			name:       "a page holds more than the limit",
			pages:      [][]string{{traceIDAt(500), rootless, traceIDAt(300)}, {traceIDAt(200)}},
			wantTokens: []string{""},
			wantTotal:  2,
		},
		{
			name:       "the range ends on the limit",
			pages:      [][]string{{traceIDAt(500), rootless}},
			wantTokens: []string{""},
			wantTotal:  1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tokens []string
			client := NewClientWithAWS(&mockXRayClient{
				getSummariesFn:   pagedSummaries(&tokens, tt.pages...),
				batchGetTracesFn: tracesOf(t, docs),
			}, &mockSTSClient{}, testLogger())

			result, err := client.GetTraces(context.Background(), TracesQueryParams{
				StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Limit: 2, Scope: Scope{Namespace: "test"},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(result.Traces) != 1 || result.Traces[0].TraceID != fromXRayTraceID(traceIDAt(500)) {
				t.Fatalf("traces = %+v, want only the trace that starts at 500", result.Traces)
			}
			if !reflect.DeepEqual(tokens, tt.wantTokens) {
				t.Errorf("GetTraceSummaries tokens = %q, want %q", tokens, tt.wantTokens)
			}
			if result.Total != tt.wantTotal {
				t.Errorf("total = %d, want %d", result.Total, tt.wantTotal)
			}
		})
	}
}

// A list at the largest limit still reports a total larger than the number of
// traces it returns when the range holds more traces, with and without dropped
// traces. The total is capped at one more than the largest limit.
func TestGetTraces_TotalAtLargestLimit(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	tests := []struct {
		name         string
		count        int
		rootlessEach int
		wantTraces   int
		wantTotal    int
	}{
		{"more traces than the limit", MaxQueryLimit + 300, 0, MaxQueryLimit, MaxQueryLimit + 1},
		{"more traces than the limit, some dropped", MaxQueryLimit + 300, 4, 750, 751},
		{"as many traces as the limit", MaxQueryLimit, 0, MaxQueryLimit, MaxQueryLimit},
		{"as many traces as the limit, some dropped", MaxQueryLimit, 4, 750, 750},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The newest trace is first, 300 summaries to a page.
			position := map[string]int{}
			var pages [][]string
			for i := 0; i < tt.count; i++ {
				id := traceIDAt(int64(10000 - i))
				position[id] = i
				if i%300 == 0 {
					pages = append(pages, nil)
				}
				pages[len(pages)-1] = append(pages[len(pages)-1], id)
			}
			var tokens []string
			client := NewClientWithAWS(&mockXRayClient{
				getSummariesFn: pagedSummaries(&tokens, pages...),
				batchGetTracesFn: func(_ context.Context, input *xray.BatchGetTracesInput, _ ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
					out := &xray.BatchGetTracesOutput{}
					for _, id := range input.TraceIds {
						start := float64(extractStartTimeFromXRayID(aws.String(id)).Unix())
						seg := map[string]interface{}{
							"id": "s-" + id, "name": "s", "start_time": start, "end_time": start + 0.5, "annotations": inScope,
						}
						// Every rootlessEach-th trace has only a subsegment, whose segment is not recorded.
						if tt.rootlessEach > 0 && position[id]%tt.rootlessEach == 1 {
							seg["parent_id"], seg["type"] = "elsewhere", "subsegment"
						}
						doc, _ := json.Marshal(seg)
						out.Traces = append(out.Traces, xraytypes.Trace{
							Id: aws.String(id), Segments: []xraytypes.Segment{{Document: aws.String(string(doc))}},
						})
					}
					return out, nil
				},
			}, &mockSTSClient{}, testLogger())

			result, err := client.GetTraces(context.Background(), TracesQueryParams{
				StartTime: time.Unix(0, 0), EndTime: time.Unix(20000, 0), Limit: MaxQueryLimit, Scope: Scope{Namespace: "test"},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(result.Traces) != tt.wantTraces || result.Total != tt.wantTotal {
				t.Errorf("traces, total = %d, %d, want %d, %d", len(result.Traces), result.Total, tt.wantTraces, tt.wantTotal)
			}
		})
	}
}

// Only the ID and the start time of a summary are kept while the pages are read.
func TestGetTraceSummaries_KeepsOnlyUsedFields(t *testing.T) {
	var tokens []string
	client := NewClientWithAWS(&mockXRayClient{
		getSummariesFn: pagedSummaries(&tokens, []string{traceIDAt(300)}, []string{traceIDAt(200)}),
	}, &mockSTSClient{}, testLogger())

	summaries, _, err := client.getTraceSummaries(context.Background(), TracesQueryParams{}, "", 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("summaries = %d, want 2", len(summaries))
	}
	for _, s := range summaries {
		if s.Id == nil || s.StartTime == nil || s.Annotations != nil {
			t.Errorf("summary = %+v, want only the ID and the start time", s)
		}
	}
}

// A trace X-Ray lists but returns no segments for is left out, and logged,
// whether X-Ray leaves the trace out of its answer or returns it empty.
func TestGetTraces_LogsTracesWithoutSegments(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	readID, unreadID, emptyID := traceIDAt(300), traceIDAt(200), traceIDAt(100)
	serve := rootSegmentTraces(inScope)

	var logs bytes.Buffer
	client := NewClientWithAWS(&mockXRayClient{
		getSummariesFn: summariesOf(readID, unreadID, emptyID),
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			out, err := serve(ctx, &xray.BatchGetTracesInput{TraceIds: []string{readID}}, opts...)
			out.Traces = append(out.Traces, xraytypes.Trace{Id: aws.String(emptyID)})
			return out, err
		},
	}, &mockSTSClient{}, slog.New(slog.NewJSONHandler(&logs, nil)))

	result, err := client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Unix(0, 0), EndTime: time.Unix(1000, 0), Scope: Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Traces) != 1 || result.Total != 1 {
		t.Errorf("traces = %d, total = %d, want 1, 1", len(result.Traces), result.Total)
	}
	got := logs.String()
	if !strings.Contains(got, fromXRayTraceID(unreadID)) || !strings.Contains(got, fromXRayTraceID(emptyID)) || !strings.Contains(got, `"count":2`) {
		t.Errorf("log = %q, want a record naming the two traces left out", got)
	}
}

// BatchGetTraces pages a trace's segments with NextToken; every page is read
// and the segments are merged into one trace.
func TestBatchGetTraces_FollowsNextToken(t *testing.T) {
	page := func(id string) xraytypes.Trace {
		doc := fmt.Sprintf(`{"id": %q, "name": %q, "start_time": 100, "end_time": 101}`, id, id)
		return xraytypes.Trace{Id: aws.String(summaryTestTraceID), Segments: []xraytypes.Segment{{Document: aws.String(doc)}}}
	}
	var tokens []string
	mock := &mockXRayClient{
		batchGetTracesFn: func(_ context.Context, input *xray.BatchGetTracesInput, _ ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			tokens = append(tokens, aws.ToString(input.NextToken))
			if input.NextToken == nil {
				return &xray.BatchGetTracesOutput{Traces: []xraytypes.Trace{page("seg1")}, NextToken: aws.String("p2")}, nil
			}
			return &xray.BatchGetTracesOutput{Traces: []xraytypes.Trace{page("seg2")}}, nil
		},
	}
	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())

	traces, err := client.batchGetTraces(context.Background(), []string{summaryTestTraceID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(tokens) != 2 || tokens[1] != "p2" {
		t.Errorf("tokens = %q, want the second call to pass p2", tokens)
	}
	if len(traces) != 1 || len(traces[0].Segments) != 2 {
		t.Fatalf("traces = %+v, want one trace with both pages' segments", traces)
	}
	for i, id := range []string{"seg1", "seg2"} {
		if doc := aws.ToString(traces[0].Segments[i].Document); !strings.Contains(doc, id) {
			t.Errorf("segment %d = %s, want the document of %s", i, doc, id)
		}
	}
}

func TestGetTraces_EnrichesPreciseTimeRange(t *testing.T) {
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	segDoc := map[string]interface{}{
		"id":          "seg1",
		"name":        "frontend",
		"trace_id":    "1-6a1900fc-6d76f4e75b8a88c881035831",
		"start_time":  json.Number("1.7784780768055322e+09"),
		"end_time":    json.Number("1.7784780784616914e+09"),
		"annotations": inScope,
		"subsegments": []map[string]interface{}{
			{
				"id":          "sub1",
				"name":        "fetchMetadata",
				"start_time":  json.Number("1.7784780768077307e+09"),
				"end_time":    json.Number("1.778478079549484e+09"),
				"annotations": inScope,
				"subsegments": []map[string]interface{}{
					{
						"id":          "sub2",
						"name":        "example.com",
						"start_time":  json.Number("1.7784780768077502e+09"),
						"end_time":    json.Number("1.7784780784616914e+09"),
						"error":       true,
						"annotations": inScope,
					},
				},
			},
		},
	}

	client := NewClientWithAWS(&mockXRayClient{
		getSummariesFn: summariesOf("1-6a1900fc-6d76f4e75b8a88c881035831"),
		batchGetTracesFn: tracesOf(t, map[string][]map[string]interface{}{
			"1-6a1900fc-6d76f4e75b8a88c881035831": {segDoc},
		}),
	}, &mockSTSClient{}, testLogger())

	result, err := client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Date(2026, 5, 11, 0, 0, 0, 0, time.UTC),
		EndTime:   time.Date(2026, 5, 12, 0, 0, 0, 0, time.UTC),
		Limit:     10,
		Scope:     Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Traces) != 1 {
		t.Fatalf("expected 1 trace, got %d", len(result.Traces))
	}
	wantStart := time.Unix(0, jsonNumberToNanos(json.Number("1.7784780768055322e+09")))
	wantEnd := time.Unix(0, jsonNumberToNanos(json.Number("1.778478079549484e+09")))
	if !result.Traces[0].StartTime.Equal(wantStart) {
		t.Errorf("expected precise start time %s, got %s", wantStart, result.Traces[0].StartTime)
	}
	if !result.Traces[0].EndTime.Equal(wantEnd) {
		t.Errorf("expected precise end time %s, got %s", wantEnd, result.Traces[0].EndTime)
	}
	if result.Traces[0].DurationNs != 2743951800 {
		t.Errorf("expected duration 2743951800 ns, got %d", result.Traces[0].DurationNs)
	}
	if result.Traces[0].SpanCount != 3 {
		t.Errorf("expected span count 3, got %d", result.Traces[0].SpanCount)
	}
	if !result.Traces[0].HasErrors {
		t.Error("expected trace to be marked as having errors")
	}
	if result.Traces[0].RootSpanID != "seg1" || result.Traces[0].RootSpanName != "frontend" {
		t.Errorf("expected root seg1/frontend, got %q/%q", result.Traces[0].RootSpanID, result.Traces[0].RootSpanName)
	}
}

func TestGetTraces_WithFilterExpression(t *testing.T) {
	var capturedInput *xray.GetTraceSummariesInput

	mock := &mockXRayClient{
		getSummariesFn: func(ctx context.Context, input *xray.GetTraceSummariesInput, opts ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
			capturedInput = input
			return &xray.GetTraceSummariesOutput{}, nil
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	_, _ = client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Now().Add(-1 * time.Hour),
		EndTime:   time.Now(),
		Scope: Scope{
			Namespace:   "my-ns",
			ComponentID: "comp-123",
		},
	})

	if capturedInput == nil || capturedInput.FilterExpression == nil {
		t.Fatal("expected filter expression to be set")
	}

	expr := *capturedInput.FilterExpression
	if !searchSubstring(expr, "annotation[openchoreo.dev_namespace]") {
		t.Errorf("expected namespace in filter, got %q", expr)
	}
	if !searchSubstring(expr, "annotation[openchoreo.dev_component_uid]") {
		t.Errorf("expected component in filter, got %q", expr)
	}
}

func TestGetSpans_Empty(t *testing.T) {
	mock := &mockXRayClient{
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			return &xray.BatchGetTracesOutput{
				Traces: []xraytypes.Trace{},
			}, nil
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	result, err := client.GetSpans(context.Background(), TracesQueryParams{
		TraceID: "5759e988bd862e3fe1be46a994272793",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Spans) != 0 {
		t.Errorf("expected 0 spans, got %d", len(result.Spans))
	}
}

func TestGetSpans_WithSegments(t *testing.T) {
	segDoc := `{
		"id": "seg1",
		"name": "GET /api",
		"trace_id": "1-5759e988-bd862e3fe1be46a994272793",
		"start_time": 1465510988.0,
		"end_time": 1465510988.5,
		"annotations": {"openchoreo.dev_namespace": "test"},
		"subsegments": [
			{
				"id": "sub1",
				"name": "DynamoDB",
				"start_time": 1465510988.1,
				"end_time": 1465510988.3,
				"namespace": "aws",
				"annotations": {"openchoreo.dev_namespace": "test"}
			}
		]
	}`

	mock := &mockXRayClient{
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			return &xray.BatchGetTracesOutput{
				Traces: []xraytypes.Trace{
					{
						Id: aws.String("1-5759e988-bd862e3fe1be46a994272793"),
						Segments: []xraytypes.Segment{
							{Document: aws.String(segDoc)},
						},
					},
				},
			}, nil
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	result, err := client.GetSpans(context.Background(), TracesQueryParams{
		TraceID:   "5759e988bd862e3fe1be46a994272793",
		Limit:     100,
		SortOrder: "asc",
		Scope:     Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Spans) != 2 {
		t.Fatalf("expected 2 spans (segment + subsegment), got %d", len(result.Spans))
	}
	if result.Spans[0].SpanID != "seg1" {
		t.Errorf("expected first span ID seg1, got %s", result.Spans[0].SpanID)
	}
	if result.Spans[1].SpanID != "sub1" {
		t.Errorf("expected second span ID sub1, got %s", result.Spans[1].SpanID)
	}
	if result.Spans[1].ParentSpanID != "seg1" {
		t.Errorf("expected subsegment parent to be seg1, got %s", result.Spans[1].ParentSpanID)
	}
}

// Spans are listed newest first unless sortOrder is "asc", and the list is cut
// after it is sorted. A trace with more spans than the limit is therefore
// returned without its root span, and total still counts every span.
func TestGetSpans_DefaultOrderIsNewestFirst(t *testing.T) {
	const traceID = "1-5759e988-bd862e3fe1be46a994272793"
	inScope := map[string]interface{}{"openchoreo.dev_namespace": "test"}
	docs := map[string][]map[string]interface{}{traceID: {{
		"id": "root", "name": "GET /api", "trace_id": traceID,
		"start_time": 100.0, "end_time": 104.0, "annotations": inScope,
		"subsegments": []map[string]interface{}{
			{"id": "first", "name": "a", "start_time": 101.0, "end_time": 102.0, "annotations": inScope},
			{"id": "second", "name": "b", "start_time": 102.0, "end_time": 103.0, "annotations": inScope},
		},
	}}}

	tests := []struct {
		sortOrder string
		want      []string
	}{
		{"", []string{"second", "first"}},
		{"desc", []string{"second", "first"}},
		{"asc", []string{"root", "first"}},
	}
	for _, tt := range tests {
		t.Run("sortOrder="+tt.sortOrder, func(t *testing.T) {
			client := NewClientWithAWS(&mockXRayClient{batchGetTracesFn: tracesOf(t, docs)}, &mockSTSClient{}, testLogger())
			result, err := client.GetSpans(context.Background(), TracesQueryParams{
				TraceID: fromXRayTraceID(traceID), Limit: 2, SortOrder: tt.sortOrder, Scope: Scope{Namespace: "test"},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var ids []string
			for _, sp := range result.Spans {
				ids = append(ids, sp.SpanID)
			}
			if !reflect.DeepEqual(ids, tt.want) {
				t.Errorf("span IDs = %v, want %v", ids, tt.want)
			}
			if result.Total != 3 {
				t.Errorf("total = %d, want 3", result.Total)
			}
		})
	}
}

func TestGetSpans_WithScientificNotationTimestamps(t *testing.T) {
	segDoc := `{
		"id": "seg1",
		"name": "frontend",
		"trace_id": "1-6a19017d-ca1791cb19542f1806dc624c",
		"start_time": 1.778478205e+09,
		"end_time": 1.778478205001e+09,
		"annotations": {"openchoreo.dev_namespace": "test"}
	}`

	mock := &mockXRayClient{
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			return &xray.BatchGetTracesOutput{
				Traces: []xraytypes.Trace{
					{
						Id: aws.String("1-6a19017d-ca1791cb19542f1806dc624c"),
						Segments: []xraytypes.Segment{
							{Document: aws.String(segDoc)},
						},
					},
				},
			}, nil
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	result, err := client.GetSpans(context.Background(), TracesQueryParams{
		TraceID: "6a19017dca1791cb19542f1806dc624c",
		Limit:   100,
		Scope:   Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(result.Spans))
	}
	wantStart := time.Date(2026, 5, 11, 5, 43, 25, 0, time.UTC)
	if !result.Spans[0].StartTime.Equal(wantStart) {
		t.Errorf("expected start time %s, got %s", wantStart, result.Spans[0].StartTime)
	}
	if result.Spans[0].DurationNs != int64(time.Millisecond) {
		t.Errorf("expected duration 1ms, got %d ns", result.Spans[0].DurationNs)
	}
}

func TestGetSpans_StatusMessage(t *testing.T) {
	segDoc := `{
		"id": "seg1",
		"name": "frontend",
		"trace_id": "1-6a19017d-ca1791cb19542f1806dc624c",
		"start_time": 1.778478205e+09,
		"end_time": 1.778478205001e+09,
		"annotations": {"openchoreo.dev_namespace": "test"},
		"subsegments": [
			{
				"id": "sub1",
				"name": "example.com",
				"namespace": "remote",
				"annotations": {"openchoreo.dev_namespace": "test"},
				"start_time": 1.778478205e+09,
				"end_time": 1.778478205001e+09,
				"error": true,
				"cause": {"exceptions": [{"id": "a1", "message": "404 Not Found"}]}
			}
		]
	}`

	mock := &mockXRayClient{
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			return &xray.BatchGetTracesOutput{
				Traces: []xraytypes.Trace{
					{
						Id: aws.String("1-6a19017d-ca1791cb19542f1806dc624c"),
						Segments: []xraytypes.Segment{
							{Document: aws.String(segDoc)},
						},
					},
				},
			}, nil
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	result, err := client.GetSpans(context.Background(), TracesQueryParams{
		TraceID: "6a19017dca1791cb19542f1806dc624c",
		Limit:   100,
		Scope:   Scope{Namespace: "test"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Spans) != 2 {
		t.Fatalf("expected 2 spans, got %d", len(result.Spans))
	}
	// X-Ray records no OK status, so a span without an error flag is unset.
	if result.Spans[0].Status != "unset" || result.Spans[0].StatusMessage != "" {
		t.Errorf("expected root span unset with no message, got %q/%q", result.Spans[0].Status, result.Spans[0].StatusMessage)
	}
	if result.Spans[0].SpanKind != "SERVER" {
		t.Errorf("expected root span kind SERVER, got %q", result.Spans[0].SpanKind)
	}
	// The nested subsegment has no `type` field, so its kind comes from its
	// structural position plus the remote namespace.
	if result.Spans[1].SpanKind != "CLIENT" {
		t.Errorf("expected subsegment kind CLIENT, got %q", result.Spans[1].SpanKind)
	}
	if result.Spans[1].Status != "error" {
		t.Errorf("expected subsegment status error, got %q", result.Spans[1].Status)
	}
	if result.Spans[1].StatusMessage != "404 Not Found" {
		t.Errorf("expected subsegment status message '404 Not Found', got %q", result.Spans[1].StatusMessage)
	}
}

func TestGetSpanDetail_Found(t *testing.T) {
	segDoc := `{
		"id": "seg1",
		"name": "GET /api",
		"trace_id": "1-5759e988-bd862e3fe1be46a994272793",
		"start_time": 1465510988.0,
		"end_time": 1465510988.5,
		"annotations": {"key1": "value1", "openchoreo.dev_namespace": "test"},
		"http": {"request": {"method": "GET"}},
		"subsegments": [
			{
				"id": "sub1",
				"name": "DynamoDB",
				"start_time": 1465510988.1,
				"end_time": 1465510988.3,
				"namespace": "aws",
				"annotations": {"openchoreo.dev_namespace": "test"}
			}
		]
	}`

	mock := &mockXRayClient{
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			return &xray.BatchGetTracesOutput{
				Traces: []xraytypes.Trace{
					{
						Id: aws.String("1-5759e988-bd862e3fe1be46a994272793"),
						Segments: []xraytypes.Segment{
							{Document: aws.String(segDoc)},
						},
					},
				},
			}, nil
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	result, err := client.GetSpanDetail(context.Background(), TracesQueryParams{
		TraceID: "5759e988bd862e3fe1be46a994272793",
		SpanID:  "sub1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Span.SpanID != "sub1" {
		t.Errorf("expected spanID sub1, got %s", result.Span.SpanID)
	}
	if result.Span.SpanName != "DynamoDB" {
		t.Errorf("expected spanName DynamoDB, got %s", result.Span.SpanName)
	}
	if result.Span.ParentSpanID != "seg1" {
		t.Errorf("expected parentSpanID seg1, got %s", result.Span.ParentSpanID)
	}
}

func TestGetSpanDetail_NotFound(t *testing.T) {
	segDoc := `{"id": "seg1", "name": "test", "start_time": 1.0, "end_time": 2.0}`

	mock := &mockXRayClient{
		batchGetTracesFn: func(ctx context.Context, input *xray.BatchGetTracesInput, opts ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
			return &xray.BatchGetTracesOutput{
				Traces: []xraytypes.Trace{
					{
						Id: aws.String("1-5759e988-bd862e3fe1be46a994272793"),
						Segments: []xraytypes.Segment{
							{Document: aws.String(segDoc)},
						},
					},
				},
			}, nil
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	_, err := client.GetSpanDetail(context.Background(), TracesQueryParams{
		TraceID: "5759e988bd862e3fe1be46a994272793",
		SpanID:  "nonexistent",
	})
	if !errors.Is(err, ErrSpanNotFound) {
		t.Fatalf("expected ErrSpanNotFound for non-existent span, got %v", err)
	}
}

// Span details read the trace a page at a time and stop at the page that holds
// the span, so the pages after it are not read and cannot fail the request.
func TestGetSpanDetail_StopsAtThePageWithTheSpan(t *testing.T) {
	page := func(id string) xraytypes.Trace {
		doc := fmt.Sprintf(`{"id": %q, "name": %q, "start_time": 100, "end_time": 101, "annotations": {"openchoreo.dev_namespace": "test"}}`, id, id)
		return xraytypes.Trace{Id: aws.String(summaryTestTraceID), Segments: []xraytypes.Segment{{Document: aws.String(doc)}}}
	}
	tests := []struct {
		name            string
		spanID          string
		secondPageFails bool
		wantCalls       int
		wantFound       bool
		wantNotFound    bool
	}{
		{name: "span on the first page", spanID: "seg1", wantCalls: 1, wantFound: true},
		{name: "span on the first page, and the second page would fail", spanID: "seg1", secondPageFails: true, wantCalls: 1, wantFound: true},
		{name: "span on the second page", spanID: "seg2", wantCalls: 2, wantFound: true},
		{name: "span on no page", spanID: "seg3", wantCalls: 2, wantNotFound: true},
		// The second page is tried twice: the call and its one retry.
		{name: "span on the second page, which fails", spanID: "seg2", secondPageFails: true, wantCalls: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			client := NewClientWithAWS(&mockXRayClient{
				batchGetTracesFn: func(_ context.Context, input *xray.BatchGetTracesInput, _ ...func(*xray.Options)) (*xray.BatchGetTracesOutput, error) {
					calls++
					if input.NextToken == nil {
						return &xray.BatchGetTracesOutput{Traces: []xraytypes.Trace{page("seg1")}, NextToken: aws.String("p2")}, nil
					}
					if tt.secondPageFails {
						return nil, errors.New("throttled")
					}
					return &xray.BatchGetTracesOutput{Traces: []xraytypes.Trace{page("seg2")}}, nil
				},
			}, &mockSTSClient{}, testLogger())
			client.batchRetryDelay = 0

			result, err := client.GetSpanDetail(context.Background(), TracesQueryParams{
				TraceID: fromXRayTraceID(summaryTestTraceID), SpanID: tt.spanID,
			})
			switch {
			case tt.wantFound:
				if err != nil || result.Span.SpanID != tt.spanID {
					t.Errorf("result, err = %+v, %v, want span %s", result, err, tt.spanID)
				}
			case tt.wantNotFound:
				if !errors.Is(err, ErrSpanNotFound) {
					t.Errorf("err = %v, want ErrSpanNotFound", err)
				}
			default:
				if err == nil || errors.Is(err, ErrSpanNotFound) {
					t.Errorf("err = %v, want the error of the failed page", err)
				}
			}
			if calls != tt.wantCalls {
				t.Errorf("BatchGetTraces calls = %d, want %d", calls, tt.wantCalls)
			}
		})
	}
}

func TestGetTraces_Error(t *testing.T) {
	mock := &mockXRayClient{
		getSummariesFn: func(ctx context.Context, input *xray.GetTraceSummariesInput, opts ...func(*xray.Options)) (*xray.GetTraceSummariesOutput, error) {
			return nil, fmt.Errorf("X-Ray API error")
		},
	}

	client := NewClientWithAWS(mock, &mockSTSClient{}, testLogger())
	_, err := client.GetTraces(context.Background(), TracesQueryParams{
		StartTime: time.Now().Add(-1 * time.Hour),
		EndTime:   time.Now(),
		Scope:     Scope{Namespace: "test"},
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

func searchSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

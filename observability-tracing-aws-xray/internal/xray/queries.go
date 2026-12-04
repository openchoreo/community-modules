// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package xray

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/xray"
	xraytypes "github.com/aws/aws-sdk-go-v2/service/xray/types"
)

// jsonNumberToNanos converts a JSON number representing epoch seconds
// directly to int64 nanoseconds by parsing the string representation.
// This avoids the precision loss that float64 intermediates cause for
// timestamps with more than ~15 significant digits. X-Ray segment documents
// can encode timestamps in either plain decimal or scientific notation.
func jsonNumberToNanos(n json.Number) int64 {
	s := strings.TrimSpace(n.String())
	if s == "" || s == "0" {
		return 0
	}

	negative := false
	if strings.HasPrefix(s, "-") {
		negative = true
		s = s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}

	exp := 0
	if e := strings.IndexAny(s, "eE"); e >= 0 {
		parsedExp, err := strconv.Atoi(s[e+1:])
		if err != nil {
			return 0
		}
		exp = parsedExp
		s = s[:e]
	}

	fracDigits := 0
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		fracDigits = len(s) - dot - 1
		s = s[:dot] + s[dot+1:]
	}

	s = strings.TrimLeft(s, "0")
	if s == "" {
		return 0
	}

	scale := exp - fracDigits + 9
	switch {
	case scale > 0:
		s += strings.Repeat("0", scale)
	case scale < 0:
		cut := -scale
		if cut >= len(s) {
			return 0
		}
		s = s[:len(s)-cut]
	}

	ns, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	if negative {
		return -ns
	}
	return ns
}

const MaxQueryLimit = 1000

// maxTracesTotal caps the total of a traces list. It is one more than
// MaxQueryLimit, so that a list of MaxQueryLimit traces still reports a total
// larger than the number of traces it returns when the range holds more.
const maxTracesTotal = MaxQueryLimit + 1

// sortOrderAsc is the sort order that lists the oldest traces and spans first.
const sortOrderAsc = "asc"

// maxAscendingSummaries bounds the trace summaries read per filter expression
// for a list in ascending order. X-Ray lists the newest traces of a time range
// first and takes no sort order, so the oldest traces are known only once every
// summary in the range is read. A range that holds more traces than this lists
// the oldest of its newest maxAscendingSummaries traces.
const maxAscendingSummaries = 10 * MaxQueryLimit

// GetTraces queries X-Ray for trace summaries matching the given parameters.
func (c *Client) GetTraces(ctx context.Context, params TracesQueryParams) (*TracesResult, error) {
	startedAt := time.Now()

	limit := params.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > MaxQueryLimit {
		limit = MaxQueryLimit
	}

	// The newest limit traces are among the first limit summaries X-Ray
	// returns. One more summary is read, so that total is larger than the
	// number of traces returned whenever the range holds more: a caller that
	// pages by raising limit takes a total equal to the number of traces in the
	// same response as the end of the range. The oldest limit traces can be
	// anywhere in the range, so an ascending list reads the whole range, up to
	// maxAscendingSummaries, before it is cut.
	ascending := params.SortOrder == sortOrderAsc
	readLimit := limit + 1
	if ascending {
		readLimit = maxAscendingSummaries
	}

	filterExprs := traceFilterExpressions(params.Scope)
	var allSummaries []xraytypes.TraceSummary
	for _, filterExpr := range filterExprs {
		summaries, more, err := c.getTraceSummaries(ctx, params, filterExpr, readLimit)
		if err != nil {
			return nil, err
		}
		if ascending && more {
			c.logger.Warn("Time range holds more traces than an ascending list reads, older traces are left out",
				slog.Int("summariesRead", len(summaries)))
		}
		allSummaries = appendNewTraceSummaries(allSummaries, summaries)
	}
	// The summaries are sorted before the cut: X-Ray documents no order within
	// what it returns, and two filter expressions are read one after the other.
	if ascending {
		sortTraceSummariesAsc(allSummaries)
	} else {
		sortTraceSummariesDesc(allSummaries)
	}

	// More summaries than maxTracesTotal can be read: whole pages are kept, two
	// filter expressions are merged, and an ascending list reads the range.
	total := min(len(allSummaries), maxTracesTotal)
	if len(allSummaries) > limit {
		allSummaries = allSummaries[:limit]
	}

	traces := make([]TraceEntry, 0, len(allSummaries))
	for _, summary := range allSummaries {
		entry := traceSummaryToEntry(summary)
		traces = append(traces, entry)
	}

	traces, dropped, err := c.enrichTraceEntries(ctx, params, traces)
	if err != nil {
		return nil, err
	}
	// Only the traces read here are known to lack a root span, so
	// the ones past the limit stay counted.
	total = max(total-dropped, len(traces))
	sortTraceEntries(traces, params.SortOrder)

	tookMs := int(time.Since(startedAt).Milliseconds())
	return &TracesResult{
		Traces: traces,
		Total:  total,
		TookMs: tookMs,
	}, nil
}

// getTraceSummaries pages through the trace summaries matching filterExpr until it has read limit
// of them or there are no more, and reports whether X-Ray had more pages when it stopped. Only the
// ID and the start time of a summary are kept, the two fields the list is built from, so that a
// long read stays small.
func (c *Client) getTraceSummaries(ctx context.Context, params TracesQueryParams, filterExpr string, limit int) ([]xraytypes.TraceSummary, bool, error) {
	input := &xray.GetTraceSummariesInput{
		StartTime:     aws.Time(params.StartTime),
		EndTime:       aws.Time(params.EndTime),
		TimeRangeType: xraytypes.TimeRangeTypeTraceId,
	}
	if filterExpr != "" {
		input.FilterExpression = aws.String(filterExpr)
	}

	var summaries []xraytypes.TraceSummary
	var nextToken *string

	for {
		if nextToken != nil {
			input.NextToken = nextToken
		}

		output, err := c.xray.GetTraceSummaries(ctx, input)
		if err != nil {
			c.logger.Error("Failed to get trace summaries from X-Ray", slog.Any("error", err))
			return nil, false, fmt.Errorf("failed to get trace summaries: %w", err)
		}

		for _, s := range output.TraceSummaries {
			summaries = append(summaries, xraytypes.TraceSummary{Id: s.Id, StartTime: s.StartTime})
		}

		more := aws.ToString(output.NextToken) != ""
		if !more || len(summaries) >= limit {
			return summaries, more, nil
		}
		nextToken = output.NextToken
	}
}

// appendNewTraceSummaries appends the summaries of traces not already in to.
func appendNewTraceSummaries(to, summaries []xraytypes.TraceSummary) []xraytypes.TraceSummary {
	seen := make(map[string]bool, len(to))
	for _, s := range to {
		seen[aws.ToString(s.Id)] = true
	}
	for _, s := range summaries {
		if id := aws.ToString(s.Id); !seen[id] {
			seen[id] = true
			to = append(to, s)
		}
	}
	return to
}

// GetSpans queries X-Ray for the spans (segments + subsegments) of a given trace
// that match the search scope and the time range. BatchGetTraces accepts only
// trace IDs and no filter expression, so every span is checked here, before
// the limit and the total are applied. A trace with no matching span returns an
// empty list, the same as a trace that does not exist.
func (c *Client) GetSpans(ctx context.Context, params TracesQueryParams) (*SpansResult, error) {
	startedAt := time.Now()

	traces, err := c.batchGetTraces(ctx, []string{toXRayTraceID(params.TraceID)})
	if err != nil {
		return nil, err
	}

	if len(traces) == 0 {
		return &SpansResult{
			Spans:  []SpanEntry{},
			Total:  0,
			TookMs: int(time.Since(startedAt).Milliseconds()),
		}, nil
	}

	spans := flattenTrace(traces[0], params, params.IncludeAttributes)
	sortSpanEntries(spans, params.SortOrder)

	limit := params.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > MaxQueryLimit {
		limit = MaxQueryLimit
	}

	total := len(spans)
	if len(spans) > limit {
		spans = spans[:limit]
	}

	return &SpansResult{
		Spans:  spans,
		Total:  total,
		TookMs: int(time.Since(startedAt).Milliseconds()),
	}, nil
}

// ErrSpanNotFound is returned by GetSpanDetail when the trace or the span does
// not exist, or when the span carries no OpenChoreo identity.
var ErrSpanNotFound = errors.New("span not found")

// GetSpanDetail queries X-Ray for a specific span within a trace. The request
// carries no search scope, so the caller authorizes on the OpenChoreo resource
// attributes of the returned span. A span without an openchoreo.dev/namespace
// resource attribute is reported as ErrSpanNotFound, so only OpenChoreo spans
// are served from the X-Ray account.
//
// A span is built from the one segment document that holds it, so the trace is
// read a page at a time and the read stops at the page with the span.
func (c *Client) GetSpanDetail(ctx context.Context, params TracesQueryParams) (*SpanDetailResult, error) {
	var detail *SpanDetail
pages:
	for page, err := range c.tracePages(ctx, []string{toXRayTraceID(params.TraceID)}) {
		if err != nil {
			return nil, err
		}
		for _, trace := range page {
			if detail = findSpanDetail(trace, params.SpanID); detail != nil {
				break pages
			}
		}
	}

	if detail == nil {
		return nil, ErrSpanNotFound
	}
	if ns, _ := detail.ResourceAttributes[resourceNamespace].(string); ns == "" {
		return nil, ErrSpanNotFound
	}

	return &SpanDetailResult{Span: *detail}, nil
}

const batchGetTracesMaxIDs = 5

// batchGetTracesRetryDelay is how long batchGetTracesPage waits before it
// retries a failed call.
const batchGetTracesRetryDelay = 250 * time.Millisecond

// batchGetTraces fetches the given X-Ray trace IDs and reads every page. A trace
// whose segments span several pages is returned once, with all its segments.
// Traces X-Ray has not finished processing are left out.
func (c *Client) batchGetTraces(ctx context.Context, ids []string) ([]xraytypes.Trace, error) {
	var traces []xraytypes.Trace
	index := make(map[string]int, len(ids))

	for page, err := range c.tracePages(ctx, ids) {
		if err != nil {
			return nil, err
		}
		for _, t := range page {
			id := aws.ToString(t.Id)
			if i, ok := index[id]; ok && id != "" {
				traces[i].Segments = append(traces[i].Segments, t.Segments...)
				continue
			}
			index[id] = len(traces)
			traces = append(traces, t)
		}
	}

	return traces, nil
}

// tracePages reads the given X-Ray trace IDs, at most batchGetTracesMaxIDs per
// call, and yields the traces of each page X-Ray returns, following NextToken.
// A trace whose segments span several pages is yielded once for each of them,
// with the segments of that page. The read ends when the caller stops ranging,
// or with the error of a call that failed.
func (c *Client) tracePages(ctx context.Context, ids []string) iter.Seq2[[]xraytypes.Trace, error] {
	return func(yield func([]xraytypes.Trace, error) bool) {
		for start := 0; start < len(ids); start += batchGetTracesMaxIDs {
			end := min(start+batchGetTracesMaxIDs, len(ids))
			input := &xray.BatchGetTracesInput{TraceIds: ids[start:end]}

			for {
				out, err := c.batchGetTracesPage(ctx, input)
				if err != nil {
					c.logger.Error("Failed to batch get traces from X-Ray", slog.Any("error", err))
					yield(nil, fmt.Errorf("failed to batch get traces: %w", err))
					return
				}
				if !yield(out.Traces, nil) {
					return
				}

				if out.NextToken == nil || *out.NextToken == "" {
					break
				}
				input = &xray.BatchGetTracesInput{TraceIds: ids[start:end], NextToken: out.NextToken}
			}
		}
	}
}

// batchGetTracesPage reads one page of BatchGetTraces. A failed call is tried
// once more after a short wait, on top of the SDK's own retries: a traces list
// makes one call for every batchGetTracesMaxIDs traces, and fails as a whole
// when one of them does. A request that was cancelled or that X-Ray rejects as
// invalid is not tried again.
func (c *Client) batchGetTracesPage(ctx context.Context, input *xray.BatchGetTracesInput) (*xray.BatchGetTracesOutput, error) {
	out, err := c.xray.BatchGetTraces(ctx, input)
	var invalid *xraytypes.InvalidRequestException
	if err == nil || ctx.Err() != nil || errors.As(err, &invalid) {
		return out, err
	}

	c.logger.Warn("BatchGetTraces failed, retrying once", slog.Any("error", err))
	timer := time.NewTimer(c.batchRetryDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, err
	case <-timer.C:
	}
	return c.xray.BatchGetTraces(ctx, input)
}

// maxLoggedTraceIDs bounds the trace IDs written to one log record.
const maxLoggedTraceIDs = 20

// enrichTraceEntries fetches the full traces with BatchGetTraces and fills in
// each entry from the trace's spans that match the scope and time range of
// params, the spans the spans endpoint matches for it: the span count,
// start, end and duration, whether any of them has an error status, and the
// root span, which rootSpan picks. A trace without a root span among those
// spans is dropped. So is a trace X-Ray lists but returns no segments for,
// such as one it has not finished processing. It returns the entries kept, in
// their input order, and the number dropped.
//
// The traces are read and summarized one BatchGetTraces call at a time. A
// trace's documents carry every attribute of its spans, prompts and completions
// included, so only the documents of one call are held at once.
func (c *Client) enrichTraceEntries(ctx context.Context, params TracesQueryParams, traces []TraceEntry) ([]TraceEntry, int, error) {
	kept := make([]TraceEntry, 0, len(traces))
	var unread []string

	for start := 0; start < len(traces); start += batchGetTracesMaxIDs {
		batch := traces[start:min(start+batchGetTracesMaxIDs, len(traces))]
		ids := make([]string, 0, len(batch))
		for _, t := range batch {
			ids = append(ids, toXRayTraceID(t.TraceID))
		}

		fetched, err := c.batchGetTraces(ctx, ids)
		if err != nil {
			return nil, 0, err
		}
		byID := make(map[string]xraytypes.Trace, len(fetched))
		for _, t := range fetched {
			byID[aws.ToString(t.Id)] = t
		}

		for _, entry := range batch {
			t, ok := byID[toXRayTraceID(entry.TraceID)]
			if !ok || len(t.Segments) == 0 {
				unread = append(unread, entry.TraceID)
				continue
			}
			scoped := scopeTrace(t, params)
			if summarizeTrace(&entry, scoped.matching(), scoped.rootSpan()) {
				kept = append(kept, entry)
			}
		}
	}

	if len(unread) > 0 {
		c.logger.Warn("X-Ray returned no segments for listed traces, leaving them out of the list",
			slog.Int("count", len(unread)),
			slog.Any("traceIds", unread[:min(len(unread), maxLoggedTraceIDs)]))
	}

	return kept, len(traces) - len(kept), nil
}

// summarizeTrace fills in entry from the spans of its trace that match the
// query and from root, the trace's root span, which is one of them. It reports
// false, and fills in nothing, for a trace without a root span.
func summarizeTrace(entry *TraceEntry, spans []SpanEntry, root *SpanEntry) bool {
	if root == nil {
		return false
	}

	var minStart, maxEnd time.Time
	hasErrors := false
	for i := range spans {
		s := &spans[i]
		if minStart.IsZero() || s.StartTime.Before(minStart) {
			minStart = s.StartTime
		}
		if s.EndTime.After(maxEnd) {
			maxEnd = s.EndTime
		}
		if s.Status == spanStatusError {
			hasErrors = true
		}
	}

	entry.SpanCount = len(spans)
	entry.StartTime = minStart
	entry.EndTime = maxEnd
	entry.DurationNs = maxEnd.Sub(minStart).Nanoseconds()
	entry.HasErrors = hasErrors
	entry.RootSpanID = root.SpanID
	entry.RootSpanName = root.SpanName
	entry.RootSpanKind = root.SpanKind
	entry.TraceName = root.SpanName
	return true
}

// scopedSpan is a span in the search scope, with whether it is also in the
// time range of the query.
type scopedSpan struct {
	SpanEntry
	inWindow bool
}

// scopedTrace is what the traces list reads from one trace: its spans in the
// search scope, whatever their time, and for every span of the trace whether
// it is in scope.
type scopedTrace struct {
	spans   []scopedSpan
	inScope map[string]bool
}

// scopeTrace reads the segments and subsegments of an X-Ray trace into a
// scopedTrace. Each span is judged on its own annotations and timestamps, as
// in flattenTrace.
func scopeTrace(trace xraytypes.Trace, params TracesQueryParams) scopedTrace {
	st := scopedTrace{inScope: map[string]bool{}}
	for _, segment := range trace.Segments {
		if segment.Document == nil {
			continue
		}

		var seg xraySegment
		if err := json.Unmarshal([]byte(*segment.Document), &seg); err != nil {
			continue
		}

		st.add(&seg, "", params, false)
	}
	return st
}

// add records a segment and its subsegments. isSubsegment is false only for
// the top-level segment documents of a trace.
func (st *scopedTrace) add(seg *xraySegment, parentID string, params TracesQueryParams, isSubsegment bool) {
	inScope := matchesScope(seg.Annotations, params.Scope)
	st.inScope[seg.ID] = st.inScope[seg.ID] || inScope
	if inScope {
		st.spans = append(st.spans, scopedSpan{
			SpanEntry: segmentToSpanEntry(seg, parentID, false, segmentResource{}, isSubsegment),
			inWindow:  withinTimeRange(seg, params.StartTime, params.EndTime),
		})
	}

	for i := range seg.Subsegments {
		st.add(&seg.Subsegments[i], seg.ID, params, true)
	}
}

// matching returns the spans that match the scope and time range of the
// query, the spans flattenTrace returns.
func (st scopedTrace) matching() []SpanEntry {
	spans := make([]SpanEntry, 0, len(st.spans))
	for i := range st.spans {
		if st.spans[i].inWindow {
			spans = append(spans, st.spans[i].SpanEntry)
		}
	}
	return spans
}

// rootSpan returns the root span of the trace for the search scope, or nil
// when the trace has none in the time range.
//
// A span in scope without a parent is the root, as in the OpenSearch adapter.
//
// A trace that starts outside the scope, at a gateway or in another component,
// has no such span. Its root is the span through which it enters the scope: a
// span in scope whose parent is a span of the trace outside the scope. The
// parent may also be missing from the trace, when the caller exports no spans
// or has not exported them yet. Only a server or consumer span is taken as the
// root then. Its caller is another process, while the missing parent of any
// other span is a span of the same process that X-Ray has yet to receive.
//
// When several spans qualify, the earliest one is the root. The root is picked
// from the whole trace and then has to be in the time range. A trace whose root
// is outside the time range has none, whatever its other spans, so a time
// range that cuts through a trace never turns another span into the root.
func (st scopedTrace) rootSpan() *SpanEntry {
	var root, entry *scopedSpan

	for i := range st.spans {
		s := &st.spans[i]
		if s.ParentSpanID == "" {
			if root == nil || spanBefore(&s.SpanEntry, &root.SpanEntry) {
				root = s
			}
			continue
		}

		parentInScope, parentRecorded := st.inScope[s.ParentSpanID]
		if parentInScope {
			continue
		}
		if !parentRecorded && s.SpanKind != spanKindServer && s.SpanKind != spanKindConsumer {
			continue
		}
		if entry == nil || spanBefore(&s.SpanEntry, &entry.SpanEntry) {
			entry = s
		}
	}

	if root == nil {
		root = entry
	}
	if root == nil || !root.inWindow {
		return nil
	}
	return &root.SpanEntry
}

// spanBefore orders spans by start time, and by span ID when they start
// together.
func spanBefore(a, b *SpanEntry) bool {
	return a.StartTime.Before(b.StartTime) || (a.StartTime.Equal(b.StartTime) && a.SpanID < b.SpanID)
}

// OpenChoreo span attributes indexed as X-Ray annotations by the awsxray
// exporter's indexed_attributes. X-Ray annotation keys preserve dots and
// convert slashes/hyphens to underscores, so these are the keys that appear
// both in filter expressions and on a segment document's "annotations" object.
const (
	annotationNamespace      = "openchoreo.dev_namespace"
	annotationProjectUID     = "openchoreo.dev_project_uid"
	annotationComponentUID   = "openchoreo.dev_component_uid"
	annotationEnvironmentUID = "openchoreo.dev_environment_uid"
	annotationReleaseLineUID = "openchoreo.dev_release_line_uid"
	// annotationReleaseLineComponentUID is the component UID on a release line's spans, which
	// don't carry annotationComponentUID.
	annotationReleaseLineComponentUID = "openchoreo.dev_release_line_component_uid"
)

// OpenChoreo resource attribute keys, as the collector's k8sattributes
// processor sets them from the workload pod labels.
const (
	resourceNamespace               = "openchoreo.dev/namespace"
	resourceProjectUID              = "openchoreo.dev/project-uid"
	resourceComponentUID            = "openchoreo.dev/component-uid"
	resourceEnvironmentUID          = "openchoreo.dev/environment-uid"
	resourceReleaseLineUID          = "openchoreo.dev/release-line-uid"
	resourceReleaseLineComponentUID = "openchoreo.dev/release-line-component-uid"
)

// identityKeys pairs each indexed annotation with the resource attribute the
// collector copied it from. Together they are the OpenChoreo identity of a span.
// A release line's spans carry the release line keys in place of the component UID.
var identityKeys = []struct {
	annotation string
	resource   string
}{
	{annotationNamespace, resourceNamespace},
	{annotationProjectUID, resourceProjectUID},
	{annotationComponentUID, resourceComponentUID},
	{annotationEnvironmentUID, resourceEnvironmentUID},
	{annotationReleaseLineUID, resourceReleaseLineUID},
	{annotationReleaseLineComponentUID, resourceReleaseLineComponentUID},
}

// otelResourceMetadataPrefix is the prefix the awsxray exporter gives the
// resource attributes it stores under a segment's metadata.default.
const otelResourceMetadataPrefix = "otel.resource."

// buildFilterExpression constructs an X-Ray filter expression from the search scope.
// Keys containing dots must use annotation[key] filter syntax.
func buildFilterExpression(scope Scope) string {
	return filterExpression(scope, annotationComponentUID)
}

// filterExpression builds the filter expression of the scope, matching its component UID on
// componentAnnotation. A release line matches on its UID alone, in place of the component.
func filterExpression(scope Scope, componentAnnotation string) string {
	var parts []string

	if scope.Namespace != "" {
		parts = append(parts, fmt.Sprintf("annotation[%s] = %q", annotationNamespace, scope.Namespace))
	}
	if scope.ProjectID != "" {
		parts = append(parts, fmt.Sprintf("annotation[%s] = %q", annotationProjectUID, scope.ProjectID))
	}
	if scope.ReleaseLineID != "" {
		parts = append(parts, fmt.Sprintf("annotation[%s] = %q", annotationReleaseLineUID, scope.ReleaseLineID))
	} else if scope.ComponentID != "" {
		parts = append(parts, fmt.Sprintf("annotation[%s] = %q", componentAnnotation, scope.ComponentID))
	}
	if scope.EnvironmentID != "" {
		parts = append(parts, fmt.Sprintf("annotation[%s] = %q", annotationEnvironmentUID, scope.EnvironmentID))
	}

	return strings.Join(parts, " AND ")
}

// traceFilterExpressions returns the filter expressions whose traces together match the scope. A
// filter expression tests a whole trace, which may hold spans of other release lines, so the main
// line matches on the component UID annotation alone, which only its spans carry. Every line adds
// an expression on the release line component UID annotation, since filter expressions document no
// grouping to OR the two in one.
func traceFilterExpressions(scope Scope) []string {
	exprs := []string{buildFilterExpression(scope)}
	if scope.ReleaseLineID == "" && scope.ComponentID != "" && scope.AllReleaseLines {
		exprs = append(exprs, filterExpression(scope, annotationReleaseLineComponentUID))
	}
	return exprs
}

// matchesScope reports whether a span's own annotations satisfy the search
// scope. The namespace is always required, so an unscoped request matches
// nothing. The project, component and environment UIDs constrain the match
// only when they are set on the scope.
func matchesScope(annotations map[string]interface{}, scope Scope) bool {
	if scope.Namespace == "" {
		return false
	}
	return annotationEquals(annotations, annotationNamespace, scope.Namespace) &&
		annotationEquals(annotations, annotationProjectUID, scope.ProjectID) &&
		matchesReleaseLine(annotations, scope) &&
		annotationEquals(annotations, annotationEnvironmentUID, scope.EnvironmentID)
}

// matchesReleaseLine reports whether a span is on the scope's lines of its component. The
// component UID alone keeps its main line, whose spans carry no release line UID. A release line's
// spans carry the component UID under another annotation than the main line's, so AllReleaseLines
// matches either and covers every line. One release line matches on its UID alone. Without a
// component or a line every span matches.
func matchesReleaseLine(annotations map[string]interface{}, scope Scope) bool {
	switch {
	case scope.ReleaseLineID != "":
		return annotationEquals(annotations, annotationReleaseLineUID, scope.ReleaseLineID)
	case scope.ComponentID == "":
		return true
	case scope.AllReleaseLines:
		return annotationEquals(annotations, annotationComponentUID, scope.ComponentID) ||
			annotationEquals(annotations, annotationReleaseLineComponentUID, scope.ComponentID)
	}
	_, onReleaseLine := annotations[annotationReleaseLineUID]
	return annotationEquals(annotations, annotationComponentUID, scope.ComponentID) && !onReleaseLine
}

// annotationEquals reports whether the annotation matches want. An empty want
// is treated as "not scoped" and always matches. A missing or non-string
// annotation value never matches a scoped field.
func annotationEquals(annotations map[string]interface{}, key, want string) bool {
	if want == "" {
		return true
	}
	got, ok := annotations[key].(string)
	return ok && got == want
}

// spanIdentity reverse-maps a span's OpenChoreo annotations to resource
// attribute keys (openchoreo.dev_namespace to openchoreo.dev/namespace,
// openchoreo.dev_project_uid to openchoreo.dev/project-uid, and so on).
// Missing, empty and non-string values are left out.
func spanIdentity(annotations map[string]interface{}) map[string]string {
	identity := make(map[string]string, len(identityKeys))
	for _, k := range identityKeys {
		if v, ok := annotations[k.annotation].(string); ok && v != "" {
			identity[k.resource] = v
		}
	}
	return identity
}

// completeIdentity reports whether an identity carries the namespace, the
// project and environment UIDs and the UIDs of its line: the component UID on
// the main line, or the release line and its component's UIDs on a release line.
// Only a complete identity pins a span to a single component line in a single
// environment, so only a complete identity can have names attributed to it.
func completeIdentity(id map[string]string) bool {
	for _, k := range []string{resourceNamespace, resourceProjectUID, resourceEnvironmentUID} {
		if id[k] == "" {
			return false
		}
	}
	return id[resourceComponentUID] != "" ||
		(id[resourceReleaseLineUID] != "" && id[resourceReleaseLineComponentUID] != "")
}

// sameIdentity reports whether two complete identities agree on the namespace
// and all their UIDs. An incomplete identity never matches.
func sameIdentity(a, b map[string]string) bool {
	if !completeIdentity(a) || !completeIdentity(b) {
		return false
	}
	for _, k := range identityKeys {
		if a[k.resource] != b[k.resource] {
			return false
		}
	}
	return true
}

// segmentResource is the OTel resource of a top-level segment document. The
// awsxray exporter stores resource attributes only on segments, never on
// subsegments, so the subsegments nested in a segment can take their resource
// names from here, but only when they share the segment's identity.
type segmentResource struct {
	// identity is the segment's own OpenChoreo identity from its annotations,
	// the same values the span list filters on.
	identity map[string]string
	// attrs holds the resource attributes lifted from the segment metadata
	// with bare keys, or nil when they cannot be attributed to identity.
	attrs map[string]interface{}
}

// newSegmentResource lifts the resource attributes the exporter wrote into
// metadata.default."otel.resource.<key>" of a top-level segment. The lifted
// attributes are kept only when the segment's annotations carry a complete
// identity and the lifted metadata carries the same complete identity, so
// resource names are never attached to an identity they were not exported with.
func newSegmentResource(seg *xraySegment) segmentResource {
	res := segmentResource{identity: spanIdentity(seg.Annotations)}
	if !completeIdentity(res.identity) {
		return res
	}

	defaults, _ := seg.Metadata["default"].(map[string]interface{})
	lifted := make(map[string]interface{})
	for k, v := range defaults {
		if key, ok := strings.CutPrefix(k, otelResourceMetadataPrefix); ok && key != "" {
			lifted[key] = v
		}
	}

	for _, k := range identityKeys {
		if v, _ := lifted[k.resource].(string); v != res.identity[k.resource] {
			return res
		}
	}

	res.attrs = lifted
	return res
}

// spanResourceAttributes builds the resource attributes of a span. Every span
// carries its own OpenChoreo identity from its annotations. The enclosing
// segment's lifted resource (the OpenChoreo names, k8s.* and service.*
// attributes) is added only when the span's complete identity equals the
// segment's: a subsegment can belong to another service than the segment X-Ray
// nests it under, and must not inherit that service's names. Names that cannot
// be established stay absent, which fails closed for scoped callers.
func spanResourceAttributes(seg *xraySegment, enclosing segmentResource) map[string]interface{} {
	attrs := make(map[string]interface{})

	identity := spanIdentity(seg.Annotations)
	if enclosing.attrs != nil && sameIdentity(identity, enclosing.identity) {
		for k, v := range enclosing.attrs {
			attrs[k] = v
		}
	}
	for k, v := range buildResourceAttributes(seg) {
		attrs[k] = v
	}
	for k, v := range identity {
		attrs[k] = v
	}

	return attrs
}

// toXRayTraceID converts a plain OTLP trace ID (32 hex chars) to the X-Ray format
// (1-{8 hex timestamp}-{24 hex random}). If the ID is already in X-Ray format, it is
// returned as-is.
func toXRayTraceID(traceID string) string {
	if strings.HasPrefix(traceID, "1-") {
		return traceID
	}
	traceID = strings.TrimSpace(traceID)
	if len(traceID) == 32 {
		return fmt.Sprintf("1-%s-%s", traceID[:8], traceID[8:])
	}
	return traceID
}

// fromXRayTraceID converts an X-Ray trace ID back to a plain 32-char hex string.
func fromXRayTraceID(xrayID string) string {
	if !strings.HasPrefix(xrayID, "1-") {
		return xrayID
	}
	parts := strings.SplitN(xrayID, "-", 3)
	if len(parts) == 3 {
		return parts[1] + parts[2]
	}
	return xrayID
}

// traceSummaryToEntry starts the TraceEntry of an X-Ray TraceSummary. The
// summary describes the whole trace, so the rest of the entry is filled in
// from the spans that match the query by enrichTraceEntries.
func traceSummaryToEntry(summary xraytypes.TraceSummary) TraceEntry {
	return TraceEntry{TraceID: fromXRayTraceID(aws.ToString(summary.Id))}
}

// sortTraceEntries sorts trace entries by start time, newest first unless
// sortOrder is "asc", the order the OpenSearch adapter returns traces in.
func sortTraceEntries(traces []TraceEntry, sortOrder string) {
	sort.SliceStable(traces, func(i, j int) bool {
		if sortOrder == sortOrderAsc {
			return traces[i].StartTime.Before(traces[j].StartTime)
		}
		return traces[i].StartTime.After(traces[j].StartTime)
	})
}

// sortSpanEntries sorts span entries by start time, newest first unless
// sortOrder is "asc", the order the OpenSearch adapter returns spans in.
func sortSpanEntries(spans []SpanEntry, sortOrder string) {
	sort.SliceStable(spans, func(i, j int) bool {
		if sortOrder == sortOrderAsc {
			return spans[i].StartTime.Before(spans[j].StartTime)
		}
		return spans[i].StartTime.After(spans[j].StartTime)
	})
}

// extractStartTimeFromXRayID parses the timestamp portion from an X-Ray trace ID.
// Format: 1-{8 hex epoch}-{24 hex random}
func extractStartTimeFromXRayID(id *string) time.Time {
	if id == nil {
		return time.Time{}
	}
	parts := strings.SplitN(*id, "-", 3)
	if len(parts) != 3 || len(parts[1]) != 8 {
		return time.Time{}
	}
	var epoch int64
	_, err := fmt.Sscanf(parts[1], "%x", &epoch)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(epoch, 0)
}

// sortTraceSummariesDesc sorts trace summaries by start time descending (in-place).
func sortTraceSummariesDesc(summaries []xraytypes.TraceSummary) {
	sort.SliceStable(summaries, func(i, j int) bool {
		return traceSummaryStartTime(summaries[i]).After(traceSummaryStartTime(summaries[j]))
	})
}

// traceSummaryStartTime returns the start time of a trace summary, or of its trace ID without one.
func traceSummaryStartTime(summary xraytypes.TraceSummary) time.Time {
	if summary.StartTime != nil {
		return *summary.StartTime
	}
	return extractStartTimeFromXRayID(summary.Id)
}

// sortTraceSummariesAsc sorts trace summaries by start time ascending (in-place).
func sortTraceSummariesAsc(summaries []xraytypes.TraceSummary) {
	sort.SliceStable(summaries, func(i, j int) bool {
		return traceSummaryStartTime(summaries[i]).Before(traceSummaryStartTime(summaries[j]))
	})
}

// xraySegment represents a parsed X-Ray segment document.
type xraySegment struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	TraceID     string                 `json:"trace_id"`
	StartTime   json.Number            `json:"start_time"`
	EndTime     json.Number            `json:"end_time"`
	ParentID    string                 `json:"parent_id"`
	Fault       bool                   `json:"fault"`
	Error       bool                   `json:"error"`
	Throttle    bool                   `json:"throttle"`
	Origin      string                 `json:"origin"`
	Type        string                 `json:"type"`
	Annotations map[string]interface{} `json:"annotations"`
	Metadata    map[string]interface{} `json:"metadata"`
	HTTP        map[string]interface{} `json:"http"`
	SQL         map[string]interface{} `json:"sql"`
	User        string                 `json:"user"`
	AWS         map[string]interface{} `json:"aws"`
	Subsegments []xraySegment          `json:"subsegments"`
	Namespace   string                 `json:"namespace"`
	// Cause is either a cause object or a plain string holding the ID of the
	// segment that carries the cause, so it is kept raw and decoded lazily.
	Cause json.RawMessage `json:"cause"`
}

// xrayCause is the object form of an X-Ray segment `cause` field. The AWS X-Ray
// exporter in the OpenTelemetry Collector writes the OTel span status message
// (or the exception recorded on the span) into the first exception entry.
type xrayCause struct {
	Exceptions []struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"exceptions"`
}

// flattenTrace extracts the segments and subsegments of an X-Ray trace that
// match the scope and time range of params into a flat list of SpanEntry. Each
// span is judged on its own annotations and timestamps, independent of
// includeAttributes and of the segment it is nested in.
func flattenTrace(trace xraytypes.Trace, params TracesQueryParams, includeAttributes bool) []SpanEntry {
	spans := []SpanEntry{}

	traceID := ""
	if trace.Id != nil {
		traceID = fromXRayTraceID(*trace.Id)
	}

	for _, segment := range trace.Segments {
		if segment.Document == nil {
			continue
		}

		var seg xraySegment
		if err := json.Unmarshal([]byte(*segment.Document), &seg); err != nil {
			continue
		}

		flattenSegment(&seg, "", traceID, params, includeAttributes, newSegmentResource(&seg), false, &spans)
	}

	return spans
}

// flattenSegment recursively flattens a segment and its subsegments, keeping
// only the spans that match the scope and time range of params. The
// subsegments of a span that does not match are still visited, since each is
// judged on its own annotations and timestamps.
// enclosing is the resource of the top-level segment document the span is in.
// isSubsegment is false only for the top-level segment documents of a trace.
func flattenSegment(seg *xraySegment, parentID string, traceID string, params TracesQueryParams, includeAttributes bool, enclosing segmentResource, isSubsegment bool, spans *[]SpanEntry) {
	if matchesScope(seg.Annotations, params.Scope) && withinTimeRange(seg, params.StartTime, params.EndTime) {
		*spans = append(*spans, segmentToSpanEntry(seg, parentID, includeAttributes, enclosing, isSubsegment))
	}

	for i := range seg.Subsegments {
		flattenSegment(&seg.Subsegments[i], seg.ID, traceID, params, includeAttributes, enclosing, true, spans)
	}
}

// withinTimeRange reports whether a span starts at or after start and ends at
// or before end, the same bounds the OpenSearch adapter applies to span
// documents. A zero bound is treated as unbounded. An in-progress segment or
// subsegment has no end_time, so it cannot be shown to end before an upper
// bound and is excluded whenever one is set.
func withinTimeRange(seg *xraySegment, start, end time.Time) bool {
	if !start.IsZero() && jsonNumberToNanos(seg.StartTime) < start.UnixNano() {
		return false
	}
	if !end.IsZero() {
		endNs := jsonNumberToNanos(seg.EndTime)
		if endNs == 0 || endNs > end.UnixNano() {
			return false
		}
	}
	return true
}

// Span attributes the collector's transform/openchoreo_span_fields processor
// sets from what the awsxray exporter does not keep: the segment name is the
// service name for server spans, the span kind is not recorded, the fault/error
// flags are derived from HTTP status codes as well as from the span status, the
// status description is replaced by the exception recorded on the span, and the
// HTTP, network, database, RPC, AWS SDK and user attributes are moved into
// segment fields under other names or dropped. They reach X-Ray as segment
// metadata. The adapter reads the original span name, kind, status and
// attributes from them and leaves them out of the span attributes it returns.
const (
	spanNameAttribute   = "openchoreo.dev/span-name"
	spanKindAttribute   = "openchoreo.dev/span-kind"
	spanStatusAttribute = "openchoreo.dev/span-status"
	// spanStatusMessageAttribute holds the status description of a span with
	// an error status, and is absent when the span has none.
	spanStatusMessageAttribute = "openchoreo.dev/span-status-message"
	// spanAttributesAttribute holds a map of the span attributes the exporter
	// consumes, under their original keys. The SQL text is kept there with an
	// empty value, since the exporter stores it in the segment's sql block.
	spanAttributesAttribute = "openchoreo.dev/span-attributes"
)

// Span kinds, in the upper case form the adapter returns.
const (
	spanKindServer   = "SERVER"
	spanKindClient   = "CLIENT"
	spanKindInternal = "INTERNAL"
	spanKindProducer = "PRODUCER"
	spanKindConsumer = "CONSUMER"
)

// Span status codes, as in the OTel span status model and the OpenSearch adapter.
const (
	spanStatusOK    = "ok"
	spanStatusError = "error"
	spanStatusUnset = "unset"
)

// segmentToSpanEntry converts an X-Ray segment or subsegment to a SpanEntry.
func segmentToSpanEntry(seg *xraySegment, parentID string, includeAttributes bool, enclosing segmentResource, isSubsegment bool) SpanEntry {
	status := segmentStatus(seg)
	kind := segmentKind(seg, isSubsegment)
	entry := SpanEntry{
		SpanID:        seg.ID,
		SpanName:      segmentSpanName(seg),
		ParentSpanID:  parentID,
		Status:        status,
		StatusMessage: statusMessage(seg, status),
		SpanKind:      kind,
	}

	if seg.ParentID != "" {
		entry.ParentSpanID = seg.ParentID
	}

	startNs := jsonNumberToNanos(seg.StartTime)
	endNs := jsonNumberToNanos(seg.EndTime)
	entry.StartTime = time.Unix(0, startNs)
	entry.EndTime = time.Unix(0, endNs)
	entry.DurationNs = endNs - startNs

	if includeAttributes {
		entry.Attributes = buildSpanAttributes(seg, kind)
		entry.ResourceAttributes = spanResourceAttributes(seg, enclosing)
	}

	return entry
}

// defaultMetadata returns the segment's metadata.default namespace, where the
// awsxray exporter writes every span attribute it does not index or map to a
// segment field, and the resource attributes under "otel.resource.<key>".
func defaultMetadata(seg *xraySegment) map[string]interface{} {
	m, _ := seg.Metadata["default"].(map[string]interface{})
	return m
}

// preservedField returns the string the collector stored under key in the
// segment's default metadata, or "" when the span was exported without it.
func preservedField(seg *xraySegment, key string) string {
	v, _ := defaultMetadata(seg)[key].(string)
	return v
}

// segmentSpanName returns the span's own name when the collector preserved it,
// and the segment name otherwise.
func segmentSpanName(seg *xraySegment) string {
	if name := preservedField(seg, spanNameAttribute); name != "" {
		return name
	}
	return seg.Name
}

// segmentStatus returns the span status code. The OTel status code preserved
// by the collector is used when present, as the OpenSearch adapter reports it.
// Otherwise a span flagged as a fault, error or throttle is an error and any
// other span is unset, since X-Ray does not record an OK status.
func segmentStatus(seg *xraySegment) string {
	switch strings.ToLower(preservedField(seg, spanStatusAttribute)) {
	case spanStatusError:
		return spanStatusError
	case spanStatusOK:
		return spanStatusOK
	case spanStatusUnset:
		return spanStatusUnset
	}
	if seg.Fault || seg.Error || seg.Throttle {
		return spanStatusError
	}
	return spanStatusUnset
}

// statusMessage returns the status description of a span with the given status
// code. Only an error status carries one in the OTel status model, so none is
// returned for another status. The exporter writes a cause for every exception
// event, so a span that handled an exception and did not fail has one too.
//
// A span whose error status the collector preserved returns the description
// the collector preserved with it, which is empty when the span has none, as
// the OpenSearch adapter returns it. A span recorded without them returns the
// message of its cause.
func statusMessage(seg *xraySegment, status string) string {
	if status != spanStatusError {
		return ""
	}
	if strings.EqualFold(preservedField(seg, spanStatusAttribute), spanStatusError) {
		return preservedField(seg, spanStatusMessageAttribute)
	}
	return segmentStatusMessage(seg)
}

// segmentStatusMessage derives the human-readable status description from the
// X-Ray segment `cause`. The AWS X-Ray exporter stores the OTel span status
// message there as the first exception message, or the exception recorded on
// the span when there is one, so that message is preferred and the exception
// type is used only when no message was recorded. Returns "" when the segment
// carries no cause object, which is the case for successful spans and for
// errors that were flagged without a description.
func segmentStatusMessage(seg *xraySegment) string {
	if len(seg.Cause) == 0 {
		return ""
	}

	var cause xrayCause
	if err := json.Unmarshal(seg.Cause, &cause); err != nil {
		// `cause` is a string referencing another segment's cause; no message here.
		return ""
	}

	for _, ex := range cause.Exceptions {
		if ex.Message != "" {
			return ex.Message
		}
		if ex.Type != "" {
			return ex.Type
		}
	}

	return ""
}

// segmentKind returns the span kind in upper case (SERVER, CLIENT, INTERNAL,
// PRODUCER or CONSUMER). The OTel span kind preserved by the collector is used
// when it is one of those. A span exported without a kind is preserved as
// "Unspecified" and reported as INTERNAL, which OTLP allows a receiver to
// assume. Otherwise the kind is guessed from the segment: the exporter gives
// client and producer spans the "remote" or "aws" namespace, makes server,
// consumer and parentless spans top-level segments, and nests every other span
// as a subsegment. isSubsegment tells the caller's structural position apart
// from the document's own `type` field: subsegments nested inside a parent
// segment document, which is what BatchGetTraces returns, carry no `type`.
func segmentKind(seg *xraySegment, isSubsegment bool) string {
	switch kind := strings.ToUpper(preservedField(seg, spanKindAttribute)); kind {
	case spanKindServer, spanKindClient, spanKindInternal, spanKindProducer, spanKindConsumer:
		return kind
	case "UNSPECIFIED":
		return spanKindInternal
	}
	if seg.Namespace == "remote" || seg.Namespace == "aws" {
		return spanKindClient
	}
	if isSubsegment || seg.Type == "subsegment" {
		return spanKindInternal
	}
	return spanKindServer
}

// buildSpanAttributes rebuilds the span attributes the awsxray exporter
// spread over the segment, under the keys the span was exported with where X-Ray
// keeps them, so they match what the OpenSearch adapter returns:
//   - every span attribute in metadata.default, unchanged, apart from the
//     resource attributes ("otel.resource.*") and the fields the collector
//     preserves for the adapter;
//   - the annotations other than the OpenChoreo identity, which the collector
//     copies from the resource attributes and spanResourceAttributes returns;
//   - the attributes the exporter consumes, from the copy the collector
//     preserves of them. A span recorded without that copy gets them from the
//     http and sql blocks and the user, which the exporter builds from them,
//     under their current semantic convention keys.
//
// kind is the span kind segmentKind returns for the segment.
func buildSpanAttributes(seg *xraySegment, kind string) map[string]interface{} {
	attrs := make(map[string]interface{})

	if consumed, ok := defaultMetadata(seg)[spanAttributesAttribute].(map[string]interface{}); ok {
		for k, v := range consumed {
			attrs[k] = v
		}
		restoreSQLText(attrs, seg)
	} else {
		for k, v := range httpAttributes(seg.HTTP, kind) {
			attrs[k] = v
		}
		for k, v := range sqlAttributes(seg.SQL) {
			attrs[k] = v
		}
		if seg.User != "" {
			attrs["enduser.id"] = seg.User
		}
	}

	for k, v := range seg.Annotations {
		if !isIdentityAnnotation(k) {
			attrs[k] = v
		}
	}

	for k, v := range defaultMetadata(seg) {
		if strings.HasPrefix(k, otelResourceMetadataPrefix) || isPreservedSpanField(k) {
			continue
		}
		attrs[k] = v
	}

	return attrs
}

// isIdentityAnnotation reports whether key is one of the OpenChoreo identity
// annotations.
func isIdentityAnnotation(key string) bool {
	for _, k := range identityKeys {
		if k.annotation == key {
			return true
		}
	}
	return false
}

// isPreservedSpanField reports whether key is one of the attributes the
// collector sets to preserve what the exporter does not keep.
func isPreservedSpanField(key string) bool {
	switch key {
	case spanNameAttribute, spanKindAttribute, spanStatusAttribute, spanStatusMessageAttribute, spanAttributesAttribute:
		return true
	}
	return false
}

// sqlTextKeys are the attributes that hold a database statement, in the current
// and the earlier semantic conventions.
var sqlTextKeys = []string{"db.query.text", "db.statement"}

// restoreSQLText fills in the SQL text the collector left empty in its copy of
// the consumed attributes. For an SQL database the exporter moves the text to
// the sql block, so it is read from there. For any other database the text
// stays in metadata.default under its own key, which buildSpanAttributes copies
// afterwards. A key with no text to restore is removed.
func restoreSQLText(attrs map[string]interface{}, seg *xraySegment) {
	text, _ := seg.SQL["sanitized_query"].(string)
	for _, key := range sqlTextKeys {
		if v, ok := attrs[key]; !ok || v != "" {
			continue
		}
		if text == "" {
			delete(attrs, key)
			continue
		}
		attrs[key] = text
	}
}

// httpAttributes maps the segment's http block back to the HTTP semantic
// convention attributes the exporter builds it from. The block holds only the
// values the exporter derived from them, so the attributes it consumed without
// a place in the block are not recovered.
//
// The exporter fills client_ip from a client address attribute, and otherwise
// from the address of the network peer. It sets x_forwarded_for only in the
// first case. The peer of a server span is its client. The peer of any other
// span is the server it called, so there the value is a network.peer.address.
func httpAttributes(block map[string]interface{}, kind string) map[string]interface{} {
	attrs := make(map[string]interface{})
	request, _ := block["request"].(map[string]interface{})
	response, _ := block["response"].(map[string]interface{})

	clientIPKey := "network.peer.address"
	if forwarded, _ := request["x_forwarded_for"].(bool); forwarded || kind == spanKindServer {
		clientIPKey = "client.address"
	}

	copyField(attrs, "http.request.method", request, "method")
	copyField(attrs, "url.full", request, "url")
	copyField(attrs, "user_agent.original", request, "user_agent")
	copyField(attrs, clientIPKey, request, "client_ip")
	copyField(attrs, "http.response.status_code", response, "status")
	return attrs
}

// sqlAttributes maps the segment's sql block back to the database semantic
// convention attributes the exporter builds it from. The exporter writes the
// block only for SQL database systems, and appends "/<database name>" to the
// connection string.
func sqlAttributes(block map[string]interface{}) map[string]interface{} {
	attrs := make(map[string]interface{})
	copyField(attrs, "db.system.name", block, "database_type")
	copyField(attrs, "db.query.text", block, "sanitized_query")
	if cs, _ := block["connection_string"].(string); cs != "" {
		if i := strings.LastIndexByte(cs, '/'); i >= 0 && i < len(cs)-1 {
			attrs["db.namespace"] = cs[i+1:]
		}
	}
	return attrs
}

// copyField sets attrs[key] to src[field] when src has a non-empty value there.
func copyField(attrs map[string]interface{}, key string, src map[string]interface{}, field string) {
	v, ok := src[field]
	if !ok || v == nil || v == "" {
		return
	}
	attrs[key] = v
}

// buildResourceAttributes collects AWS-related and origin fields as resource attributes.
func buildResourceAttributes(seg *xraySegment) map[string]interface{} {
	attrs := make(map[string]interface{})

	for k, v := range flattenMap("aws", seg.AWS) {
		attrs[k] = v
	}
	if seg.Origin != "" {
		attrs["cloud.platform"] = seg.Origin
	}

	return attrs
}

// flattenMap flattens a nested map with a prefix for attribute keys.
func flattenMap(prefix string, m map[string]interface{}) map[string]interface{} {
	result := make(map[string]interface{})
	for k, v := range m {
		key := prefix + "." + k
		if nested, ok := v.(map[string]interface{}); ok {
			for nk, nv := range flattenMap(key, nested) {
				result[nk] = nv
			}
		} else {
			result[key] = v
		}
	}
	return result
}

// findSpanDetail locates a specific span by ID in a trace and returns its full
// detail, or nil when the trace holds no span with that ID.
func findSpanDetail(trace xraytypes.Trace, spanID string) *SpanDetail {
	traceID := ""
	if trace.Id != nil {
		traceID = fromXRayTraceID(*trace.Id)
	}

	for _, segment := range trace.Segments {
		if segment.Document == nil {
			continue
		}

		var seg xraySegment
		if err := json.Unmarshal([]byte(*segment.Document), &seg); err != nil {
			continue
		}

		if detail := findInSegment(&seg, "", traceID, spanID, newSegmentResource(&seg), false); detail != nil {
			return detail
		}
	}

	return nil
}

// findInSegment recursively searches for a span by ID in a segment tree.
// enclosing is the resource of the top-level segment document being searched.
// isSubsegment is false only for the top-level segment documents of a trace.
func findInSegment(seg *xraySegment, parentID string, traceID string, spanID string, enclosing segmentResource, isSubsegment bool) *SpanDetail {
	effectiveParentID := parentID
	if seg.ParentID != "" {
		effectiveParentID = seg.ParentID
	}

	if seg.ID == spanID {
		return segmentToSpanDetail(seg, effectiveParentID, enclosing, isSubsegment)
	}

	for i := range seg.Subsegments {
		if detail := findInSegment(&seg.Subsegments[i], seg.ID, traceID, spanID, enclosing, true); detail != nil {
			return detail
		}
	}

	return nil
}

// segmentToSpanDetail converts an X-Ray segment to a full SpanDetail with all attributes.
// enclosing is the resource of the top-level segment document the span is in.
func segmentToSpanDetail(seg *xraySegment, parentID string, enclosing segmentResource, isSubsegment bool) *SpanDetail {
	startNs := jsonNumberToNanos(seg.StartTime)
	endNs := jsonNumberToNanos(seg.EndTime)

	status := segmentStatus(seg)
	kind := segmentKind(seg, isSubsegment)
	detail := &SpanDetail{
		SpanID:             seg.ID,
		SpanName:           segmentSpanName(seg),
		SpanKind:           kind,
		StartTime:          time.Unix(0, startNs),
		EndTime:            time.Unix(0, endNs),
		DurationNs:         endNs - startNs,
		ParentSpanID:       parentID,
		Status:             status,
		StatusMessage:      statusMessage(seg, status),
		Attributes:         buildSpanAttributes(seg, kind),
		ResourceAttributes: spanResourceAttributes(seg, enclosing),
	}

	return detail
}

// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package openobserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// openObserveStreamNotFoundCode is the OpenObserve error code returned when
// a search target stream has not yet been created (lazy stream creation).
// Surfaced as HTTP 400 with body {"code":20002,"message":"Search stream not found: ..."}.
const openObserveStreamNotFoundCode = 20002

// ErrStreamNotFound is returned by executeSearchQuery when OpenObserve reports
// the search stream does not yet exist. Callers should treat this as an empty
// result set, not a retrieval failure.
var ErrStreamNotFound = errors.New("openobserve stream not found")

// isStreamNotFound parses an OpenObserve error envelope and returns true when
// code == openObserveStreamNotFoundCode.
func isStreamNotFound(body []byte) bool {
	if len(body) == 0 {
		return false
	}

	var envelope struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return false
	}
	return envelope.Code == openObserveStreamNotFoundCode
}

// Scope holds the filtering scope for trace queries.
type Scope struct {
	Namespace     string `json:"namespace"`
	ProjectID     string `json:"projectId"`
	ComponentID   string `json:"componentId"`
	EnvironmentID string `json:"environmentId"`
	ReleaseLineID string `json:"releaseLineId,omitempty"`
	// AllReleaseLines covers every line of the component instead of its main line.
	AllReleaseLines bool `json:"allReleaseLines,omitempty"`

	// stored is set by the client from the traces stream's schema.
	stored lineColumns
}

// TracesQueryParams holds parameters for trace queries.
type TracesQueryParams struct {
	StartTime time.Time `json:"startTime"`
	EndTime   time.Time `json:"endTime"`
	Limit     int       `json:"limit"`
	SortOrder string    `json:"sortOrder"`
	Scope     Scope     `json:"scope"`
	TraceID   string    `json:"-"`
	SpanID    string    `json:"-"`
}

// TraceEntry represents a trace in the traces list response
type TraceEntry struct {
	TraceID      string    `json:"traceId"`
	TraceName    string    `json:"traceName"`
	SpanCount    int       `json:"spanCount"`
	RootSpanID   string    `json:"rootSpanId"`
	RootSpanName string    `json:"rootSpanName"`
	RootSpanKind string    `json:"rootSpanKind"`
	StartTime    time.Time `json:"startTime"`
	EndTime      time.Time `json:"endTime"`
	DurationNs   int64     `json:"durationNs"`
	HasErrors    bool      `json:"hasErrors"`
}

// TracesResult represents the response when listing traces
type TracesResult struct {
	Traces []TraceEntry `json:"traces"`
	Total  int          `json:"total"`
	TookMs int          `json:"tookMs"`
}

// SpanEntry represents a span in the spans list response
type SpanEntry struct {
	SpanID        string    `json:"spanId"`
	SpanName      string    `json:"spanName"`
	SpanKind      string    `json:"spanKind"`
	StartTime     time.Time `json:"startTime"`
	EndTime       time.Time `json:"endTime"`
	DurationNs    int64     `json:"durationNs"`
	ParentSpanID  string    `json:"parentSpanId"`
	Status        string    `json:"status,omitempty"`
	StatusMessage string    `json:"statusMessage,omitempty"`
}

// SpansResult represents the response when listing spans for a trace
type SpansResult struct {
	Spans  []SpanEntry `json:"spans"`
	Total  int         `json:"total"`
	TookMs int         `json:"tookMs"`
}

// SpanDetail represents a single span with full attributes
type SpanDetail struct {
	SpanID             string                 `json:"spanId"`
	SpanName           string                 `json:"spanName"`
	SpanKind           string                 `json:"spanKind"`
	StartTime          time.Time              `json:"startTime"`
	EndTime            time.Time              `json:"endTime"`
	DurationNs         int64                  `json:"durationNs"`
	ParentSpanID       string                 `json:"parentSpanId"`
	Status             string                 `json:"status,omitempty"`
	StatusMessage      string                 `json:"statusMessage,omitempty"`
	Attributes         map[string]interface{} `json:"attributes"`
	ResourceAttributes map[string]interface{} `json:"resourceAttributes"`
}

// SpanDetailResult represents the response when fetching a single span
type SpanDetailResult struct {
	Span SpanDetail `json:"span"`
}

// OpenObserveResponse represents the raw response from OpenObserve search API
type OpenObserveResponse struct {
	Took  int                      `json:"took"`
	Hits  []map[string]interface{} `json:"hits"`
	Total int                      `json:"total"`
}

type Client struct {
	baseURL    string
	org        string
	stream     string
	user       string
	token      string
	httpClient *http.Client
	// rawHTTPClient serves raw queries, whose deadline comes from the request context.
	rawHTTPClient *http.Client
	logger        *slog.Logger
	lineColumns   lineColumnsCache
}

func NewClient(baseURL, org, stream, user, token string, logger *slog.Logger) *Client {
	return &Client{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		org:     org,
		stream:  stream,
		user:    user,
		token:   token,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		rawHTTPClient: &http.Client{},
		logger:        logger,
	}
}

// storedLineColumns reports which release line attribute columns the traces stream has stored.
// The answer is cached, and a failed lookup falls back to the last one.
func (c *Client) storedLineColumns(ctx context.Context) (lineColumns, error) {
	cached, ok, fresh := c.lineColumns.get(c.stream)
	if fresh {
		return cached, nil
	}
	stored, err := c.fetchLineColumns(ctx)
	if err != nil {
		if ok {
			c.logger.Warn("Using the last known release line columns", slog.String("stream", c.stream), slog.Any("error", err))
			return cached, nil
		}
		return lineColumns{}, err
	}
	c.lineColumns.put(c.stream, stored)
	return stored, nil
}

const (
	// lineColumnsRecheck is how long a stream that lacks an identity column goes before it is
	// asked again, so newly stored component or release line attributes are picked up quickly.
	lineColumnsRecheck = 30 * time.Second
	// lineColumnsRefresh is how long a stream with all identity columns goes before it is asked again.
	// OpenObserve keeps a stored column, so this only guards against a deleted stream.
	lineColumnsRefresh = 10 * time.Minute
)

// lineColumnsCache remembers the identity columns of each stream. The zero value is ready.
type lineColumnsCache struct {
	mu      sync.Mutex
	entries map[string]lineColumnsEntry
	now     func() time.Time
}

type lineColumnsEntry struct {
	stored    lineColumns
	checkedAt time.Time
}

// get returns the cached columns of a stream, whether there are any, and whether they are recent
// enough to use without asking OpenObserve.
func (l *lineColumnsCache) get(stream string) (lineColumns, bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[stream]
	if !ok {
		return lineColumns{}, false, false
	}
	maxAge := lineColumnsRecheck
	if e.stored.line && e.stored.lineComponent && e.stored.component && e.stored.legacyComponent {
		maxAge = lineColumnsRefresh
	}
	return e.stored, true, l.clock().Sub(e.checkedAt) < maxAge
}

func (l *lineColumnsCache) put(stream string, stored lineColumns) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[string]lineColumnsEntry)
	}
	l.entries[stream] = lineColumnsEntry{stored: stored, checkedAt: l.clock()}
}

func (l *lineColumnsCache) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// fetchLineColumns asks OpenObserve which release line attribute columns the traces stream has
// stored. OpenObserve adds a column only once a span carries the attribute.
func (c *Client) fetchLineColumns(ctx context.Context) (lineColumns, error) {
	endpoint := fmt.Sprintf("%s/api/%s/streams/%s/schema?type=traces",
		c.baseURL, url.PathEscape(c.org), url.PathEscape(c.stream))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return lineColumns{}, fmt.Errorf("failed to create request: %w", err)
	}
	req.SetBasicAuth(c.user, c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return lineColumns{}, fmt.Errorf("failed to fetch stream schema: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return lineColumns{}, fmt.Errorf("failed to read stream schema: %w", err)
	}

	if resp.StatusCode == http.StatusNotFound {
		return lineColumns{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		c.logger.Error("OpenObserve returned error for stream schema",
			slog.Int("statusCode", resp.StatusCode),
			slog.String("body", string(body)))
		return lineColumns{}, fmt.Errorf("openobserve returned status %d for stream schema", resp.StatusCode)
	}

	var parsed struct {
		Schema []struct {
			Name string `json:"name"`
		} `json:"schema"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return lineColumns{}, fmt.Errorf("failed to parse stream schema: %w", err)
	}

	var stored lineColumns
	for _, field := range parsed.Schema {
		switch field.Name {
		case componentUIDColumn:
			stored.component = true
		case legacyComponentUIDColumn:
			stored.legacyComponent = true
		case releaseLineUIDColumn:
			stored.line = true
		case releaseLineComponentUIDColumn:
			stored.lineComponent = true
		}
	}
	return stored, nil
}

// executeSearchQuery executes a search query against OpenObserve and returns the parsed response
func (c *Client) executeSearchQuery(ctx context.Context, queryJSON []byte) (*OpenObserveResponse, error) {
	url := fmt.Sprintf("%s/api/%s/_search?type=traces", c.baseURL, c.org)

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(queryJSON))
	if err != nil {
		c.logger.Error("Failed to create request", slog.Any("error", err))
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(c.user, c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logger.Error("Failed to execute search request against OpenObserve", slog.Any("error", err))
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		c.logger.Error("Failed to read response body returned by OpenObserve", slog.Any("error", err))
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		if isStreamNotFound(body) {
			return nil, ErrStreamNotFound
		}
		c.logger.Error("OpenObserve returned error",
			slog.Int("statusCode", resp.StatusCode),
			slog.String("body", string(body)))
		return nil, fmt.Errorf("openobserve returned status %d: response body omitted", resp.StatusCode)
	}

	var openObserveResp OpenObserveResponse
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&openObserveResp); err != nil {
		c.logger.Error("Failed to unmarshal response from OpenObserve", slog.Any("error", err))
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}

	return &openObserveResp, nil
}

// GetTraces queries OpenObserve for a list of traces using the search API.
// It fetches individual spans, groups them by trace_id, and identifies the root span
// (the span with no parent) per trace to populate rootSpanId, rootSpanName, and rootSpanKind.
func (c *Client) GetTraces(ctx context.Context, params TracesQueryParams) (*TracesResult, error) {
	if params.Scope.ComponentID != "" || params.Scope.ReleaseLineID != "" {
		stored, err := c.storedLineColumns(ctx)
		if err != nil {
			return nil, err
		}
		// No span carries a release line yet.
		if params.Scope.ReleaseLineID != "" && !stored.line {
			return &TracesResult{Traces: []TraceEntry{}, Total: 0, TookMs: 0}, nil
		}
		params.Scope.stored = stored
	}

	queryJSON, err := generateTracesListQuery(params, c.stream, c.logger)
	if err != nil {
		return nil, fmt.Errorf("failed to generate traces query: %w", err)
	}

	openObserveResp, err := c.executeSearchQuery(ctx, queryJSON)
	if errors.Is(err, ErrStreamNotFound) {
		return &TracesResult{Traces: []TraceEntry{}, Total: 0, TookMs: 0}, nil
	}
	if err != nil {
		return nil, err
	}

	// Group spans by trace_id and build trace entries
	type traceAgg struct {
		entry    TraceEntry
		minStart int64
		maxEnd   int64
	}
	traceMap := make(map[string]*traceAgg)
	traceOrder := make([]string, 0)

	for _, hit := range openObserveResp.Hits {
		traceID, _ := hit["trace_id"].(string)
		if traceID == "" {
			continue
		}

		agg, exists := traceMap[traceID]
		if !exists {
			agg = &traceAgg{}
			agg.entry.TraceID = traceID
			traceMap[traceID] = agg
			traceOrder = append(traceOrder, traceID)
		}

		agg.entry.SpanCount++

		var startTime, endTime int64
		if v, ok := hit["start_time"].(json.Number); ok {
			startTime, _ = v.Int64()
			if agg.minStart == 0 || startTime < agg.minStart {
				agg.minStart = startTime
			}
		}
		if v, ok := hit["end_time"].(json.Number); ok {
			endTime, _ = v.Int64()
			if endTime > agg.maxEnd {
				agg.maxEnd = endTime
			}
		}

		// Identify root span: the span with no parent
		parentSpanID, _ := hit["reference_parent_span_id"].(string)
		if parentSpanID == "" {
			if v, ok := hit["span_id"].(string); ok {
				agg.entry.RootSpanID = v
			}
			if v, ok := hit["operation_name"].(string); ok {
				agg.entry.RootSpanName = v
			}
			if v, ok := hit["span_kind"].(string); ok {
				agg.entry.RootSpanKind = v
			}
		}

		// Propagate error status: once any span errors, the trace has errors
		spanStatus := determineSpanStatus(hit)
		if spanStatus == "error" {
			agg.entry.HasErrors = true
		}
	}

	traces := make([]TraceEntry, 0, len(traceOrder))
	for _, traceID := range traceOrder {
		agg := traceMap[traceID]
		agg.entry.StartTime = time.Unix(0, agg.minStart)
		agg.entry.EndTime = time.Unix(0, agg.maxEnd)
		agg.entry.DurationNs = agg.maxEnd - agg.minStart
		agg.entry.TraceName = agg.entry.RootSpanName
		traces = append(traces, agg.entry)
	}

	// Execute a separate count query to get the true total number of matching traces
	countQueryJSON, err := generateTracesCountQuery(params, c.stream, c.logger)
	if err != nil {
		return nil, fmt.Errorf("failed to generate traces count query: %w", err)
	}
	countResp, err := c.executeSearchQuery(ctx, countQueryJSON)
	if errors.Is(err, ErrStreamNotFound) {
		return &TracesResult{
			Traces: traces,
			Total:  len(traces),
			TookMs: openObserveResp.Took,
		}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to execute traces count query: %w", err)
	}

	return &TracesResult{
		Traces: traces,
		Total:  extractTotalCount(countResp),
		TookMs: openObserveResp.Took,
	}, nil
}

// GetSpans queries OpenObserve for a list of spans belonging to the given traceId.
func (c *Client) GetSpans(ctx context.Context, params TracesQueryParams) (*SpansResult, error) {
	if params.Scope.ReleaseLineID != "" || params.Scope.ComponentID != "" {
		stored, err := c.storedLineColumns(ctx)
		if err != nil {
			return nil, err
		}
		// No span carries a release line yet.
		if params.Scope.ReleaseLineID != "" && !stored.line {
			return &SpansResult{Spans: []SpanEntry{}, Total: 0, TookMs: 0}, nil
		}
		params.Scope.stored = stored
	}

	queryJSON, err := generateSpansListQuery(params, c.stream, c.logger)
	if err != nil {
		return nil, fmt.Errorf("failed to generate spans query: %w", err)
	}

	openObserveResp, err := c.executeSearchQuery(ctx, queryJSON)
	if errors.Is(err, ErrStreamNotFound) {
		return &SpansResult{Spans: []SpanEntry{}, Total: 0, TookMs: 0}, nil
	}
	if err != nil {
		return nil, err
	}

	spans := make([]SpanEntry, 0, len(openObserveResp.Hits))
	for _, hit := range openObserveResp.Hits {
		entry := parseSpanEntry(hit)
		spans = append(spans, entry)
	}

	// Execute a separate count query to get the true total number of matching spans
	countQueryJSON, err := generateSpansCountQuery(params, c.stream, c.logger)
	if err != nil {
		return nil, fmt.Errorf("failed to generate spans count query: %w", err)
	}
	countResp, err := c.executeSearchQuery(ctx, countQueryJSON)
	if errors.Is(err, ErrStreamNotFound) {
		return &SpansResult{
			Spans:  spans,
			Total:  len(spans),
			TookMs: openObserveResp.Took,
		}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to execute spans count query: %w", err)
	}

	return &SpansResult{
		Spans:  spans,
		Total:  extractTotalCount(countResp),
		TookMs: openObserveResp.Took,
	}, nil
}

// GetSpanDetail queries OpenObserve for a single span identified by traceId and spanId.
func (c *Client) GetSpanDetail(ctx context.Context, params TracesQueryParams) (*SpanDetailResult, error) {
	queryJSON, err := generateSpanDetailQuery(params, c.stream, c.logger)
	if err != nil {
		return nil, fmt.Errorf("failed to generate span detail query: %w", err)
	}

	openObserveResp, err := c.executeSearchQuery(ctx, queryJSON)
	if errors.Is(err, ErrStreamNotFound) {
		return nil, fmt.Errorf("span not found: traceId=%s, spanId=%s", params.TraceID, params.SpanID)
	}
	if err != nil {
		return nil, err
	}

	if len(openObserveResp.Hits) == 0 {
		return nil, fmt.Errorf("span not found: traceId=%s, spanId=%s", params.TraceID, params.SpanID)
	}

	span := parseSpanDetail(openObserveResp.Hits[0])

	return &SpanDetailResult{
		Span: span,
	}, nil
}

// extractTotalCount extracts the total count from a count query response.
// The response is expected to have hits[0].total as the count value.
func extractTotalCount(resp *OpenObserveResponse) int {
	if len(resp.Hits) > 0 {
		if total, ok := resp.Hits[0]["total"]; ok {
			switch v := total.(type) {
			case json.Number:
				n, _ := v.Int64()
				return int(n)
			case float64:
				return int(v)
			}
		}
	}
	return 0
}

// parseSpanEntry converts a raw OpenObserve hit into a SpanEntry
func parseSpanEntry(hit map[string]interface{}) SpanEntry {
	entry := SpanEntry{}

	if v, ok := hit["span_id"].(string); ok {
		entry.SpanID = v
	}
	if v, ok := hit["operation_name"].(string); ok {
		entry.SpanName = v
	}
	if v, ok := hit["span_kind"].(string); ok {
		entry.SpanKind = v
	}
	if v, ok := hit["start_time"].(json.Number); ok {
		n, _ := v.Int64()
		entry.StartTime = time.Unix(0, n)
	}
	if v, ok := hit["end_time"].(json.Number); ok {
		n, _ := v.Int64()
		entry.EndTime = time.Unix(0, n)
	}
	if v, ok := hit["duration"].(json.Number); ok {
		entry.DurationNs, _ = v.Int64()
	}
	if v, ok := hit["reference_parent_span_id"].(string); ok {
		entry.ParentSpanID = v
	}
	entry.Status = determineSpanStatus(hit)
	entry.StatusMessage = determineSpanStatusMessage(hit)

	return entry
}

// determineSpanStatus derives a span's execution status from a raw OpenObserve hit.
// Returns one of "ok", "error", or "unset".
func determineSpanStatus(hit map[string]interface{}) string {
	if v, ok := hit["span_status"].(string); ok {
		switch strings.ToLower(v) {
		case "error":
			return "error"
		case "ok":
			return "ok"
		}
	}

	return "unset"
}

// determineSpanStatusMessage extracts the OpenTelemetry status description
// (status_message) from a raw OpenObserve hit, if present. Returns "" when absent.
func determineSpanStatusMessage(hit map[string]interface{}) string {
	if v, ok := hit["status_message"].(string); ok {
		return v
	}

	return ""
}

// internalFields contains field keys that are mapped to SpanDetail struct fields
// and should be excluded from the attributes list. Expand this slice to exclude
// additional fields in the future.
var internalFields = []string{
	"_timestamp",
	"span_id",
	"operation_name",
	"span_kind",
	"start_time",
	"end_time",
	"duration",
	"parent_span_id",
	"reference_parent_span_id",
	"trace_id",
	"span_status",
	"status_code",
	"status_message",
}

// parseSpanDetail converts a raw OpenObserve hit into a SpanDetail with attributes
func parseSpanDetail(hit map[string]interface{}) SpanDetail {
	detail := SpanDetail{}

	if v, ok := hit["span_id"].(string); ok {
		detail.SpanID = v
	}
	if v, ok := hit["operation_name"].(string); ok {
		detail.SpanName = v
	}
	if v, ok := hit["span_kind"].(string); ok {
		detail.SpanKind = v
	}
	if v, ok := hit["start_time"].(json.Number); ok {
		n, _ := v.Int64()
		detail.StartTime = time.Unix(0, n)
	}
	if v, ok := hit["end_time"].(json.Number); ok {
		n, _ := v.Int64()
		detail.EndTime = time.Unix(0, n)
	}
	if v, ok := hit["duration"].(json.Number); ok {
		detail.DurationNs, _ = v.Int64()
	}
	if v, ok := hit["reference_parent_span_id"].(string); ok {
		detail.ParentSpanID = v
	}
	detail.Status = determineSpanStatus(hit)
	detail.StatusMessage = determineSpanStatusMessage(hit)

	excludeFields := make(map[string]bool, len(internalFields))
	for _, f := range internalFields {
		excludeFields[f] = true
	}

	attributes := make(map[string]interface{})
	resourceAttributes := make(map[string]interface{})
	for key, value := range hit {
		if excludeFields[key] {
			continue
		}
		if strings.HasPrefix(key, "service") || strings.HasPrefix(key, "resource") {
			resourceAttributes[key] = value
		} else {
			attributes[key] = value
		}
	}
	detail.Attributes = attributes
	detail.ResourceAttributes = resourceAttributes

	return detail
}

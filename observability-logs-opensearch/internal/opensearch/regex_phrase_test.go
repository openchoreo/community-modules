// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package opensearch

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
	"unicode"

	opensearchgo "github.com/opensearch-project/opensearch-go/v4"
)

func TestTranslateRegexPhrase(t *testing.T) {
	for pattern, want := range map[string]string{
		"timeout":       ".*timeout.*",
		"^ERROR":        "ERROR.*",
		"refused$":      ".*refused",
		"^$":            "",
		"error|warn":    ".*(error|warn).*",
		"a.b":           ".*a[^\\\n]b.*",
		`\d{3}`:         ".*[0-9]{3}.*",
		"[^a-z]":        ".*[^a-z].*",
		"x{2,}":         ".*x{2,}.*",
		"(ab){1,3}":     ".*(ab){1,3}.*",
		"(?:ab)+":       ".*(ab)+.*",
		"a&b~c@d<e>#":   `.*a\&b\~c\@d\<e\>\#.*`,
		`"quoted" 1\.5`: `.*\"quoted\"\ 1\.5.*`,
		"(?i)ok":        ".*[Oo][Kk\\\u212a].*",
		"café":          ".*caf\\é.*",
		`[\s\S]`:        ".*..*",
		`a[\s\S]b`:      ".*a.b.*",
		"(?i)exit 1":    `.*[Ee][Xx][Ii][Tt]\ 1.*`,
	} {
		t.Run(pattern, func(t *testing.T) {
			got, err := translateRegexPhrase(pattern)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != want {
				t.Errorf("translateRegexPhrase(%q) = %q, want %q", pattern, got, want)
			}
		})
	}
}

func TestTranslateRegexPhraseRejects(t *testing.T) {
	for _, pattern := range []string{
		"(", `\bword`, "a^b", "^a|b", `[^\x00-\x{10FFFF}]`, `(\bx)`, `(?:\bx)*`, `(?:\bx){2}`,
	} {
		t.Run(pattern, func(t *testing.T) {
			if _, err := translateRegexPhrase(pattern); !errors.Is(err, ErrInvalidRegexPhrase) {
				t.Errorf("translateRegexPhrase(%q) error = %v, want ErrInvalidRegexPhrase", pattern, err)
			}
		})
	}
}

func TestWriteLuceneRejectsNoMatch(t *testing.T) {
	var b strings.Builder
	if err := writeLucene(&b, &syntax.Regexp{Op: syntax.OpNoMatch}); !errors.Is(err, ErrInvalidRegexPhrase) {
		t.Errorf("writeLucene(OpNoMatch) error = %v, want ErrInvalidRegexPhrase", err)
	}
}

func TestExactRegexPhrase(t *testing.T) {
	for pattern, want := range map[string]string{
		"^FATAL out of memory$": "FATAL out of memory",
		`^C:\\temp "x"$`:        `C:\temp "x"`,
		"^memor[y]$":            "memory",
		"^(abc)$":               "abc",
		"^$":                    "",
	} {
		if got, ok := exactRegexPhrase(pattern); !ok || got != want {
			t.Errorf("exactRegexPhrase(%q) = %q, %v; want %q, true", pattern, got, ok, want)
		}
	}
	for _, pattern := range []string{"abc", "^abc", "abc$", "(?i)^abc$", "^a.?$", "^a|b$", "^a+$", "("} {
		if got, ok := exactRegexPhrase(pattern); ok {
			t.Errorf("exactRegexPhrase(%q) = %q, true; want false", pattern, got)
		}
	}
}

// luceneAsGo compiles the Lucene subset that translateRegexPhrase writes as a Go regexp with
// Lucene's semantics: it must match the whole value, and . matches any character. Lucene reads
// \ before any character as that character, while Go accepts \ only before punctuation.
func luceneAsGo(t *testing.T, lucene string) *regexp.Regexp {
	t.Helper()
	var b strings.Builder
	runes := []rune(lucene)
	for i := 0; i < len(runes); i++ {
		if runes[i] == '\\' && i+1 < len(runes) {
			i++
			if runes[i] < unicode.MaxASCII && (unicode.IsPunct(runes[i]) || unicode.IsSymbol(runes[i])) {
				b.WriteRune('\\')
				b.WriteRune(runes[i])
			} else {
				b.WriteString(regexp.QuoteMeta(string(runes[i])))
			}
			continue
		}
		b.WriteRune(runes[i])
	}
	re, err := regexp.Compile(`(?s)^(?:` + b.String() + `)$`)
	if err != nil {
		t.Fatalf("translation %q isn't a valid regexp: %v", lucene, err)
	}
	return re
}

// TestTranslateRegexPhraseMatchesLikeRE2 checks that each translation keeps exactly the lines
// that the RE2 pattern finds a match in.
func TestTranslateRegexPhraseMatchesLikeRE2(t *testing.T) {
	patterns := []string{
		"timeout", "(?i)error|warn", "^ERROR", "refused$", "^$", "a.c", "[^a-z]+", `\d{3}-\d{4}`,
		"(a|b){2,3}c", "x{2,}", "colou?r", `\.\*`, "a&b~c@d<e>#", `"quoted"`, "[]a]", `[\]\-]`,
		"(?i)[a-c]x", "a*?b", `\(\)`, "(?:GET|POST) /api/v[0-9]+", `^(INFO|WARN)\s`, `\S+@\S+`,
		`C:\\`, "a|", `\pL+\d`, "(?i)k",
	}
	lines := []string{
		"connection timeout after 30s", "ERROR: boom", "warn: low disk", "Error mixed case", "x\nERROR",
		"ECONNREFUSED: connection refused", "connection refused\n", "", "a\nc", "abc", "call 555-1234 now",
		"aac", "bbc", "abbc", "xxx", "x", "color colour", "literal .* here", "a&b~c@d<e>#", `say "quoted"`,
		"]", "-", "Bx", "aab", "b", "()", "GET /api/v2", "PUT /api/v2", "INFO started", "WARN\tdisk",
		"user@example.com", `C:\path`, "\u212a", "K", "étape 3",
	}
	for _, pattern := range patterns {
		t.Run(pattern, func(t *testing.T) {
			lucene, err := translateRegexPhrase(pattern)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			translated := luceneAsGo(t, lucene)
			original := regexp.MustCompile(pattern)
			for _, line := range lines {
				if want, got := original.MatchString(line), translated.MatchString(line); got != want {
					t.Errorf("line %q: RE2 match = %v, translation %q match = %v", line, want, lucene, got)
				}
			}
		})
	}
}

func TestBuildQueriesWithRegexPhrase(t *testing.T) {
	qb := NewQueryBuilder("container-logs-")
	wantClause := `{"regexp":{"log":{"flags":"NONE","value":".*time(d)?out.*"}}}`

	component, err := qb.BuildComponentLogsQueryV1(ComponentLogsQueryParamsV1{
		StartTime: "2026-12-07T10:00:00Z", EndTime: "2026-12-07T11:00:00Z", NamespaceName: "acme",
		SearchPhrase: "db", RegexPhrase: "time(d)?out", LogLevels: []string{"ERROR"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resource, err := qb.BuildResourceLogsQuery(ResourceLogsQueryParams{
		StartTime: "2026-12-07T10:00:00Z", EndTime: "2026-12-07T11:00:00Z", NamespaceName: "acme",
		ProjectID: "p", ResourceID: "r", EnvironmentID: "e", RegexPhrase: "time(d)?out",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	workflow, err := qb.BuildWorkflowRunLogsQuery(WorkflowRunQueryParams{
		QueryParams:   QueryParams{StartTime: "2026-12-07T10:00:00Z", EndTime: "2026-12-07T11:00:00Z", RegexPhrase: "time(d)?out"},
		WorkflowRunID: "build-1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for name, query := range map[string]map[string]interface{}{"component": component, "resource": resource, "workflow": workflow} {
		body, _ := json.Marshal(query)
		if !strings.Contains(string(body), wantClause) {
			t.Errorf("%s query has no regexp clause %s: %s", name, wantClause, body)
		}
	}
	componentBody, _ := json.Marshal(component)
	if !strings.Contains(string(componentBody), `"wildcard":{"log":"*db*"}`) {
		t.Errorf("component query dropped the search phrase: %s", componentBody)
	}

	withoutRegex, err := qb.BuildComponentLogsQueryV1(ComponentLogsQueryParamsV1{
		StartTime: "2026-12-07T10:00:00Z", EndTime: "2026-12-07T11:00:00Z", NamespaceName: "acme",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if body, _ := json.Marshal(withoutRegex); strings.Contains(string(body), "regexp") {
		t.Errorf("query without a regexPhrase has a regexp clause: %s", body)
	}

	_, componentErr := qb.BuildComponentLogsQueryV1(ComponentLogsQueryParamsV1{
		StartTime: "2026-12-07T10:00:00Z", EndTime: "2026-12-07T11:00:00Z", NamespaceName: "acme", RegexPhrase: "(",
	})
	_, resourceErr := qb.BuildResourceLogsQuery(ResourceLogsQueryParams{
		StartTime: "2026-12-07T10:00:00Z", EndTime: "2026-12-07T11:00:00Z", NamespaceName: "acme",
		ProjectID: "p", ResourceID: "r", EnvironmentID: "e", RegexPhrase: "(",
	})
	_, workflowErr := qb.BuildWorkflowRunLogsQuery(WorkflowRunQueryParams{
		QueryParams:   QueryParams{StartTime: "2026-12-07T10:00:00Z", EndTime: "2026-12-07T11:00:00Z", RegexPhrase: "("},
		WorkflowRunID: "build-1",
	})
	for name, err := range map[string]error{"component": componentErr, "resource": resourceErr, "workflow": workflowErr} {
		if !errors.Is(err, ErrInvalidRegexPhrase) {
			t.Errorf("%s query: expected ErrInvalidRegexPhrase, got %v", name, err)
		}
	}

	exact, err := qb.BuildComponentLogsQueryV1(ComponentLogsQueryParamsV1{
		StartTime: "2026-12-07T10:00:00Z", EndTime: "2026-12-07T11:00:00Z", NamespaceName: "acme",
		RegexPhrase: "^FATAL out of memory$",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if body, _ := json.Marshal(exact); !strings.Contains(string(body), `{"term":{"log":"FATAL out of memory"}}`) ||
		strings.Contains(string(body), "regexp") {
		t.Errorf("an exact-line pattern should be a term query: %s", body)
	}
}

// searchPhaseError builds a 400 the way OpenSearch reports a query it can't create: a generic
// query_shard_exception root cause, and the specific error nested under caused_by.
func searchPhaseError(causeType, reason string) error {
	return &opensearchgo.StructError{
		Status: 400,
		Err: opensearchgo.Err{
			Type:      "search_phase_execution_exception",
			Reason:    "all shards failed",
			RootCause: []opensearchgo.RootCause{{Type: "query_shard_exception", Reason: "failed to create query: " + reason}},
			CausedBy: &opensearchgo.CausedBy{
				Type:     "query_shard_exception",
				Reason:   "failed to create query: " + reason,
				CausedBy: &opensearchgo.CausedBy{Type: causeType, Reason: reason},
			},
		},
	}
}

func TestRegexPhraseSearchError(t *testing.T) {
	const tooComplexReason = "Determinizing automaton with 24 states and 27 transitions would require more than 10000 effort."
	const tooLongReason = "The length of regex [1204] used in the Regexp Query request has exceeded the allowed maximum of [1000]. " +
		"This maximum can be set by changing the [index.max_regex_length] index level setting."
	// The client returns OpenSearch errors as *StructError.
	wrapped := fmt.Errorf("search request failed: %w", searchPhaseError("too_complex_to_determinize_exception", tooComplexReason))

	if msg, ok := RegexPhraseSearchError(wrapped, "(a|b)*c"); !ok || msg != "OpenSearch can't run regexPhrase: "+tooComplexReason {
		t.Errorf("got %q, %v", msg, ok)
	}
	if msg, ok := RegexPhraseSearchError(searchPhaseError("illegal_argument_exception", tooLongReason), "x"); !ok ||
		msg != "OpenSearch can't run regexPhrase: "+tooLongReason {
		t.Errorf("a pattern over index.max_regex_length: got %q, %v", msg, ok)
	}
	var resultWindow error = &opensearchgo.StructError{
		Status: 400,
		Err: opensearchgo.Err{
			Type:      "search_phase_execution_exception",
			Reason:    "all shards failed",
			RootCause: []opensearchgo.RootCause{{Type: "illegal_argument_exception", Reason: "Result window is too large"}},
			CausedBy:  &opensearchgo.CausedBy{Type: "illegal_argument_exception", Reason: "Result window is too large"},
		},
	}
	if _, ok := RegexPhraseSearchError(resultWindow, "^ok$"); ok {
		t.Error("a bad request unrelated to the pattern isn't a regexPhrase failure")
	}
	if _, ok := RegexPhraseSearchError(wrapped, ""); ok {
		t.Error("a query without a regexPhrase isn't a regexPhrase failure")
	}
	if _, ok := RegexPhraseSearchError(&opensearchgo.StructError{Status: 500}, "x"); ok {
		t.Error("a server error isn't a regexPhrase failure")
	}
	if _, ok := RegexPhraseSearchError(errors.New("connection refused"), "x"); ok {
		t.Error("a transport error isn't a regexPhrase failure")
	}
}

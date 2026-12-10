// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package opensearch

import (
	"errors"
	"fmt"
	"net/http"
	"regexp/syntax"
	"strconv"
	"strings"
	"unicode"

	opensearchgo "github.com/opensearch-project/opensearch-go/v4"
)

// ErrInvalidRegexPhrase reports a regexPhrase that isn't valid RE2 or has no Lucene equivalent.
var ErrInvalidRegexPhrase = errors.New("invalid regexPhrase")

// addRegexPhraseFilter adds a filter that keeps the log lines containing a match for an RE2
// regexPhrase.
func addRegexPhraseFilter(mustConditions []map[string]interface{}, regexPhrase string) ([]map[string]interface{}, error) {
	if regexPhrase == "" {
		return mustConditions, nil
	}
	lucene, err := translateRegexPhrase(regexPhrase)
	if err != nil {
		return nil, err
	}
	if line, ok := exactRegexPhrase(regexPhrase); ok {
		// OpenSearch runs a regexp that matches a single string as a term query on the regexp's
		// own text, escapes included, so such a pattern is sent as that term instead.
		return append(mustConditions, map[string]interface{}{
			"term": map[string]interface{}{"log": line},
		}), nil
	}
	return append(mustConditions, map[string]interface{}{
		"regexp": map[string]interface{}{
			"log": map[string]interface{}{
				"value": lucene,
				// Lucene's optional operators (& ~ # @ < >) stay literal characters.
				"flags": "NONE",
			},
		},
	}), nil
}

// exactRegexPhrase returns the one log line that a regexPhrase can match, as ^literal$ does.
// It returns false for any pattern that can match more than one line.
func exactRegexPhrase(pattern string) (string, bool) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil || re.Op != syntax.OpConcat || len(re.Sub) < 2 ||
		re.Sub[0].Op != syntax.OpBeginText || re.Sub[len(re.Sub)-1].Op != syntax.OpEndText {
		return "", false
	}
	inner := &syntax.Regexp{Op: syntax.OpConcat, Sub: re.Sub[1 : len(re.Sub)-1]}
	prog, err := syntax.Compile(inner.Simplify())
	if err != nil {
		return "", false
	}
	return prog.Prefix()
}

// translateRegexPhrase converts an RE2 regexPhrase into a Lucene regular expression. Lucene
// matches the whole field value, so the result is wrapped in .* unless the pattern starts with
// ^ or ends with $. (?i) is expanded into character classes.
func translateRegexPhrase(pattern string) (string, error) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidRegexPhrase, err)
	}

	parts := []*syntax.Regexp{re}
	if re.Op == syntax.OpConcat {
		parts = re.Sub
	}
	anchoredStart := len(parts) > 0 && parts[0].Op == syntax.OpBeginText
	if anchoredStart {
		parts = parts[1:]
	}
	anchoredEnd := len(parts) > 0 && parts[len(parts)-1].Op == syntax.OpEndText
	if anchoredEnd {
		parts = parts[:len(parts)-1]
	}

	var b strings.Builder
	if !anchoredStart {
		b.WriteString(".*")
	}
	for _, part := range parts {
		if err := writeLucene(&b, part); err != nil {
			return "", err
		}
	}
	if !anchoredEnd {
		b.WriteString(".*")
	}
	return b.String(), nil
}

func writeLucene(b *strings.Builder, re *syntax.Regexp) error {
	switch re.Op {
	case syntax.OpEmptyMatch:
		b.WriteString("()")
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			if re.Flags&syntax.FoldCase != 0 {
				writeLuceneFoldedRune(b, r)
			} else {
				writeLuceneRune(b, r)
			}
		}
	case syntax.OpCharClass:
		return writeLuceneClass(b, re.Rune)
	case syntax.OpAnyCharNotNL:
		b.WriteString("[^")
		writeLuceneRune(b, '\n')
		b.WriteString("]")
	case syntax.OpAnyChar:
		b.WriteString(".")
	case syntax.OpCapture:
		b.WriteString("(")
		if err := writeLucene(b, re.Sub[0]); err != nil {
			return err
		}
		b.WriteString(")")
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest:
		if err := writeLuceneAtom(b, re.Sub[0]); err != nil {
			return err
		}
		b.WriteString(map[syntax.Op]string{syntax.OpStar: "*", syntax.OpPlus: "+", syntax.OpQuest: "?"}[re.Op])
	case syntax.OpRepeat:
		if err := writeLuceneAtom(b, re.Sub[0]); err != nil {
			return err
		}
		b.WriteString("{" + strconv.Itoa(re.Min))
		if re.Max != re.Min {
			b.WriteString(",")
			if re.Max >= 0 {
				b.WriteString(strconv.Itoa(re.Max))
			}
		}
		b.WriteString("}")
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			if err := writeLucene(b, sub); err != nil {
				return err
			}
		}
	case syntax.OpAlternate:
		b.WriteString("(")
		for i, sub := range re.Sub {
			if i > 0 {
				b.WriteString("|")
			}
			if err := writeLucene(b, sub); err != nil {
				return err
			}
		}
		b.WriteString(")")
	case syntax.OpBeginText, syntax.OpEndText, syntax.OpBeginLine, syntax.OpEndLine:
		return fmt.Errorf("%w: OpenSearch supports ^ and $ only at the start and end of the pattern", ErrInvalidRegexPhrase)
	case syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return fmt.Errorf("%w: OpenSearch doesn't support \\b or \\B", ErrInvalidRegexPhrase)
	default:
		return fmt.Errorf("%w: the pattern can never match", ErrInvalidRegexPhrase)
	}
	return nil
}

// writeLuceneAtom writes a quantified expression, grouping it unless it is already one unit.
func writeLuceneAtom(b *strings.Builder, re *syntax.Regexp) error {
	switch {
	case re.Op == syntax.OpCharClass, re.Op == syntax.OpAnyChar, re.Op == syntax.OpAnyCharNotNL,
		re.Op == syntax.OpCapture, re.Op == syntax.OpAlternate,
		re.Op == syntax.OpLiteral && len(re.Rune) == 1:
		return writeLucene(b, re)
	}
	b.WriteString("(")
	if err := writeLucene(b, re); err != nil {
		return err
	}
	b.WriteString(")")
	return nil
}

// writeLuceneRune writes a literal character. Lucene reads \ followed by any character as that
// character, except for a few letters such as \d, so only ASCII letters and digits go unescaped.
func writeLuceneRune(b *strings.Builder, r rune) {
	if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
		b.WriteRune(r)
		return
	}
	b.WriteByte('\\')
	b.WriteRune(r)
}

// writeLuceneFoldedRune writes a case-insensitive character as a class of its case variants.
func writeLuceneFoldedRune(b *strings.Builder, r rune) {
	variants := []rune{r}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		variants = append(variants, f)
	}
	if len(variants) == 1 {
		writeLuceneRune(b, r)
		return
	}
	b.WriteString("[")
	for _, v := range variants {
		writeLuceneRune(b, v)
	}
	b.WriteString("]")
}

// writeLuceneClass writes a character class given as sorted lo-hi pairs. A class that covers
// both the first and the last code point, as a negated class does, is written negated.
func writeLuceneClass(b *strings.Builder, ranges []rune) error {
	if len(ranges) == 0 {
		return fmt.Errorf("%w: the pattern can never match", ErrInvalidRegexPhrase)
	}
	negated := ranges[0] == 0 && ranges[len(ranges)-1] == unicode.MaxRune
	if negated {
		var gaps []rune
		for i := 1; i+1 < len(ranges); i += 2 {
			gaps = append(gaps, ranges[i]+1, ranges[i+1]-1)
		}
		if len(gaps) == 0 {
			b.WriteString(".")
			return nil
		}
		ranges = gaps
		b.WriteString("[^")
	} else {
		b.WriteString("[")
	}
	for i := 0; i+1 < len(ranges); i += 2 {
		writeLuceneRune(b, ranges[i])
		if ranges[i+1] != ranges[i] {
			b.WriteString("-")
			writeLuceneRune(b, ranges[i+1])
		}
	}
	b.WriteString("]")
	return nil
}

// RegexPhraseSearchError returns the message for a search that OpenSearch rejected because of
// its regexPhrase: a pattern too complex to determinize, or longer than index.max_regex_length
// once translated. It returns false for any other error, including other bad requests.
func RegexPhraseSearchError(err error, regexPhrase string) (string, bool) {
	var osErr *opensearchgo.StructError
	if regexPhrase == "" || !errors.As(err, &osErr) || osErr.Status != http.StatusBadRequest {
		return "", false
	}
	// The shared root cause is a generic query_shard_exception; the nested causes name the problem.
	reason := ""
	for cause := osErr.Err.CausedBy; cause != nil; cause = cause.CausedBy {
		if cause.Type == "too_complex_to_determinize_exception" ||
			strings.Contains(cause.Reason, "[index.max_regex_length]") {
			reason = cause.Reason
		}
	}
	if reason == "" {
		return "", false
	}
	return "OpenSearch can't run regexPhrase: " + reason, true
}

// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"sort"
	"strconv"
	"strings"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
)

// conditions collects WHERE clauses. Values are sent as ClickHouse query parameters and never become
// part of the SQL text.
type conditions struct {
	clauses []string
	args    []any
}

// param binds a value and returns its placeholder.
func (c *conditions) param(clickhouseType string, value any) string {
	name := "p" + strconv.Itoa(len(c.args))
	c.args = append(c.args, ch.Named(name, value))
	return "{" + name + ":" + clickhouseType + "}"
}

func (c *conditions) add(clause string) { c.clauses = append(c.clauses, clause) }

// equal matches a column on one value. An empty value is not a filter.
func (c *conditions) equal(column, value string) {
	if value != "" {
		c.add(column + " = " + c.param("String", value))
	}
}

// in matches a column on any of the values. No values is not a filter.
func (c *conditions) in(column string, values []string) {
	if len(values) > 0 {
		c.add(column + " IN " + c.param("Array(String)", values))
	}
}

// within bounds the records to [start, end).
func (c *conditions) within(start, end time.Time) {
	for _, bound := range []struct {
		op string
		t  time.Time
	}{{">=", start}, {"<", end}} {
		name := "p" + strconv.Itoa(len(c.args))
		c.args = append(c.args, ch.DateNamed(name, bound.t, ch.NanoSeconds))
		c.add("Timestamp " + bound.op + " {" + name + ":DateTime64(9)}")
	}
}

// contains matches records whose message contains the text exactly as given. LIKE is used rather
// than position() because only LIKE can use the ngram index on Body.
func (c *conditions) contains(text string) {
	if text != "" {
		c.add("Body LIKE " + c.param("String", "%"+escapeLike(text)+"%"))
	}
}

// labels matches records whose pod carries every label. Keys are sorted to keep the SQL stable.
func (c *conditions) labels(labels map[string]string) {
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		// A missing key reads as an empty string, so an empty value needs the key checked too.
		attribute := c.param("String", AttrPodLabelPrefix+key)
		c.add("mapContains(ResourceAttributes, " + attribute + ")")
		c.add("ResourceAttributes[" + attribute + "] = " + c.param("String", labels[key]))
	}
}

// releaseLines matches a component's records. A component UID alone covers its main line. The pods
// of a release line carry the component UID under another label, so covering every line matches
// either. A release line UID matches on its own and takes precedence.
func (c *conditions) releaseLines(componentUID, releaseLineUID string, allLines bool) {
	switch {
	case releaseLineUID != "":
		c.equal("ReleaseLineUid", releaseLineUID)
	case componentUID == "":
	case allLines:
		uid := c.param("String", componentUID)
		c.add("(ComponentUid = " + uid + " OR ReleaseLineComponentUid = " + uid + ")")
	default:
		c.equal("ComponentUid", componentUID)
		c.add("ReleaseLineUid = ''")
	}
}

func (c *conditions) where() string {
	if len(c.clauses) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(c.clauses, " AND ")
}

// escapeLike makes LIKE match its own wildcards literally.
func escapeLike(text string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(text)
}

// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"strings"
	"testing"
)

func TestConditionsNeverPutValuesInTheSQL(t *testing.T) {
	const hostile = "x' OR 1=1 --"
	var conds conditions
	conds.equal("Namespace", hostile)
	conds.in("PodName", []string{hostile})
	conds.labels(map[string]string{hostile: hostile})
	conds.releaseLines(hostile, "", true)
	conds.contains(hostile)

	if where := conds.where(); strings.Contains(where, "OR 1=1") {
		t.Errorf("value reached the SQL text: %s", where)
	}
}

func TestConditionsEmptyValuesAreNotFilters(t *testing.T) {
	var conds conditions
	conds.equal("Namespace", "")
	conds.in("PodName", nil)
	conds.labels(nil)
	conds.releaseLines("", "", true)
	conds.contains("")
	if where := conds.where(); where != "" {
		t.Errorf("where = %q, want none", where)
	}
}

func TestReleaseLines(t *testing.T) {
	tests := []struct {
		name            string
		component, line string
		all             bool
		want            string
	}{
		{"main line only", "c", "", false, " WHERE ComponentUid = {p0:String} AND ReleaseLineUid = ''"},
		{"every line", "c", "", true, " WHERE (ComponentUid = {p0:String} OR ReleaseLineComponentUid = {p0:String})"},
		{"one line", "c", "l", false, " WHERE ReleaseLineUid = {p0:String}"},
		{"one line wins over every line", "c", "l", true, " WHERE ReleaseLineUid = {p0:String}"},
		{"every line without a component", "", "", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var conds conditions
			conds.releaseLines(tt.component, tt.line, tt.all)
			if got := conds.where(); got != tt.want {
				t.Errorf("where = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestClampLimit(t *testing.T) {
	for limit, want := range map[int]int{-1: 100, 0: 100, 1: 1, 1000: 1000, 5000: 1000} {
		if got := clampLimit(limit); got != want {
			t.Errorf("clampLimit(%d) = %d, want %d", limit, got, want)
		}
	}
}

func TestNewClientErrorHidesTheEndpoint(t *testing.T) {
	_, err := NewClient(Options{Endpoint: "https://user:hunter2@host:notaport"}, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error reveals the password: %v", err)
	}
}

func TestContainerImage(t *testing.T) {
	for _, tt := range []struct{ name, tags, want string }{
		{"nginx", `["1.29","latest"]`, "nginx:1.29"},
		{"nginx", "", "nginx"},
		{"nginx", "[]", "nginx"},
		{"", `["1.29"]`, ""},
	} {
		r := LogRecord{Attributes: map[string]string{attrContainerImage: tt.name, attrContainerImageTags: tt.tags}}
		if got := r.ContainerImage(); got != tt.want {
			t.Errorf("image %q with tags %s = %q, want %q", tt.name, tt.tags, got, tt.want)
		}
	}
}

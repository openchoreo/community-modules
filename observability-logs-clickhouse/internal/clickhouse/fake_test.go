// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

var errFake = errors.New("clickhouse is down")

// fakeConn records the statements it is sent and answers queries with canned results, in order.
// Whether ClickHouse accepts the statements is for the integration tests.
type fakeConn struct {
	driver.Conn
	results  []fakeResult
	execErrs map[string]error // by a part of the statement
	pingErrs []error
	batch    fakeBatch
	batchErr error

	statements []string
}

// fakeResult is the answer to one query. A value that is an error fails the Scan that reads it.
type fakeResult struct {
	rows [][]any
	err  error // returned by Query
	end  error // returned by Rows.Err
}

func newFakeClient(results ...fakeResult) (*Client, *fakeConn) {
	conn := &fakeConn{results: results}
	return &Client{
		conn: conn, database: "openchoreo", logsTable: "otel_logs", alertRulesTable: "log_alert_rules",
		logger: slog.New(slog.DiscardHandler),
	}, conn
}

// record stores a statement with its parameters filled in, so that tests read like the query.
func (f *fakeConn) record(sql string, args []any) {
	for _, arg := range args {
		var name string
		var value any
		switch a := arg.(type) {
		case driver.NamedValue:
			name, value = a.Name, a.Value
		case driver.NamedDateValue:
			name, value = a.Name, a.Value.UTC().Format(time.RFC3339Nano)
		default:
			panic(fmt.Sprintf("unexpected argument %T", arg))
		}
		for {
			start := strings.Index(sql, "{"+name+":")
			if start < 0 {
				break
			}
			end := start + strings.Index(sql[start:], "}")
			sql = sql[:start] + fmt.Sprintf("<%v>", value) + sql[end+1:]
		}
	}
	f.statements = append(f.statements, sql)
}

func (f *fakeConn) next() *fakeRows {
	if len(f.results) == 0 {
		return &fakeRows{}
	}
	result := f.results[0]
	f.results = f.results[1:]
	return &fakeRows{fakeResult: result}
}

func (f *fakeConn) Query(_ context.Context, sql string, args ...any) (driver.Rows, error) {
	f.record(sql, args)
	rows := f.next()
	if rows.err != nil {
		return nil, rows.err
	}
	return rows, nil
}

func (f *fakeConn) QueryRow(_ context.Context, sql string, args ...any) driver.Row {
	f.record(sql, args)
	rows := f.next()
	rows.Next()
	return fakeRow{rows: rows}
}

func (f *fakeConn) Exec(_ context.Context, sql string, args ...any) error {
	f.record(sql, args)
	for part, err := range f.execErrs {
		if strings.Contains(sql, part) {
			return err
		}
	}
	return nil
}

func (f *fakeConn) PrepareBatch(_ context.Context, sql string, _ ...driver.PrepareBatchOption) (driver.Batch, error) {
	f.record(sql, nil)
	return &f.batch, f.batchErr
}

func (f *fakeConn) Ping(context.Context) error {
	if len(f.pingErrs) == 0 {
		return nil
	}
	err := f.pingErrs[0]
	f.pingErrs = f.pingErrs[1:]
	return err
}

type fakeRows struct {
	driver.Rows
	fakeResult
	read int
}

func (r *fakeRows) Next() bool   { r.read++; return r.read <= len(r.rows) }
func (r *fakeRows) Err() error   { return r.end }
func (r *fakeRows) Close() error { return nil }
func (r *fakeRows) Scan(dest ...any) error {
	values := r.rows[r.read-1]
	for i, value := range values {
		if err, ok := value.(error); ok {
			return err
		}
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	if len(values) != len(dest) {
		return fmt.Errorf("the query reads %d columns, the result has %d", len(dest), len(values))
	}
	return nil
}

type fakeRow struct {
	driver.Row
	rows *fakeRows
}

func (r fakeRow) Scan(dest ...any) error {
	if r.rows.err != nil {
		return r.rows.err
	}
	return r.rows.Scan(dest...)
}

type fakeBatch struct {
	driver.Batch
	appendErr, sendErr error

	row           []any
	sent, aborted bool
}

func (b *fakeBatch) Append(values ...any) error { b.row = values; return b.appendErr }
func (b *fakeBatch) Send() error                { b.sent = true; return b.sendErr }
func (b *fakeBatch) Abort() error               { b.aborted = true; return nil }

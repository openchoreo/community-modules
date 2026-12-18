// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package alerting

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"
)

var now = time.Date(2026, 1, 15, 10, 7, 30, 0, time.UTC)

type window struct{ start, end time.Time }

type fakeStore struct {
	rules   []Rule
	listErr error
	count   uint64
	err     error
	windows []window
}

func (f *fakeStore) ListEnabledAlertRules(context.Context) ([]Rule, error) {
	return f.rules, f.listErr
}

func (f *fakeStore) CountAlertMatches(_ context.Context, _ Rule, start, end time.Time) (uint64, error) {
	f.windows = append(f.windows, window{start, end})
	return f.count, f.err
}

type fakeNotifier struct {
	err  error
	sent []time.Time
}

func (f *fakeNotifier) ForwardAlert(_ context.Context, _, _ string, _ float64, at time.Time) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, at)
	return nil
}

func testRule() Rule {
	return Rule{Namespace: "acme", Name: "errors", Query: "boom", Operator: "gte", Threshold: 3, Window: "10m", Interval: "5m", Enabled: true}
}

func newTestEvaluator(count uint64) (*Evaluator, *fakeStore, *fakeNotifier) {
	store := &fakeStore{rules: []Rule{testRule()}, count: count}
	notifier := &fakeNotifier{}
	return NewEvaluator(store, notifier, slog.New(slog.DiscardHandler)), store, notifier
}

func TestEvaluatorRunsOncePerInterval(t *testing.T) {
	e, store, notifier := newTestEvaluator(3)
	e.evaluateDue(t.Context(), now)
	e.evaluateDue(t.Context(), now.Add(tickInterval))

	end := time.Date(2026, 1, 15, 10, 5, 0, 0, time.UTC)
	if len(store.windows) != 1 || store.windows[0] != (window{end.Add(-10 * time.Minute), end}) {
		t.Fatalf("windows = %v, want one ending at %s", store.windows, end)
	}
	if len(notifier.sent) != 1 || !notifier.sent[0].Equal(end) {
		t.Errorf("alerts = %v, want one at %s", notifier.sent, end)
	}

	e.evaluateDue(t.Context(), now.Add(5*time.Minute))
	if len(store.windows) != 2 || len(notifier.sent) != 2 {
		t.Errorf("after the next interval: %d windows and %d alerts, want 2 and 2", len(store.windows), len(notifier.sent))
	}
}

func TestEvaluatorWaitsForIngestion(t *testing.T) {
	e, store, _ := newTestEvaluator(0)
	e.evaluateDue(t.Context(), time.Date(2026, 1, 15, 10, 5, 5, 0, time.UTC))
	if want := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC); !store.windows[0].end.Equal(want) {
		t.Errorf("window ends at %s, want %s until the delay has passed", store.windows[0].end, want)
	}
}

func TestEvaluatorDoesNotAlertBelowThreshold(t *testing.T) {
	e, _, notifier := newTestEvaluator(2)
	e.evaluateDue(t.Context(), now)
	if len(notifier.sent) != 0 {
		t.Errorf("alerts = %v, want none", notifier.sent)
	}
}

func TestEvaluatorRetriesFailures(t *testing.T) {
	e, store, notifier := newTestEvaluator(3)
	store.err = errors.New("clickhouse is down")
	e.evaluateDue(t.Context(), now)
	store.err = nil
	notifier.err = errors.New("observer is down")
	e.evaluateDue(t.Context(), now.Add(tickInterval))
	notifier.err = nil
	e.evaluateDue(t.Context(), now.Add(2*tickInterval))

	if len(store.windows) != 3 || store.windows[0] != store.windows[2] {
		t.Errorf("windows = %v, want the same window three times", store.windows)
	}
	if len(notifier.sent) != 1 {
		t.Errorf("alerts = %v, want one", notifier.sent)
	}
}

// failing evaluates the rule once while the store or the observer is down.
func failing(t *testing.T, e *Evaluator, err *error, at time.Time) {
	t.Helper()
	*err = errors.New("down")
	e.evaluateDue(t.Context(), at)
	*err = nil
}

func TestEvaluatorKeepsAFailedWindowWhenTheNextOneIsDue(t *testing.T) {
	for name, down := range map[string]func(*fakeStore, *fakeNotifier) *error{
		"count":        func(s *fakeStore, _ *fakeNotifier) *error { return &s.err },
		"notification": func(_ *fakeStore, n *fakeNotifier) *error { return &n.err },
	} {
		for _, interval := range []time.Duration{time.Minute, 2 * time.Hour} {
			e, store, notifier := newTestEvaluator(3)
			store.rules[0].Interval, store.rules[0].Window = interval.String(), interval.String()
			// The window that ends one interval before noon is current until noon plus the delay.
			noon := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
			due := noon.Add(ingestionDelay)
			failing(t, e, down(store, notifier), due.Add(-time.Second))
			e.evaluateDue(t.Context(), due)

			if len(notifier.sent) != 2 || !notifier.sent[0].Equal(noon.Add(-interval)) || !notifier.sent[1].Equal(noon) {
				t.Errorf("%s, every %s: alerts = %v, want the failed window and then the current one", name, interval, notifier.sent)
			}
		}
	}
}

func TestEvaluatorGivesUpOnOldWindows(t *testing.T) {
	e, store, notifier := newTestEvaluator(3)
	failing(t, e, &store.err, now)
	for tick := range 3 {
		e.evaluateDue(t.Context(), now.Add(5*time.Hour+time.Duration(tick)*tickInterval))
		if got, want := len(notifier.sent), min(13, (tick+1)*maxWindowsPerTick); got != want {
			t.Errorf("%d alerts after %d ticks, want %d", got, tick+1, want)
		}
	}

	current := time.Date(2026, 1, 15, 15, 5, 0, 0, time.UTC)
	if n := len(notifier.sent); n != 13 || !notifier.sent[0].Equal(current.Add(-maxRetry)) || !notifier.sent[n-1].Equal(current) {
		t.Fatalf("alerts = %v, want the windows of the last hour", notifier.sent)
	}
	for i, at := range notifier.sent[1:] {
		if !at.Equal(notifier.sent[i].Add(5 * time.Minute)) {
			t.Errorf("alerts = %v, want every window once and in order", notifier.sent)
		}
	}
}

func TestEvaluatorReevaluatesAChangedRule(t *testing.T) {
	e, store, _ := newTestEvaluator(0)
	e.evaluateDue(t.Context(), now)
	store.rules[0].UpdatedAt = now
	e.evaluateDue(t.Context(), now.Add(tickInterval))
	if len(store.windows) != 2 {
		t.Errorf("%d evaluations, want 2", len(store.windows))
	}
	store.rules = nil
	e.evaluateDue(t.Context(), now.Add(2*tickInterval))
	if len(e.rules) != 0 {
		t.Errorf("state of a deleted rule was kept: %v", e.rules)
	}
}

func TestRuleMet(t *testing.T) {
	for operator, want := range map[string][3]bool{
		"gt": {false, false, true}, "gte": {false, true, true}, "lt": {true, false, false},
		"lte": {true, true, false}, "eq": {false, true, false}, "neq": {true, false, true},
	} {
		for i, count := range []uint64{4, 5, 6} {
			if got, err := (Rule{Operator: operator, Threshold: 5}).met(count); err != nil || got != want[i] {
				t.Errorf("%d %s 5 = %v (%v), want %v", count, operator, got, err, want[i])
			}
		}
	}
}

func TestRuleValidate(t *testing.T) {
	if err := testRule().Validate(); err != nil {
		t.Errorf("valid rule: %v", err)
	}
	for name, change := range map[string]func(*Rule){
		"name": func(r *Rule) { r.Name = " " }, "namespace": func(r *Rule) { r.Namespace = "" },
		"query": func(r *Rule) { r.Query = "" }, "operator": func(r *Rule) { r.Operator = "~" },
		"window": func(r *Rule) { r.Window = "soon" }, "short interval": func(r *Rule) { r.Interval = "10s" },
	} {
		rule := testRule()
		change(&rule)
		if rule.Validate() == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestEvaluatorKeepsItsStateWhenRulesCannotBeListed(t *testing.T) {
	e, store, notifier := newTestEvaluator(3)
	e.evaluateDue(t.Context(), now)
	rules := store.rules
	store.rules, store.listErr = nil, errors.New("clickhouse is down")
	e.evaluateDue(t.Context(), now.Add(tickInterval))
	store.rules, store.listErr = rules, nil
	e.evaluateDue(t.Context(), now.Add(2*tickInterval))
	if len(notifier.sent) != 1 {
		t.Errorf("alerts = %v, want the window alerted once", notifier.sent)
	}
}

func TestEvaluatorSkipsOnlyTheRulesItCannotEvaluate(t *testing.T) {
	e, store, notifier := newTestEvaluator(3)
	for name, change := range map[string]func(*Rule){
		"window":   func(r *Rule) { r.Window = "soon" },
		"interval": func(r *Rule) { r.Interval = "soon" },
	} {
		rule := testRule()
		rule.Name = name
		change(&rule)
		store.rules = append(store.rules, rule)
	}
	e.evaluateDue(t.Context(), now)
	if len(notifier.sent) != 1 {
		t.Errorf("alerts = %v, want one for the valid rule", notifier.sent)
	}
}

func TestEvaluatorRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, store, notifier := newTestEvaluator(3)
		store.rules[0].Interval = "1m"
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() { e.Run(ctx); close(stopped) }()

		time.Sleep(5*time.Minute + tickInterval/2)
		synctest.Wait()
		cancel()
		<-stopped
		// One for the window that is current at the start, and one for each minute.
		if len(notifier.sent) != 6 {
			t.Errorf("%d alerts in five minutes, want 6: %v", len(notifier.sent), notifier.sent)
		}
	})
}

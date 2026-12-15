// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package alerting

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const (
	// tickInterval is how often the evaluator looks for rules that are due.
	tickInterval = 10 * time.Second
	// ingestionDelay is the time given to records to reach ClickHouse before their window is counted.
	ingestionDelay = 15 * time.Second
	ruleTimeout    = 30 * time.Second
	maxConcurrent  = 8
)

// Store reads rules and counts the records they match.
type Store interface {
	ListEnabledAlertRules(ctx context.Context) ([]Rule, error)
	CountAlertMatches(ctx context.Context, rule Rule, start, end time.Time) (uint64, error)
}

// Notifier delivers a triggered alert to the OpenChoreo observer.
type Notifier interface {
	ForwardAlert(ctx context.Context, ruleName, ruleNamespace string, alertValue float64, alertTimestamp time.Time) error
}

type ruleKey struct{ namespace, name string }

// evaluation is the last window a rule was evaluated for, and the version of the rule.
type evaluation struct {
	end     time.Time
	version time.Time
}

// Evaluator evaluates the enabled rules, each at its interval, and notifies while the condition is met.
//
// Windows end on multiples of the interval rather than when the evaluator gets to a rule. A window
// whose count or notification fails is tried again on the next tick. After a restart the current
// window is evaluated again, so an alert can be delivered twice, with the same timestamp, but a
// restart does not lose one. Only one evaluator may run at a time.
type Evaluator struct {
	store    Store
	notifier Notifier
	logger   *slog.Logger

	mu   sync.Mutex
	last map[ruleKey]evaluation
}

// NewEvaluator returns an evaluator.
func NewEvaluator(store Store, notifier Notifier, logger *slog.Logger) *Evaluator {
	return &Evaluator{store: store, notifier: notifier, logger: logger, last: map[ruleKey]evaluation{}}
}

// Run evaluates rules until ctx ends.
func (e *Evaluator) Run(ctx context.Context) {
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		e.evaluateDue(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (e *Evaluator) evaluateDue(ctx context.Context, now time.Time) {
	listCtx, cancel := context.WithTimeout(ctx, ruleTimeout)
	rules, err := e.store.ListEnabledAlertRules(listCtx)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			e.logger.Error("Failed to list alert rules", slog.Any("error", err))
		}
		return
	}
	e.forgetMissing(rules)

	var wg sync.WaitGroup
	slots := make(chan struct{}, maxConcurrent)
	for _, rule := range rules {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if err := e.evaluate(ctx, rule, now); err != nil && ctx.Err() == nil {
				e.logger.Error("Failed to evaluate alert rule",
					slog.String("namespace", rule.Namespace), slog.String("ruleName", rule.Name), slog.Any("error", err))
			}
		}()
	}
	wg.Wait()
}

func (e *Evaluator) evaluate(ctx context.Context, rule Rule, now time.Time) error {
	window, err := parseDuration("window", rule.Window)
	if err != nil {
		return err
	}
	interval, err := parseDuration("interval", rule.Interval)
	if err != nil {
		return err
	}

	key := ruleKey{rule.Namespace, rule.Name}
	end := now.UTC().Add(-ingestionDelay).Truncate(interval)
	e.mu.Lock()
	last, seen := e.last[key]
	e.mu.Unlock()
	if seen && last.version.Equal(rule.UpdatedAt) && !end.After(last.end) {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, ruleTimeout)
	defer cancel()
	count, err := e.store.CountAlertMatches(ctx, rule, end.Add(-window), end)
	if err != nil {
		return err
	}
	met, err := rule.met(count)
	if err != nil {
		return err
	}
	if met {
		if err := e.notifier.ForwardAlert(ctx, rule.Name, rule.Namespace, float64(count), end); err != nil {
			return err
		}
		e.logger.Info("Alert triggered", slog.String("namespace", rule.Namespace),
			slog.String("ruleName", rule.Name), slog.Uint64("count", count), slog.Time("windowEnd", end))
	}

	e.mu.Lock()
	e.last[key] = evaluation{end: end, version: rule.UpdatedAt}
	e.mu.Unlock()
	return nil
}

// forgetMissing drops the state of rules that were deleted or disabled.
func (e *Evaluator) forgetMissing(rules []Rule) {
	current := make(map[ruleKey]bool, len(rules))
	for _, r := range rules {
		current[ruleKey{r.Namespace, r.Name}] = true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for key := range e.last {
		if !current[key] {
			delete(e.last, key)
		}
	}
}

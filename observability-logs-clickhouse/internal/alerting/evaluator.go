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
	// maxRetry is how far behind the current window a failed one is still tried again. The window before
	// the current one always is, however long the interval.
	maxRetry = time.Hour
	// maxWindowsPerTick keeps a rule that is catching up from holding up the others.
	maxWindowsPerTick = 5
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

// progress is the end of the next window to evaluate a rule for, and the version of the rule.
type progress struct {
	next    time.Time
	version time.Time
}

// Evaluator evaluates the enabled rules, each at its interval, and notifies while the condition is met.
//
// Windows end on multiples of the interval rather than when the evaluator gets to a rule. They are
// evaluated in order: one whose count or notification fails is tried again on the next ticks, for up
// to maxRetry, and the windows after it wait. A rule that is behind catches up over several ticks.
//
// A rule that is new or has changed starts at the current window. So does every rule after a restart,
// which can deliver an alert twice, with the same timestamp, and forgets older windows that were
// still to be tried again. Only one evaluator may run at a time.
type Evaluator struct {
	store    Store
	notifier Notifier
	logger   *slog.Logger

	mu    sync.Mutex
	rules map[ruleKey]progress
}

// NewEvaluator returns an evaluator.
func NewEvaluator(store Store, notifier Notifier, logger *slog.Logger) *Evaluator {
	return &Evaluator{store: store, notifier: notifier, logger: logger, rules: map[ruleKey]progress{}}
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
	current := now.UTC().Add(-ingestionDelay).Truncate(interval)
	e.mu.Lock()
	state, seen := e.rules[key]
	e.mu.Unlock()
	if !seen || !state.version.Equal(rule.UpdatedAt) {
		state = progress{next: current, version: rule.UpdatedAt}
	}
	if oldest := current.Add(-max(maxRetry, interval)); state.next.Before(oldest) {
		from := state.next
		for state.next.Before(oldest) {
			state.next = state.next.Add(interval)
		}
		e.logger.Warn("Gave up on alert rule windows that kept failing", slog.String("namespace", rule.Namespace),
			slog.String("ruleName", rule.Name), slog.Time("from", from), slog.Time("until", state.next))
	}

	e.save(key, state)
	for range maxWindowsPerTick {
		if state.next.After(current) {
			break
		}
		if err := e.evaluateWindow(ctx, rule, state.next.Add(-window), state.next); err != nil {
			return err
		}
		state.next = state.next.Add(interval)
		e.save(key, state)
	}
	return nil
}

func (e *Evaluator) save(key ruleKey, state progress) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rules[key] = state
}

// evaluateWindow counts the records of one window, and notifies if the condition is met.
func (e *Evaluator) evaluateWindow(ctx context.Context, rule Rule, start, end time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, ruleTimeout)
	defer cancel()
	count, err := e.store.CountAlertMatches(ctx, rule, start, end)
	if err != nil {
		return err
	}
	met, err := rule.met(count)
	if err != nil || !met {
		return err
	}
	if err := e.notifier.ForwardAlert(ctx, rule.Name, rule.Namespace, float64(count), end); err != nil {
		return err
	}
	e.logger.Info("Alert triggered", slog.String("namespace", rule.Namespace),
		slog.String("ruleName", rule.Name), slog.Uint64("count", count), slog.Time("windowEnd", end))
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
	for key := range e.rules {
		if !current[key] {
			delete(e.rules, key)
		}
	}
}

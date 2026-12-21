// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	boundary "github.com/cratis/arc.go/internal/pipeline"
)

// WaitOptions controls subject-equivalent snapshots. Zero disables waiting;
// Timeout zero/negative uses thirty seconds. The pipeline applies MaximumWait.
type WaitOptions struct {
	ForFirstResult bool
	Timeout        time.Duration
}

// WithWait returns an independent request with observable wait controls.
func (r Request) WithWait(options WaitOptions) Request { r.wait = options; return r }

// Wait returns observable controls by value, never bound as application arguments.
func (r Request) Wait() WaitOptions { return r.wait }

const defaultSnapshotWait = 30 * time.Second

func parseWait(controls map[string]string) WaitOptions {
	return WaitOptions{
		ForFirstResult: strings.EqualFold(strings.TrimSpace(controls["waitforfirstresult"]), "true"),
		Timeout:        parseWaitTimeout(controls["waitforfirstresulttimeout"]),
	}
}

func parseWaitTimeout(raw string) time.Duration {
	seconds, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || !isPositiveFinite(seconds) {
		return defaultSnapshotWait
	}
	ns := seconds * float64(time.Second)
	if ns >= float64(math.MaxInt64) {
		return time.Duration(math.MaxInt64)
	}
	if ns >= 1 {
		return time.Duration(ns)
	}
	return defaultSnapshotWait
}

func isPositiveFinite(seconds float64) bool {
	return seconds > 0 && !math.IsInf(seconds, 0)
}

func formatSeconds(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Second), 'f', -1, 64)
}

func (p *queryPipeline) observableSnapshot(ctx context.Context, name FullyQualifiedQueryName, request Request) (Result[any], error) {
	q, _ := p.Lookup(name)
	probe := boundary.IsObservationProbe(ctx)
	// Perform owns the single logical attempt; admission must not start another.
	// The owner's finish derives the verdict from the final merged result.
	o, result, err := p.admitObservation(ctx, name, request, !q.enumerable && !probe, &openState{})
	if o == nil {
		return result, err
	}
	if probe {
		result = NotReady[any](o.metadata.correlationID)
	} else if q.enumerable {
		// Admission still protects the capability error; no source is activated.
		err = ErrEnumerableRequiresStreaming
		result = p.observableResult(ctx, name, result, err)
	} else {
		result, err = o.snapshot(ctx, request.wait)
	}
	o.openingFailed(ctx, result, err) // Preserve the terminal verdict before cleanup cancellation.
	if cleanupErr := o.cleanup(); cleanupErr != nil {
		err = errors.Join(err, cleanupErr)
		result = p.observableResult(ctx, name, result, cleanupErr)
	}
	return result, err
}
func (o *Observation) snapshot(ctx context.Context, wait WaitOptions) (output Result[any], outputErr error) {
	if err := o.begin(ctx); err != nil {
		return o.pipeline.observableResult(ctx, o.metadata.name, o.admission, err), err
	}
	defer o.end()
	defer func() {
		outcome := boundary.Outcome(output.IsAuthorized(), output.HasExceptions(), outputErr != nil, ctx.Err() != nil || o.ctx.Err() != nil, output.details.ValidationResults)
		o.consumptionFinished(ctx, outcome, outputErr)
	}()
	result := NotReady[any](o.metadata.correlationID)
	work, cancel := context.WithCancel(o.ctx)
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	defer cancel()
	if wait.ForFirstResult {
		timeout := snapshotWaitTimeout(wait.Timeout, o.pipeline.options.MaximumWait)
		waiting, done := context.WithTimeout(work, timeout)
		defer done()
		return o.waitForSnapshot(work, waiting, timeout, result)
	}
	return o.currentSnapshot(work, result)
}

func snapshotWaitTimeout(timeout, maximum time.Duration) time.Duration {
	if timeout <= 0 {
		timeout = defaultSnapshotWait
	}
	return min(timeout, maximum)
}

func (o *Observation) waitForSnapshot(work, waiting context.Context, timeout time.Duration, result Result[any]) (Result[any], error) {
	for {
		var value any
		err := boundary.Call(waiting, func(ctx context.Context) error {
			var err error
			value, err = o.stream.next(ctx)
			return err
		})
		if err != nil {
			err = snapshotWaitError(work, waiting, timeout, err)
			return o.pipeline.observableResult(work, o.metadata.name, result, err), err
		}
		candidate, verdict, err := o.candidate(waiting, value)
		if verdict == Suppress && err == nil {
			continue
		}
		return candidate, err
	}
}

func snapshotWaitError(work, waiting context.Context, timeout time.Duration, err error) error {
	if work.Err() != nil {
		return work.Err()
	}
	if waiting.Err() == context.DeadlineExceeded {
		return &WaitTimeoutError{Timeout: timeout}
	}
	if errors.Is(err, io.EOF) {
		return ErrCompletedWithoutResult
	}
	return err
}

func (o *Observation) currentSnapshot(work context.Context, result Result[any]) (Result[any], error) {
	if o.source.current == nil {
		return result, nil
	}
	var value any
	var present bool
	err := boundary.Call(work, func(ctx context.Context) error {
		var err error
		value, present, err = o.source.current(ctx)
		return err
	})
	if err != nil {
		return o.pipeline.observableResult(work, o.metadata.name, result, err), err
	}
	if !present {
		return result, nil
	}
	candidate, verdict, err := o.candidate(work, value)
	if verdict == Suppress && err == nil {
		return result, nil
	}
	return candidate, err
}

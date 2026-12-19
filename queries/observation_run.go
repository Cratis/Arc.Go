// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/cratis/arc.go/execution"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/observability"
)

func (o *Observation) begin(ctx context.Context) error {
	if ctx == nil {
		return execution.ErrInvalidArgument
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.consumed || o.closing {
		return ErrObservationRunning
	}
	o.consumed = true
	if o.diagnostic != nil {
		o.diagnostic.consuming = time.Now()
	}
	o.active = make(chan struct{})
	return nil
}
func (o *Observation) end() {
	o.mu.Lock()
	close(o.active)
	o.active = nil
	o.mu.Unlock()
}

// Run consumes serial emissions and waits for each delivery acknowledgement.
// io.EOF completes normally; source failure sends one safe terminal result.
// A denied candidate sends one unauthorized result and terminates. Suppression
// never satisfies a wait or advances the first-successful-delivery flag.
func (o *Observation) Run(ctx context.Context, options ObservationOptions, deliver func(Result[any]) error) (runErr error) {
	if o == nil || deliver == nil {
		return execution.ErrInvalidArgument
	}
	options, err := options.normalized()
	if err != nil {
		return err
	}
	if err := o.begin(ctx); err != nil {
		return err
	}
	defer o.end()
	outcome := observability.Success
	defer func() { o.consumptionFinished(ctx, outcome, runErr) }()
	if err := o.scope.CheckContext(ctx); err != nil {
		return err
	}
	work, cancel := context.WithCancel(o.ctx)
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	defer cancel()
	transfer := collectionTransfer{shape: o.query.collection, mode: options.TransferMode, limit: options.MaxBaselineBytes, reserve: options.ReserveBaseline}
	defer transfer.close()
	return o.consumeEmissions(ctx, observationRun{work: work, options: options, transfer: &transfer, deliver: deliver}, &outcome)
}

type observationRun struct {
	work     context.Context
	options  ObservationOptions
	transfer *collectionTransfer
	deliver  func(Result[any]) error
}

func (o *Observation) consumeEmissions(ctx context.Context, run observationRun, outcome *observability.Outcome) error {
	work := run.work
	for {
		*outcome = observability.Success // A prior candidate does not classify the next terminal read.
		var value any
		err := boundary.Call(work, func(ctx context.Context) error { var err error; value, err = o.stream.next(ctx); return err })
		if err != nil {
			return o.finishObservationRead(ctx, work, err, run.deliver)
		}
		if o.skipsEmission(run.options, value) {
			continue
		}
		result, verdict, err := o.candidate(work, value)
		*outcome = boundary.Outcome(result.IsAuthorized(), result.HasExceptions(), err != nil, work.Err() != nil, result.details.ValidationResults)
		if work.Err() != nil {
			return errors.Join(err, work.Err())
		}
		if verdict == Suppress && err == nil {
			continue
		}
		accepted := result // Delta transfer removes Data, so acknowledge the accepted candidate.
		if deliveryErr := o.deliverCandidate(run, observedEmission{value: value, result: result, err: err}); deliveryErr != nil {
			return deliveryErr
		}
		if verdict == DenyAndTerminate || err != nil {
			return err
		}
		o.acknowledged(accepted)
		o.first = false
	}
}

func (options ObservationOptions) normalized() (ObservationOptions, error) {
	if options.TransferMode > Delta || options.MaxBaselineBytes < 0 {
		return options, execution.ErrInvalidArgument
	}
	if options.MaxBaselineBytes == 0 {
		options.MaxBaselineBytes = 16 << 20
	}
	return options, nil
}

func (o *Observation) skipsEmission(options ObservationOptions, value any) bool {
	return options.SkipEnumerableNull && o.query.enumerable && nilValue(value)
}

func (o *Observation) finishObservationRead(ctx, work context.Context, err error, deliver func(Result[any]) error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	// Cancellation reaches ancestor/source contexts before their children,
	// and AfterFunc forwarding may still be pending. Check both owners,
	// not only the derived work context, before sending a provider failure.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := o.ctx.Err(); err != nil {
		return err
	}
	if work.Err() != nil {
		return work.Err()
	}
	result := o.pipeline.observableResult(work, o.metadata.name, o.admission, err)
	return errors.Join(err, boundary.Call(work, func(context.Context) error { return deliver(result) }))
}

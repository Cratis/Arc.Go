// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"

	"github.com/cratis/arc.go/execution"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/observable"
)

func (o *Observation) cleanup() error {
	timeout := o.pipeline.options.ObservationCleanupTimeout
	if timeout == 0 {
		timeout = o.pipeline.options.CleanupTimeout
	}
	ctx, cancel, err := boundary.CleanupContext(o.ctx, timeout)
	if err != nil {
		return err
	}
	defer cancel()
	return o.Close(ctx)
}

// Close cancels observation work and synchronously joins it. A later call can
// continue after a timeout or unknown cleanup completion (ErrJoinPending).
// Recovered close panics retain ownership and diagnostics, never certify a join.
// The pipeline retains failed-opening cleanup until
// this completes; operation resources outlive source workers, never vice versa.
func (o *Observation) Close(ctx context.Context) (closeErr error) {
	if o == nil || ctx == nil {
		return execution.ErrInvalidArgument
	}
	o.closingDiagnostics()
	defer o.closeDiagnostics()
	o.cancel()
	o.mu.Lock()
	o.closing = true
	active := o.active
	o.mu.Unlock()
	if interrupted, err := awaitObservationRun(ctx, active); interrupted {
		return err
	}
	select {
	case o.closeGate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-o.closeGate }()
	if o.closed {
		return o.closeErr
	}
	if err := o.joinStream(ctx); err != nil {
		return err
	}
	if err := o.joinScope(ctx); err != nil {
		return err
	}
	o.pipeline.forget(o)
	if o.release != nil {
		o.release()
		o.release = nil
	}
	// Only the serialized closer certifies the join, and only after every
	// ownership release completed, using the authoritative stored result.
	o.markClosed()
	return o.closeErr
}

func awaitObservationRun(ctx context.Context, active <-chan struct{}) (bool, error) {
	if active == nil {
		return false, nil
	}
	select {
	case <-active:
		return false, nil
	case <-ctx.Done():
		return true, ctx.Err()
	}
}

func (o *Observation) joinStream(ctx context.Context) error {
	if o.streamClosed || o.stream.close == nil {
		return nil
	}
	returned := false
	err := boundary.Call(ctx, func(ctx context.Context) error {
		err := o.stream.close(ctx)
		returned = true
		return err
	})
	if !returned {
		var diagnostic *execution.PanicError
		if errors.As(err, &diagnostic) {
			o.closeErr = errors.Join(o.closeErr, diagnostic)
		}
		return errors.Join(observable.ErrJoinPending, o.closeErr, err)
	}
	if streamJoinPending(err) {
		return errors.Join(o.closeErr, err)
	}
	o.closeErr = errors.Join(o.closeErr, err)
	o.streamClosed = true
	return nil
}

func streamJoinPending(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, observable.ErrJoinPending)
}

func (o *Observation) joinScope(ctx context.Context) error {
	if o.scope == nil {
		return nil
	}
	err := o.scope.Close(ctx)
	if errors.Is(err, execution.ErrScopeJoinPending) {
		return errors.Join(o.closeErr, err)
	}
	o.closeErr = errors.Join(o.closeErr, err)
	return nil
}

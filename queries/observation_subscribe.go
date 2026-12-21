// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"
	"reflect"

	"github.com/cratis/arc.go/execution"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/observability"
	"github.com/cratis/arc.go/serialization"
)

// Subscribe owns open/run/close and defaults to complete results. Compatibility
// is checked before activating the source. Custom snapshot-only pipelines fail.
func Subscribe[R any](ctx context.Context, p Pipeline, name FullyQualifiedQueryName, request Request, deliver func(Result[R]) error) (subscribeErr error) {
	if nilValue(p) {
		return execution.ErrInvalidArgument
	}
	ctx, attempt := beginDiagnostics(ctx, p, name, observability.ObservableTransport, observability.Opening)
	defer func() {
		attempt.Finish(boundary.Outcome(true, subscribeErr != nil, subscribeErr != nil, ctx != nil && ctx.Err() != nil, nil))
	}()
	if deliver == nil {
		return execution.ErrInvalidArgument
	}
	capability, ok := p.(ObservablePipeline)
	if !ok {
		return ErrObservableCapability
	}
	q, ok := p.Lookup(name)
	if !ok {
		return ErrUnknownQuery
	}
	if q.DataType() == nil || !q.DataType().AssignableTo(reflect.TypeFor[R]()) {
		return ErrResponseType
	}
	if ctx == nil {
		attempt = nil // The native/admitted Open boundary owns nil rejection.
	}
	o, admission, err := capability.Open(ctx, name, request)
	attempt.FinishForwarded(boundary.Outcome(admission.IsAuthorized(), admission.HasExceptions(), err != nil, ctx != nil && ctx.Err() != nil, admission.details.ValidationResults))
	attempt = nil
	ctx = boundary.ClearDiagnostics(ctx)
	if o == nil {
		return errors.Join(err, deliver(NewResult(admission.Details(), serialization.Optional[R]{})))
	}
	err = o.Run(ctx, ObservationOptions{TransferMode: Full}, func(result Result[any]) error {
		data, err := subscriptionData[R](result)
		if err != nil {
			return err
		}
		return deliver(NewResult(result.Details(), data))
	})
	return errors.Join(err, o.cleanup())
}

func subscriptionData[R any](result Result[any]) (serialization.Optional[R], error) {
	value, present := result.Data()
	if !present {
		return serialization.Optional[R]{}, nil
	}
	if value == nil {
		return serialization.Some(*new(R)), nil
	}
	typed, ok := value.(R)
	if !ok {
		return serialization.Optional[R]{}, ErrResponseType
	}
	return serialization.Some(typed), nil
}

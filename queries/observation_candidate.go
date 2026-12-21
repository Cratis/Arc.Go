// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"

	"github.com/cratis/arc.go/execution"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/serialization"
)

func (o *Observation) candidate(ctx context.Context, value any) (Result[any], EmissionVerdict, error) {
	result := o.admission
	verdict := Allow
	err := o.scope.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
		arguments, err := o.arguments.thaw()
		if err != nil {
			return err
		}
		allowed, err := o.emissionMembership(ctx)
		if err != nil || !allowed {
			verdict = DenyAndTerminate
			return err
		}
		decision, err := o.prepared.EvaluateScoped(ctx, view, arguments)
		if err != nil || !decision.IsAllowed() {
			verdict = DenyAndTerminate
			return err
		}
		var detached any
		if err := boundary.Call(ctx, func(context.Context) error { var err error; detached, err = detachValue(value); return err }); err != nil {
			return err
		}
		result, err = o.pipeline.renderEmission(ctx, view, o.prepared, o.query, detached, o.metadata, result)
		if err != nil {
			return err
		}
		verdict, err = o.evaluateEmissionGuards(ctx, view)
		if err != nil || verdict == DenyAndTerminate {
			return err
		}
		if err := o.prepared.Check(ctx); err != nil {
			return err
		}
		if err := detachEmissionResult(ctx, &result); err != nil {
			return err
		}
		return view.CheckContext(ctx)
	})
	if verdict == DenyAndTerminate {
		result = Unauthorized[any](o.metadata.correlationID, "emission denied")
	}
	return o.pipeline.observableResult(ctx, o.metadata.name, result, err), verdict, err
}

func (o *Observation) emissionMembership(ctx context.Context) (bool, error) {
	if o.pipeline.options.Membership == nil {
		return true, nil
	}
	var allowed bool
	err := boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		allowed, err = o.pipeline.options.Membership.Authorize(ctx, o.metadata.principal, o.metadata.tenant)
		return err
	})
	return allowed, err
}

func (o *Observation) evaluateEmissionGuards(ctx context.Context, view *execution.Scope) (EmissionVerdict, error) {
	verdict := Allow
	for _, entry := range o.pipeline.guards {
		var guard EmissionGuard
		err := boundary.Call(ctx, func(ctx context.Context) error { var err error; guard, err = entry.factory(ctx, view); return err })
		if err != nil || nilValue(guard) {
			return DenyAndTerminate, errors.Join(err, ErrInvalidRegistration)
		}
		next, err := o.invokeEmissionGuard(ctx, guard)
		if err != nil || next == DenyAndTerminate {
			return next, err
		}
		if next == Suppress {
			verdict = Suppress
		}
	}
	return verdict, nil
}

func (o *Observation) invokeEmissionGuard(ctx context.Context, guard EmissionGuard) (EmissionVerdict, error) {
	var next EmissionVerdict
	err := boundary.Call(ctx, func(ctx context.Context) error {
		a, err := o.arguments.thaw()
		if err != nil {
			return err
		}
		s, err := o.subscription.thaw()
		if err != nil {
			return err
		}
		next, err = guard.Guard(ctx, EmissionContext{query: o.metadata, arguments: a, scope: s, first: o.first})
		return err
	})
	if err != nil || next > DenyAndTerminate {
		return DenyAndTerminate, errors.Join(err, ErrInvalidRegistration)
	}
	return next, nil
}

func detachEmissionResult(ctx context.Context, result *Result[any]) error {
	value, present := result.Data()
	if !present {
		return nil
	}
	return boundary.Call(ctx, func(context.Context) error {
		detached, err := detachValue(value)
		if err == nil {
			*result = NewResult(result.Details(), serialization.Some(detached))
		}
		return err
	})
}

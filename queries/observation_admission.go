// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/concepts"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/internal/localization"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/serialization"
	"github.com/cratis/arc.go/tenancy"
)

// openState reports cleanup bookkeeping to the logical attempt's owner.
type openState struct{ cleanupStarted, cancelledBeforeCleanup bool }

// admitObservation performs admission without starting a diagnostics attempt.
// Its caller owns the one logical attempt, so a nil context cannot double count.
func (p *queryPipeline) admitObservation(ctx context.Context, name FullyQualifiedQueryName, request Request, activate bool, state *openState) (observation *Observation, output Result[any], outputErr error) {
	diagnostic := p.observationDiagnostics(name)
	result := NewResult[any](Details{Ready: true, Authorized: true}, serialization.Optional[any]{})
	failure := func(err error) (*Observation, Result[any], error) {
		return nil, p.observableResult(ctx, name, result, err), err
	}
	q, err := p.lookupObservable(ctx, name)
	if err != nil {
		return failure(err)
	}
	ctx, id, err := observationCorrelation(ctx)
	if err != nil {
		return failure(err)
	}
	ctx, receipt, err := boundary.Receipt(ctx, p.options.Clock)
	if err != nil {
		return failure(err)
	}
	result = NewResult(Details{CorrelationID: id, Ready: true, Authorized: true}, serialization.Optional[any]{})
	// Refuse before reading request input, then strip spoofed caller-identity keys.
	if !q.CallerIdentityAvailable(ctx) {
		result = Merge(result, Unauthorized[any](id, "caller identity required"))
		return failure(nil)
	}
	request = q.stripCallerIdentity(request)
	localized := localization.DescriptorsEnabled(ctx)
	if findings := request.parameters.Paging.validate(localized); len(findings) > 0 {
		result = Merge(result, WithValidationResults[any](id, findings...))
		return failure(nil)
	}
	principal, _ := identity.PrincipalFrom(ctx)
	var a any
	if err := boundary.Call(ctx, func(context.Context) error {
		var err error
		a, err = q.bind(request, localized, principal)
		return err
	}); err != nil {
		return failure(err)
	}
	prepared, err := p.options.Authorization.Prepare(ctx, authorization.Target{Kind: authorization.Query, Identity: string(name)})
	if err != nil {
		return failure(err)
	}
	c := QueryContext{name: name, correlationID: id, receivedAt: receipt.Round(0).UTC(), principal: principal, arguments: request.arguments, parameters: request.parameters}
	c.tenant, _ = tenancy.TenantFrom(ctx)
	if err := p.requireObservationTenant(c); err != nil {
		result = Merge(result, Unauthorized[any](id, "tenant required"))
		return failure(err)
	}
	work, cancel := context.WithCancel(ctx)
	o := &Observation{pipeline: p, ctx: work, cancel: cancel, query: q, prepared: prepared, metadata: c, active: make(chan struct{}), closeGate: make(chan struct{}, 1), first: true, opening: true, diagnostic: diagnostic}
	return o.trackAndAdmit(ctx, observationSetup{arguments: a, activate: activate}, result, state)
}

func (o *Observation) trackAndAdmit(ctx context.Context, setup observationSetup, result Result[any], state *openState) (*Observation, Result[any], error) {
	if err := o.pipeline.track(o); err != nil {
		o.cancel()
		return nil, o.pipeline.observableResult(ctx, o.metadata.name, result, err), err
	}
	o.release = boundary.TakeObservationAdmission(o.ctx)
	setup.subscription = &subscriptionScope{}
	work := context.WithValue(o.ctx, queryContextKey{}, o.metadata)
	work = context.WithValue(work, subscriptionScopeKey{}, setup.subscription)
	o.ctx = work
	result, err := o.admitScoped(work, setup, result)
	o.mu.Lock()
	close(o.active)
	o.active = nil
	o.opening = false
	o.mu.Unlock()
	if err != nil || !verdictSuccess(result) {
		o.openingFailed(ctx, result, err)
		state.cleanupStarted, state.cancelledBeforeCleanup = true, ctx.Err() != nil
		err = errors.Join(err, o.cleanup())
		return nil, o.pipeline.observableResult(ctx, o.metadata.name, result, err), err
	}
	o.admission = result
	return o, result, nil
}

func (p *queryPipeline) lookupObservable(ctx context.Context, name FullyQualifiedQueryName) (Registration, error) {
	if ctx == nil {
		return Registration{}, execution.ErrInvalidArgument
	}
	if err := ctx.Err(); err != nil {
		return Registration{}, err
	}
	q, ok := p.Lookup(name)
	if !ok {
		return Registration{}, ErrUnknownQuery
	}
	if q.toSource == nil {
		return Registration{}, ErrUnsupportedObservable
	}
	return q, nil
}

func observationCorrelation(ctx context.Context) (context.Context, correlation.ID, error) {
	id := correlation.FromContext(ctx)
	if !id.IsZero() {
		return ctx, id, nil
	}
	id, err := concepts.NewUUID()
	if err != nil {
		return ctx, id, err
	}
	return correlation.WithID(ctx, id), id, nil
}

func (p *queryPipeline) requireObservationTenant(metadata QueryContext) error {
	if p.options.RequireTenant {
		return tenancy.Require(metadata.tenant)
	}
	return nil
}

type observationSetup struct {
	arguments    any
	subscription *subscriptionScope
	activate     bool
}

func (o *Observation) admitScoped(work context.Context, setup observationSetup, result Result[any]) (Result[any], error) {
	if err := o.openObservationScope(work); err != nil {
		return result, err
	}
	err := o.scope.Use(work, func(ctx context.Context, view *execution.Scope) error {
		var err error
		result, err = o.pipeline.admitQuery(ctx, view, o.prepared, o.query, setup.arguments, o.metadata, result)
		if err != nil || !verdictSuccess(result) {
			return err
		}
		o.freezeSubscription(setup.subscription)
		if err := boundary.Call(ctx, func(context.Context) error {
			var err error
			o.arguments, err = freezeValue(setup.arguments)
			return err
		}); err != nil {
			return err
		}
		if !setup.activate {
			return nil
		}
		return o.activateSource(ctx, view, setup.arguments)
	})
	return result, err
}

func (o *Observation) openObservationScope(work context.Context) error {
	var err error
	o.scope, err = execution.OpenScope(work, o.pipeline.options.OpenResources)
	if err != nil {
		var pending *execution.PendingScopeError
		if errors.As(err, &pending) {
			// Failed resource opening still transfers its cleanup ownership.
			o.scope = pending.Scope()
		}
	}
	return err
}

func (o *Observation) freezeSubscription(subscription *subscriptionScope) {
	subscription.mu.Lock()
	subscription.frozen = true
	o.subscription = subscription.value
	subscription.mu.Unlock()
}

func (o *Observation) activateSource(ctx context.Context, view *execution.Scope, arguments any) error {
	value, err := o.query.invokeScoped(ctx, view, arguments, o.metadata)
	if err != nil {
		return err
	}
	return boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		o.source, err = o.query.toSource(value)
		if err != nil {
			return err
		}
		o.stream, err = o.source.open(ctx)
		return err
	})
}

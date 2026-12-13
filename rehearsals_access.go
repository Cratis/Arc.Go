// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"fmt"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
)

// rehearsalPolicy returns the switching policy: the application's, or the default that evaluates
// the gates each rehearsal declares with the availability engine and the registered policies.
func (a *Application) rehearsalPolicy(evaluator *authorization.Evaluator) rehearsals.Policy {
	if a.options.SwitchingPolicy != nil {
		return a.options.SwitchingPolicy
	}
	policy := rehearsals.GatesPolicy{Development: a.options.Environment == "Development", Authorizer: rehearsalAuthorizer{application: a, evaluator: evaluator}}
	if a.availability != nil {
		policy.Availability = rehearsalAvailability{service: a.availability}
	}
	return policy
}

// checkRehearsalGates refuses gates that cannot be evaluated: an availability gate that is not an
// availability expression or is declared without availability, and a policy that is not
// registered. It wraps rehearsals.ErrInvalidDefinition.
func (a *Application) checkRehearsalGates(set *rehearsals.Set, evaluator *authorization.Evaluator) error {
	for _, definition := range set.All() {
		for _, gates := range []rehearsals.Gates{definition.Access, definition.Overrides.Gates} {
			for _, gate := range gates.Available {
				if _, ok := gate.(availability.Expression); !ok || nilValue(gate) {
					return fmt.Errorf("%w: rehearsal %q declares an availability gate %T that is not an availability expression", rehearsals.ErrInvalidDefinition, string(definition.Name), gate)
				}
				if a.availability == nil {
					return fmt.Errorf("%w: rehearsal %q declares availability gates, but availability is not configured", rehearsals.ErrInvalidDefinition, string(definition.Name))
				}
			}
			if gates.Authorize != "" && !evaluator.HasPolicy(gates.Authorize) {
				return fmt.Errorf("%w: rehearsal %q is authorized by the policy %q, which is not registered", rehearsals.ErrInvalidDefinition, string(definition.Name), gates.Authorize)
			}
		}
	}
	return nil
}

// rehearsalAvailability evaluates a rehearsal's availability gates with the caller's audiences
// as in production.
type rehearsalAvailability struct{ service *availability.Service }

func (r rehearsalAvailability) AvailableTo(ctx context.Context, principal identity.Principal, gates []rehearsals.AvailabilityGate) (bool, error) {
	expressions := make([]availability.Expression, 0, len(gates))
	for _, gate := range gates {
		expression, ok := gate.(availability.Expression)
		if !ok {
			return false, fmt.Errorf("%w: %T is not an availability expression", rehearsals.ErrInvalidDefinition, gate)
		}
		expressions = append(expressions, expression)
	}
	tenant, _ := tenancy.TenantFrom(ctx)
	return r.service.AvailableTo(ctx, tenant.String(), principal.ID(), expressions...)
}

// rehearsalAuthorizer evaluates a rehearsal's policy as a registered authorization policy, with
// the rehearsal as its target and resource, in a scope of its own for scoped policies.
type rehearsalAuthorizer struct {
	application *Application
	evaluator   *authorization.Evaluator
}

func (r rehearsalAuthorizer) Authorized(ctx context.Context, principal identity.Principal, policy string, rehearsal rehearsals.Definition) (bool, error) {
	ctx = identity.WithPrincipal(ctx, principal)
	prepared, err := r.evaluator.PreparePolicy(ctx, authorization.Target{Kind: authorization.Rehearsal, Identity: string(rehearsal.Name)}, policy)
	if err != nil {
		return false, err
	}
	decision, err := r.application.withResources(ctx, func(ctx context.Context, scope *execution.Scope) (any, error) {
		return prepared.EvaluateScoped(ctx, scope, rehearsal)
	})
	if err != nil {
		return false, err
	}
	return decision.(authorization.Decision).IsAllowed(), nil
}

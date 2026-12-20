// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authorization

import (
	"context"
	"errors"
	"slices"

	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/tenancy"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

// Evaluator is immutable and concurrent-safe with concurrently callable policies.
// It caches declarations, never decisions. Construct using Registry.Build.
type Evaluator struct {
	declarations map[Target]declaration
	sources      map[Target][]*metadata.Authorization
	policies     map[string]registration
}

// HasPolicy reports whether a policy with the exact name is registered.
func (e *Evaluator) HasPolicy(name string) bool {
	if e == nil {
		return false
	}
	_, ok := e.policies[name]
	return ok
}

// PreparePolicy captures one registered policy for a target outside the catalog, such as a
// rehearsal, without invoking it. Evaluation requires an authenticated principal unless the
// policy evaluates guests. It wraps ErrUnknownPolicy for a name that is not registered.
func (e *Evaluator) PreparePolicy(ctx context.Context, target Target, policy string) (Prepared, error) {
	if ctx == nil {
		return Prepared{}, ErrNotPrepared
	}
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	if target.Kind != Rehearsal || target.Identity == "" {
		return Prepared{}, ErrUnknownTarget
	}
	if e == nil {
		return Prepared{}, configuration(target, policy, ErrUnknownPolicy)
	}
	registration, ok := e.policies[policy]
	if !ok {
		return Prepared{}, configuration(target, policy, ErrUnknownPolicy)
	}
	principal, pp := identity.PrincipalFrom(ctx)
	tenant, tp := tenancy.TenantFrom(ctx)
	declaration := declaration{guest: registration.anonymous, requirements: []requirement{{registration: registration}}}
	return Prepared{evaluator: e, target: target, declaration: declaration, principal: principal, tenant: tenant, principalPresent: pp, tenantPresent: tp}, nil
}

// ErrScopeRequired identifies direct evaluation of an applicable scoped policy.
var ErrScopeRequired = errors.New("authorization policy requires an operation scope")

// ErrCatalogMismatch identifies missing targets or changed frozen declarations.
var ErrCatalogMismatch = errors.New("authorization catalog mismatch")

// CheckCatalog verifies coverage and exact declaration content, including absent
// declarations and overridden model levels. Supersets are allowed. It does not
// run policies, and never treats matching names alone as compatible authority.
func (e *Evaluator) CheckCatalog(catalog metadata.Catalog) error {
	if e == nil || catalog.Version != metadata.Version {
		return ErrCatalogMismatch
	}
	seen := make(map[Target]bool)
	if stop, err := e.checkCatalogCommands(seen, catalog.Commands); stop {
		return err
	}
	for _, query := range catalog.Queries {
		if !validType(query.ReadModel) || !validSegment(query.Name) {
			return ErrCatalogMismatch
		}
		if err := e.checkCatalogTarget(seen, Target{Kind: Query, Identity: query.Identity()}, query.Authorization, query.ReadModelAuthorization); err != nil {
			return err
		}
	}
	return nil
}

func (e *Evaluator) checkCatalogCommands(seen map[Target]bool, commands []metadata.Command) (bool, error) {
	for _, command := range commands {
		if !validType(command.Type) {
			// Stop even if the mismatch sentinel has been set to nil.
			return true, ErrCatalogMismatch
		}
		if err := e.checkCatalogTarget(seen, Target{Kind: Command, Identity: command.Type.Identity()}, command.Authorization); err != nil {
			return true, err
		}
	}
	return false, nil
}

func (e *Evaluator) checkCatalogTarget(seen map[Target]bool, target Target, levels ...*metadata.Authorization) error {
	if seen[target] {
		return ErrCatalogMismatch
	}
	seen[target] = true
	frozen, exists := e.sources[target]
	if !exists || len(frozen) != len(levels) {
		return ErrCatalogMismatch
	}
	for i, level := range levels {
		if !sameAuthorization(frozen[i], level) {
			return ErrCatalogMismatch
		}
	}
	return nil
}

// CheckDependencies checks effective policy manifests for the supplied catalog
// subset, after checking its frozen declarations. Overridden policies and other
// targets do not require dependencies for this pipeline. No policies or factories
// run. Missing/typed-nil catalogs fail only when applicable declared keys exist;
// manually captured dependencies remain the application's responsibility.
func (e *Evaluator) CheckDependencies(catalog metadata.Catalog, dependencies di.Catalog) error {
	if err := e.CheckCatalog(catalog); err != nil {
		return err
	}
	targets := make([]Target, 0, len(catalog.Commands)+len(catalog.Queries))
	for _, command := range catalog.Commands {
		targets = append(targets, Target{Kind: Command, Identity: command.Type.Identity()})
	}
	for _, query := range catalog.Queries {
		targets = append(targets, Target{Kind: Query, Identity: query.Identity()})
	}
	for _, target := range targets {
		if err := e.checkTargetDependencies(target, dependencies); err != nil {
			return err
		}
	}
	return nil
}

func (e *Evaluator) checkTargetDependencies(target Target, dependencies di.Catalog) error {
	for _, requirement := range e.declarations[target].requirements {
		for _, key := range requirement.registration.keys {
			if nilValue(dependencies) || !dependencies.Contains(key) {
				return configuration(target, key.String(), ErrInvalidConfiguration)
			}
		}
	}
	return nil
}

func cloneAuthorization(value *metadata.Authorization) *metadata.Authorization {
	if value == nil {
		return nil
	}
	copy := *value
	copy.Requirements = slices.Clone(value.Requirements)
	for i := range copy.Requirements {
		copy.Requirements[i].Roles = slices.Clone(copy.Requirements[i].Roles)
		copy.Requirements[i].AuthenticationSchemes = slices.Clone(copy.Requirements[i].AuthenticationSchemes)
	}
	return &copy
}

// Prepared captures a declaration and security metadata before dependencies run.
// Zero is invalid. It is not an authorization token; Evaluate is required for
// every operation, and Check must run again immediately before handler invocation.
type Prepared struct {
	evaluator        *Evaluator
	target           Target
	declaration      declaration
	principal        identity.Principal
	tenant           tenancy.ID
	principalPresent bool
	tenantPresent    bool
}

// Prepare captures metadata without invoking policies or constructing dependencies.
func (e *Evaluator) Prepare(ctx context.Context, target Target) (Prepared, error) {
	if ctx == nil {
		return Prepared{}, ErrNotPrepared
	}
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	if e == nil {
		return Prepared{}, ErrUnknownTarget
	}
	declaration, ok := e.declarations[target]
	if !ok {
		return Prepared{}, ErrUnknownTarget
	}
	principal, pp := identity.PrincipalFrom(ctx)
	tenant, tp := tenancy.TenantFrom(ctx)
	return Prepared{evaluator: e, target: target, declaration: declaration, principal: principal, tenant: tenant, principalPresent: pp, tenantPresent: tp}, nil
}

// Check verifies cancellation and unchanged principal/tenant, including presence.
// Receipt/correlation changes do not alter security ownership.
func (p Prepared) Check(ctx context.Context) error {
	if p.evaluator == nil || ctx == nil {
		return ErrNotPrepared
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	principal, pp := identity.PrincipalFrom(ctx)
	tenant, tp := tenancy.TenantFrom(ctx)
	presenceChanged := pp != p.principalPresent || tp != p.tenantPresent
	if presenceChanged || !p.principal.Equal(principal) || p.tenant != tenant {
		return ErrIdentityChanged
	}
	return nil
}

// Evaluate checks security metadata, roles, then direct policies in declaration
// order. A policy error returns a denied Decision plus its original error. Policy
// panics propagate to pipeline boundaries. Resource is borrowed, never retained.
// This API is container-neutral; it neither creates nor validates service scopes.
func (p Prepared) Evaluate(ctx context.Context, resource any) (Decision, error) {
	return p.evaluate(ctx, nil, resource)
}

// EvaluateScoped admits evaluation for the scope's lifetime. All authentication
// and role requirements run before any policy factory. Factories and policies
// receive only a non-closing view; panics become execution.PanicError. A scope
// grants no permission and decisions are never cached.
func (p Prepared) EvaluateScoped(ctx context.Context, scope *execution.Scope, resource any) (decision Decision, err error) {
	err = scope.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
		var evaluateErr error
		decision, evaluateErr = p.evaluate(ctx, view, resource)
		return evaluateErr
	})
	if err != nil {
		return Decision{}, err
	}
	return decision, nil
}

func (p Prepared) evaluate(ctx context.Context, scope *execution.Scope, resource any) (Decision, error) {
	if err := p.Check(ctx); err != nil {
		return Decision{}, err
	}
	declaration := p.declaration
	if declaration.public {
		return Allow(), nil
	}
	if !p.principal.IsAuthenticated() && !declaration.guest {
		return Deny("authentication required"), nil
	}
	if !satisfiesRoleRequirements(p.principal, declaration.requirements) {
		return Deny("role required"), nil
	}
	if scope == nil && requiresScope(declaration.requirements) {
		return Decision{}, ErrScopeRequired
	}
	return p.evaluatePolicies(ctx, scope, resource, declaration.requirements)
}

func satisfiesRoleRequirements(principal identity.Principal, requirements []requirement) bool {
	for _, requirement := range requirements {
		if len(requirement.roles) == 0 {
			continue
		}
		if !hasAnyRole(principal, requirement.roles) {
			return false
		}
	}
	return true
}

func hasAnyRole(principal identity.Principal, roles []string) bool {
	for _, role := range roles {
		if principal.HasRole(role) {
			return true
		}
	}
	return false
}

func requiresScope(requirements []requirement) bool {
	for _, requirement := range requirements {
		if requirement.registration.factory != nil {
			return true
		}
	}
	return false
}

func (p Prepared) evaluatePolicies(ctx context.Context, scope *execution.Scope, resource any, requirements []requirement) (Decision, error) {
	principal := p.principal
	if !principal.IsAuthenticated() {
		// Policies see a synthetic guest; Check still certifies the original caller.
		principal = identity.Principal{}
	}
	receivedAt, _ := execution.ReceivedAt(ctx)
	value := Context{Principal: principal, Tenant: p.tenant, Target: p.target, Resource: resource, ReceivedAt: receivedAt}
	for _, requirement := range requirements {
		if decision, stop, err := p.evaluateRequirement(ctx, scope, value, requirement.registration); stop {
			return decision, err
		}
	}
	if err := p.Check(ctx); err != nil {
		return Decision{}, err
	}
	return Allow(), nil
}

func (p Prepared) evaluateRequirement(ctx context.Context, scope *execution.Scope, value Context, registration registration) (Decision, bool, error) {
	if err := p.Check(ctx); err != nil {
		return Decision{}, true, err
	}
	if scope != nil {
		if err := scope.CheckContext(ctx); err != nil {
			return Decision{}, true, err
		}
	}
	policy, err := p.resolvePolicy(ctx, scope, registration)
	if err != nil {
		return Decision{}, true, err
	}
	if policy == nil {
		return Decision{}, false, nil
	}
	return p.authorizePolicy(ctx, scope, value, policy)
}

func (p Prepared) resolvePolicy(ctx context.Context, scope *execution.Scope, registration registration) (Policy, error) {
	policy := registration.policy
	if factory := registration.factory; factory != nil {
		var err error
		policy, err = factory(ctx, scope)
		if check := p.Check(ctx); check != nil {
			return nil, errors.Join(err, check)
		}
		if err != nil {
			return nil, err
		}
	}
	return policy, nil
}

func (p Prepared) authorizePolicy(ctx context.Context, scope *execution.Scope, value Context, policy Policy) (Decision, bool, error) {
	decision, err := policy.Authorize(ctx, value)
	if scope != nil {
		if check := scope.CheckContext(ctx); check != nil {
			return Decision{}, true, errors.Join(err, check)
		}
	}
	if check := p.Check(ctx); check != nil {
		if err == nil {
			return Decision{}, true, check
		}
		return Decision{}, true, errors.Join(err, check)
	}
	if err != nil {
		return Decision{}, true, err
	}
	if !decision.IsAllowed() {
		return decision, true, nil
	}
	return decision, false, nil
}

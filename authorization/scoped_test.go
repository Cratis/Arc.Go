// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authorization_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/metadata"
)

func TestScopedPoliciesAreLazyAndAllRolesPrecedeFactories(t *testing.T) {
	var registry authorization.Registry
	factory := registerObservedScopedPolicy(t, &registry)
	declaration := &metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Policy: "scoped"}, {Roles: []string{"Editor"}}}}
	e := build(t, &registry, catalog(declaration), authorization.Options{})
	if factory.calls != 0 {
		t.Fatal("factory ran in Build")
	}
	for _, roles := range [][]string{nil, {"Editor"}} {
		ctx := identity.WithPrincipal(t.Context(), identity.System(roles...))
		p := prepareScopedPolicyTest(t, ctx, e)
		scope := openScopedPolicyTestScope(t, ctx)
		decision, err := p.EvaluateScoped(ctx, scope, "input")
		if err != nil || decision.IsAllowed() != (len(roles) > 0) {
			t.Fatalf("decision = %v, %v", decision, err)
		}
		if len(roles) == 0 && factory.calls != 0 {
			t.Fatal("factory before role denial")
		}
		if len(roles) > 0 {
			assertScopedPolicyFactoryLifetime(t, ctx, factory.calls, factory.retained)
			assertScopedPolicyRequiresScope(t, ctx, p)
		}
		closeScopedPolicyTestScope(t, ctx, scope)
	}
}

type scopedPolicyFactoryObservation struct {
	calls    int
	retained *execution.Scope
}

func registerObservedScopedPolicy(t *testing.T, registry *authorization.Registry) *scopedPolicyFactoryObservation {
	t.Helper()
	observed := &scopedPolicyFactoryObservation{}
	err := authorization.RegisterPolicy(registry, "scoped", func(ctx context.Context, scope *execution.Scope) (authorization.PolicyFunc, error) {
		observed.calls++
		observed.retained = scope
		if !errors.Is(scope.Close(ctx), execution.ErrScopeView) {
			t.Error("owning policy scope")
		}
		return func(_ context.Context, value authorization.Context) (authorization.Decision, error) {
			if value.Resource != "input" {
				t.Error("missing resource")
			}
			return authorization.Allow(), nil
		}, nil
	}, authorization.PolicyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return observed
}

func assertScopedPolicyRequiresScope(t *testing.T, ctx context.Context, p authorization.Prepared) {
	t.Helper()
	if decision, err := p.Evaluate(ctx, nil); decision.IsAllowed() || !errors.Is(err, authorization.ErrScopeRequired) {
		t.Fatal("direct scoped policy silently skipped", err)
	}
}

func assertScopedPolicyFactoryLifetime(t *testing.T, ctx context.Context, calls int, retained *execution.Scope) {
	t.Helper()
	if calls != 1 || !errors.Is(retained.CheckContext(ctx), execution.ErrScopeExpired) {
		t.Fatal("factory lifetime")
	}
}

func TestScopedPolicyNilPanicFailureAndGuestOptIn(t *testing.T) {
	failure := errors.New("factory failed")
	for _, tc := range []struct {
		name    string
		factory authorization.Factory[authorization.Policy]
		want    error
	}{
		{"nil", func(context.Context, *execution.Scope) (authorization.Policy, error) {
			return authorization.PolicyFunc(nil), nil
		}, authorization.ErrInvalidConfiguration},
		{"error", func(context.Context, *execution.Scope) (authorization.Policy, error) { return nil, failure }, failure},
		{"panic", func(context.Context, *execution.Scope) (authorization.Policy, error) { panic("secret") }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registry authorization.Registry
			if err := authorization.RegisterPolicy(&registry, "p", tc.factory, authorization.PolicyOptions{EvaluatesAnonymous: true}); err != nil {
				t.Fatal(err)
			}
			e := build(t, &registry, catalog(&metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Policy: "p"}}}), authorization.Options{})
			ctx := t.Context()
			p := prepareScopedPolicyTest(t, ctx, e)
			scope := openScopedPolicyTestScope(t, ctx)
			d, err := p.EvaluateScoped(ctx, scope, nil)
			if d.IsAllowed() || err == nil {
				t.Fatal("failure allowed")
			}
			assertScopedPolicyFailureCause(t, err, tc.want)
			closeScopedPolicyTestScope(t, ctx, scope)
		})
	}
}

func assertScopedPolicyFailureCause(t *testing.T, err, want error) {
	t.Helper()
	if want != nil && !errors.Is(err, want) {
		t.Fatal(err)
	}
	if want == nil {
		var panicError *execution.PanicError
		if !errors.As(err, &panicError) {
			t.Fatal(err)
		}
	}
}

func prepareScopedPolicyTest(t *testing.T, ctx context.Context, e *authorization.Evaluator) authorization.Prepared {
	t.Helper()
	p, err := e.Prepare(ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func openScopedPolicyTestScope(t *testing.T, ctx context.Context) *execution.Scope {
	t.Helper()
	scope, err := execution.OpenScope(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func TestEvaluatorCatalogCompatibilityChecksFrozenContent(t *testing.T) {
	var registry authorization.Registry
	declaration := &metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Roles: []string{"Editor"}}}}
	c := catalog(declaration)
	e := build(t, &registry, c, authorization.Options{})
	if err := e.CheckCatalog(c); err != nil {
		t.Fatal(err)
	}
	if err := e.CheckCatalog(metadata.Catalog{Version: metadata.Version}); err != nil {
		t.Fatal("superset cannot serve empty subset", err)
	}
	declaration.Requirements[0].Roles[0] = "Reader"
	if !errors.Is(e.CheckCatalog(c), authorization.ErrCatalogMismatch) {
		t.Fatal("mutable declaration accepted")
	}
	c.Commands[0].Authorization = nil
	if !errors.Is(e.CheckCatalog(c), authorization.ErrCatalogMismatch) {
		t.Fatal("missing declaration accepted")
	}
	c.Commands[0].Type.Name = "Unknown"
	if !errors.Is(e.CheckCatalog(c), authorization.ErrCatalogMismatch) {
		t.Fatal("unknown target accepted")
	}
}

func TestScopedPoliciesRejectMismatchedScopeBeforeFactory(t *testing.T) {
	var registry authorization.Registry
	if err := authorization.RegisterPolicy(&registry, "p", func(context.Context, *execution.Scope) (authorization.Policy, error) {
		t.Fatal("factory invoked")
		return nil, nil
	}, authorization.PolicyOptions{EvaluatesAnonymous: true}); err != nil {
		t.Fatal(err)
	}
	e := build(t, &registry, catalog(&metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Policy: "p"}}}), authorization.Options{})
	ctx := t.Context()
	p := prepareScopedPolicyTest(t, ctx, e)
	scope := openScopedPolicyTestScope(t, identity.WithPrincipal(ctx, identity.Principal{}))
	if _, err := p.EvaluateScoped(ctx, scope, nil); !errors.Is(err, execution.ErrIdentityChanged) {
		t.Fatal(err)
	}
	closeScopedPolicyTestScope(t, ctx, scope)
}

func closeScopedPolicyTestScope(t *testing.T, ctx context.Context, scope *execution.Scope) {
	t.Helper()
	if err := scope.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

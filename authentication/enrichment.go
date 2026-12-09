// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authentication

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"

	"github.com/cratis/arc.go/identity"
)

// ClaimsTransformation enriches the authenticated principal before anything uses it.
//
// A Handler says who the caller is: the first handler that recognizes the request decides, and handlers do not
// combine. A ClaimsTransformation is what the application adds on top of that, whichever handler authenticated the
// caller: the roles it keeps in its own store, a tenant, a claim derived from another. It is the counterpart of
// ASP.NET Core's IClaimsTransformation and of the claims transformation of Arc for .NET, TypeScript, Python, Kotlin
// and Elixir.
//
// Transformations run once per request after a Handler authenticated the caller, in order, each receiving what the
// one before returned. They never run for an anonymous caller or after a failed authentication. RolesProvider values
// run after them.
//
// Return Refuse(reason) when the principal cannot be completed: the request is refused as not authenticated (401)
// and the reason is logged, so a caller never continues with fewer roles than they have. A principal that is not
// authenticated is refused the same way. Any other error is a host failure (500). Nothing a transformation returns is
// cached; the source it reads decides how fresh its answer is.
type ClaimsTransformation interface {
	Transform(context.Context, *http.Request, identity.Principal) (identity.Principal, error)
}

// ClaimsTransformationFunc adapts a function to ClaimsTransformation.
type ClaimsTransformationFunc func(context.Context, *http.Request, identity.Principal) (identity.Principal, error)

// Transform calls f.
func (f ClaimsTransformationFunc) Transform(ctx context.Context, request *http.Request, principal identity.Principal) (identity.Principal, error) {
	return f(ctx, request, principal)
}

// RolesProvider supplies the roles of an authenticated principal from the application's own source.
//
// The credential says who the caller is and may carry roles of its own. The roles an application actually grants are
// its own business: a membership, an access projection, a directory. A RolesProvider returns them, and Arc adds them
// to the roles the principal already has, without duplicates. Nothing the credential said is removed.
//
// A RolesProvider is a claims transformation that only adds roles, so it runs at the same moments. Providers run in
// order, after the transformations, each seeing the roles the ones before added. Return Refuse(reason) when the roles
// cannot be determined; any other error is a host failure (500).
type RolesProvider interface {
	Roles(context.Context, *http.Request, identity.Principal) ([]string, error)
}

// RolesProviderFunc adapts a function to RolesProvider.
type RolesProviderFunc func(context.Context, *http.Request, identity.Principal) ([]string, error)

// Roles calls f.
func (f RolesProviderFunc) Roles(ctx context.Context, request *http.Request, principal identity.Principal) ([]string, error) {
	return f(ctx, request, principal)
}

// Refuse reports that a ClaimsTransformation or RolesProvider could not complete the principal. The request is
// refused as not authenticated and reason is logged; it is never sent to the caller.
func Refuse(reason string) error { return &Failure{reason: reason} }

// Enrichment holds what runs after authentication.
type Enrichment struct {
	// Transformations run first, in order.
	Transformations []ClaimsTransformation
	// RolesProviders run after the transformations, in order.
	RolesProviders []RolesProvider
	// Report is told why a step refused the request, so the host can log it.
	Report func(context.Context, string)
}

func (e Enrichment) empty() bool { return len(e.Transformations) == 0 && len(e.RolesProviders) == 0 }

// WithEnrichment returns a chain that also applies e to the principal a handler authenticates.
func (c *Chain) WithEnrichment(e Enrichment) (*Chain, error) {
	if c == nil {
		return nil, ErrInvalidRequest
	}
	for _, transformation := range e.Transformations {
		if nilInterface(transformation) {
			return nil, ErrInvalidHandler
		}
	}
	for _, provider := range e.RolesProviders {
		if nilInterface(provider) {
			return nil, ErrInvalidHandler
		}
	}
	e.Transformations = slices.Clone(e.Transformations)
	e.RolesProviders = slices.Clone(e.RolesProviders)
	return &Chain{handlers: c.handlers, enrichment: e}, nil
}

func (c *Chain) enrich(ctx context.Context, request *http.Request, principal identity.Principal) (Result, error) {
	for _, transformation := range c.enrichment.Transformations {
		next, err := transformation.Transform(ctx, request, principal)
		if result, done, err := c.outcome(ctx, err); done {
			return result, err
		}
		if !next.IsAuthenticated() {
			return c.refused(ctx, "claims transformation returned a principal that is not authenticated"), nil
		}
		principal = next
	}
	for _, provider := range c.enrichment.RolesProviders {
		roles, err := provider.Roles(ctx, request, principal)
		if result, done, err := c.outcome(ctx, err); done {
			return result, err
		}
		merged := slices.Clone(principal.Roles())
		for _, role := range roles {
			if !slices.Contains(merged, role) {
				merged = append(merged, role)
			}
		}
		principal = identity.NewPrincipal(identity.PrincipalData{
			ID: principal.ID(), Name: principal.Name(), AuthenticationType: principal.AuthenticationType(),
			Roles: merged, Claims: principal.Claims(),
		})
	}
	return Authenticated(principal)
}

// outcome turns a step's error into a result: a refusal is a failed authentication, anything else is the error.
func (c *Chain) outcome(ctx context.Context, err error) (Result, bool, error) {
	if err == nil {
		return Result{}, false, nil
	}
	var failure *Failure
	if errors.As(err, &failure) {
		return c.refused(ctx, failure.reason), true, nil
	}
	return Result{}, true, err
}

func (c *Chain) refused(ctx context.Context, reason string) Result {
	if c.enrichment.Report != nil {
		c.enrichment.Report(ctx, reason)
	}
	return Failed(reason)
}

func nilInterface(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"net/http"

	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/tenancy"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

// UsersProvider supplies display-only development users in provider order.
type UsersProvider interface {
	ProvideUsers(context.Context) ([]identity.User, error)
}

// TenantsProvider supplies display-only development tenants in provider order.
type TenantsProvider interface {
	ProvideTenants(context.Context) ([]tenancy.Tenant, error)
}

type listProvider[T any] struct {
	name    string
	factory Factory[T]
	keys    []di.Key
}

// AddUsersProvider registers a lazy resource-scoped discovery provider.
func (b *Builder) AddUsersProvider(name string, factory Factory[UsersProvider], keys ...di.Key) error {
	return addListProvider(b.attempted, &b.users, listProvider[UsersProvider]{name, factory, keys})
}

// AddTenantsProvider registers a lazy resource-scoped discovery provider.
func (b *Builder) AddTenantsProvider(name string, factory Factory[TenantsProvider], keys ...di.Key) error {
	return addListProvider(b.attempted, &b.tenants, listProvider[TenantsProvider]{name, factory, keys})
}

func addListProvider[P any](frozen bool, providers *[]listProvider[P], registration listProvider[P]) error {
	if frozen {
		return ErrFrozen
	}
	if !providerName(registration.name) || registration.factory == nil {
		return ErrInvalidOptions
	}
	for _, p := range *providers {
		if p.name == registration.name {
			return ErrInvalidOptions
		}
	}
	registration.keys = append([]di.Key(nil), registration.keys...)
	*providers = append(*providers, registration)
	return nil
}

func (a *Application) discoveryEndpoint(w http.ResponseWriter, r *http.Request) {
	if !a.admitDiscovery(w, r) {
		return
	}
	if body, ok := a.catalogJSON[r.URL.Path]; ok {
		a.publish(w, r, 200, body)
		return
	}
	value, found, err := a.discoveryValue(r)
	if !found {
		w.WriteHeader(404)
		return
	}
	if err != nil {
		a.hostFailure(r.Context(), "Discovery provider failed", err)
		w.WriteHeader(500)
		return
	}
	a.publish(w, r, 200, value)
}

func (a *Application) admitDiscovery(w http.ResponseWriter, r *http.Request) bool {
	principal, _ := identity.PrincipalFrom(r.Context())
	if a.discovery != discoveryAuthenticated {
		return true
	}
	if !principal.IsAuthenticated() {
		w.WriteHeader(401)
		return false
	}
	roles := a.options.Introspection.Roles
	if len(roles) > 0 && !hasDiscoveryRole(principal, roles) {
		w.WriteHeader(403)
		return false
	}
	return true
}

func hasDiscoveryRole(principal identity.Principal, roles []string) bool {
	for _, role := range roles {
		if principal.HasRole(role) {
			return true
		}
	}
	return false
}

func (a *Application) discoveryValue(r *http.Request) (any, bool, error) {
	switch r.URL.Path {
	case "/.cratis/users":
		value, err := discoverList(a, r.Context(), a.users, UsersProvider.ProvideUsers)
		return value, true, err
	case "/.cratis/tenants":
		value, err := discoverList(a, r.Context(), a.tenants, TenantsProvider.ProvideTenants)
		return value, true, err
	case rehearsalsPath:
		value, err := a.discoverRehearsals(r)
		return value, true, err
	case availability.ModelPath:
		if a.availability != nil {
			return a.availability.Model(r.Context()), true, nil
		}
	}
	return nil, false, nil
}

func (a *Application) discoverRehearsals(r *http.Request) (any, error) {
	var value any
	principal, _ := identity.PrincipalFrom(r.Context())
	err := boundary.Call(r.Context(), func(ctx context.Context) error {
		models, err := a.resolver.Models(ctx, principal)
		value = models
		return err
	})
	return value, err
}

func discoverList[P, T any](a *Application, ctx context.Context, providers []listProvider[P], provide func(P, context.Context) ([]T, error)) (any, error) {
	if len(providers) == 0 {
		return []T{}, nil
	}
	return a.withResources(ctx, func(ctx context.Context, s *execution.Scope) (any, error) {
		list := []T{}
		for _, p := range providers {
			provider, err := p.factory(ctx, s)
			if err != nil {
				return nil, err
			}
			if nilValue(provider) {
				return nil, ErrInvalidOptions
			}
			entries, err := provide(provider, ctx)
			if err != nil {
				return nil, err
			}
			list = append(list, entries...)
		}
		return list, nil
	})
}

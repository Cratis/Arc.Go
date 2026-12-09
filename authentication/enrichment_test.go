// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authentication_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/identity"
)

func viewer() identity.Principal {
	return identity.NewPrincipal(identity.PrincipalData{
		ID: "ada", Name: "Ada", AuthenticationType: "test", Roles: []string{"Viewer"},
		Claims: []identity.Claim{{Type: "tenant", Value: "north"}},
	})
}

func authenticatedAs(principal identity.Principal) authentication.Handler {
	return authentication.HandlerFunc(func(context.Context, *http.Request) (authentication.Result, error) {
		return authentication.Authenticated(principal)
	})
}

func enriched(t *testing.T, handler authentication.Handler, e authentication.Enrichment) *authentication.Chain {
	t.Helper()
	chain, err := authentication.New(handler)
	if err != nil {
		t.Fatal(err)
	}
	chain, err = chain.WithEnrichment(e)
	if err != nil {
		t.Fatal(err)
	}
	return chain
}

func authenticate(t *testing.T, chain *authentication.Chain) (authentication.Result, error) {
	t.Helper()
	return chain.Authenticate(t.Context(), httptest.NewRequest("GET", "/", nil))
}

func rolesOf(t *testing.T, result authentication.Result) []string {
	t.Helper()
	principal, ok := result.Principal()
	if !ok {
		t.Fatal("expected an authenticated principal")
	}
	return principal.Roles()
}

func TestProviderRolesAreAddedWithoutDuplicates(t *testing.T) {
	chain := enriched(t, authenticatedAs(viewer()), authentication.Enrichment{RolesProviders: []authentication.RolesProvider{
		authentication.RolesProviderFunc(func(context.Context, *http.Request, identity.Principal) ([]string, error) {
			return []string{"Editor", "Viewer"}, nil
		}),
	}})
	result, err := authenticate(t, chain)
	if err != nil {
		t.Fatal(err)
	}
	if got := rolesOf(t, result); !slices.Equal(got, []string{"Viewer", "Editor"}) {
		t.Fatal(got)
	}
	principal, _ := result.Principal()
	if value, ok := principal.Claim("tenant"); !ok || value != "north" {
		t.Fatal("the claims must be kept")
	}
}

func TestTransformationsRunInOrderThenProviders(t *testing.T) {
	var seen [][]string
	chain := enriched(t, authenticatedAs(viewer()), authentication.Enrichment{
		Transformations: []authentication.ClaimsTransformation{
			authentication.ClaimsTransformationFunc(func(_ context.Context, _ *http.Request, p identity.Principal) (identity.Principal, error) {
				return identity.NewPrincipal(identity.PrincipalData{ID: p.ID(), Name: p.Name(), AuthenticationType: p.AuthenticationType(), Roles: append(p.Roles(), "FromTransformation")}), nil
			}),
		},
		RolesProviders: []authentication.RolesProvider{
			authentication.RolesProviderFunc(func(_ context.Context, _ *http.Request, p identity.Principal) ([]string, error) {
				seen = append(seen, p.Roles())
				return []string{"Editor"}, nil
			}),
			authentication.RolesProviderFunc(func(_ context.Context, _ *http.Request, p identity.Principal) ([]string, error) {
				seen = append(seen, p.Roles())
				return []string{"Admin"}, nil
			}),
		},
	})
	result, err := authenticate(t, chain)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen[0], []string{"Viewer", "FromTransformation"}) || !slices.Equal(seen[1], []string{"Viewer", "FromTransformation", "Editor"}) {
		t.Fatal(seen)
	}
	if got := rolesOf(t, result); !slices.Equal(got, []string{"Viewer", "FromTransformation", "Editor", "Admin"}) {
		t.Fatal(got)
	}
}

func TestRefusalFailsAuthenticationAndIsReported(t *testing.T) {
	cases := map[string]authentication.Enrichment{
		"transformation": {Transformations: []authentication.ClaimsTransformation{
			authentication.ClaimsTransformationFunc(func(context.Context, *http.Request, identity.Principal) (identity.Principal, error) {
				return identity.Principal{}, authentication.Refuse("directory unavailable")
			}),
		}},
		"provider": {RolesProviders: []authentication.RolesProvider{
			authentication.RolesProviderFunc(func(context.Context, *http.Request, identity.Principal) ([]string, error) {
				return nil, authentication.Refuse("directory unavailable")
			}),
		}},
		"unauthenticated principal": {Transformations: []authentication.ClaimsTransformation{
			authentication.ClaimsTransformationFunc(func(context.Context, *http.Request, identity.Principal) (identity.Principal, error) {
				return identity.Principal{}, nil
			}),
		}},
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			var reported string
			e.Report = func(_ context.Context, reason string) { reported = reason }
			result, err := authenticate(t, enriched(t, authenticatedAs(viewer()), e))
			if err != nil || result.Failure() == nil {
				t.Fatal("a step that cannot complete the principal must fail authentication", err)
			}
			if _, ok := result.Principal(); ok {
				t.Fatal("must not continue with a principal")
			}
			if reported == "" {
				t.Fatal("the reason must be reported")
			}
		})
	}
}

func TestAnotherErrorIsAHostFailure(t *testing.T) {
	boom := errors.New("boom")
	chain := enriched(t, authenticatedAs(viewer()), authentication.Enrichment{RolesProviders: []authentication.RolesProvider{
		authentication.RolesProviderFunc(func(context.Context, *http.Request, identity.Principal) ([]string, error) { return nil, boom }),
	}})
	if _, err := authenticate(t, chain); !errors.Is(err, boom) {
		t.Fatal(err)
	}
}

func TestNothingRunsForAnAnonymousCaller(t *testing.T) {
	called := false
	anonymous := authentication.HandlerFunc(func(context.Context, *http.Request) (authentication.Result, error) {
		return authentication.Anonymous(), nil
	})
	chain := enriched(t, anonymous, authentication.Enrichment{
		Transformations: []authentication.ClaimsTransformation{authentication.ClaimsTransformationFunc(func(_ context.Context, _ *http.Request, p identity.Principal) (identity.Principal, error) {
			called = true
			return p, nil
		})},
		RolesProviders: []authentication.RolesProvider{authentication.RolesProviderFunc(func(context.Context, *http.Request, identity.Principal) ([]string, error) {
			called = true
			return nil, nil
		})},
	})
	result, err := authenticate(t, chain)
	if err != nil || called || result.Failure() != nil {
		t.Fatal(err, called)
	}
	if _, ok := result.Principal(); ok {
		t.Fatal("must stay anonymous")
	}
}

func TestNilStepsAreRejected(t *testing.T) {
	chain, _ := authentication.New()
	var provider *nilProvider
	if _, err := chain.WithEnrichment(authentication.Enrichment{RolesProviders: []authentication.RolesProvider{provider}}); !errors.Is(err, authentication.ErrInvalidHandler) {
		t.Fatal(err)
	}
}

type nilProvider struct{}

func (*nilProvider) Roles(context.Context, *http.Request, identity.Principal) ([]string, error) {
	return nil, nil
}

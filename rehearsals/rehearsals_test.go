// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/rehearsals"
)

func TestValidName(t *testing.T) {
	for value, valid := range map[string]bool{
		"Staging": true, "a": true, "Partner-Test-2": true, "A" + strings.Repeat("b", 31): true,
		"": false, "1Staging": false, "-Staging": false, "A" + strings.Repeat("b", 32): false,
		"Production": false, "production": false, "MAIN": false, "Sta ging": false, "Ståging": false, "Staging\n": false,
	} {
		if rehearsals.ValidName(value) != valid {
			t.Errorf("%q: want %v", value, valid)
		}
	}
	if _, err := rehearsals.ParseName("Main"); !errors.Is(err, rehearsals.ErrInvalidName) {
		t.Fatal(err)
	}
	if name := rehearsals.Name("Staging"); name.PhysicalName() != "staging" || !name.Matches("STAGING") {
		t.Fatal(name)
	}
}

func TestSetRefusesInvalidAndDuplicateNamesAndNormalizesPresets(t *testing.T) {
	assertInvalidRehearsalDefinitions(t)
	set, err := rehearsals.NewSet(
		rehearsals.Definition{Name: "Trial", Grants: []string{" Preview ", "", "Preview"}, Suspends: []string{"/Payments/Settlement/", "Payments/Settlement", " "}},
		rehearsals.Definition{Name: "Staging", Description: "Against partners' test systems"},
	)
	if err != nil {
		t.Fatal(err)
	}
	trial, ok := set.Lookup("TRIAL")
	switch {
	case !ok, !slices.Equal(trial.Grants, []string{"Preview"}), !slices.Equal(trial.Suspends, []string{"Payments/Settlement"}):
		t.Fatal(trial)
	}
	all := set.All()
	switch {
	case len(all) != 2, all[0].Name != "Staging", all[1].Name != "Trial":
		t.Fatal(all)
	}
	switch model := all[0].Model(rehearsals.AccessNotAvailable); {
	case model.Name != "Staging", model.Grants == nil, model.Suspends == nil, model.Access != rehearsals.AccessNotAvailable:
		t.Fatal(model)
	}
	var none *rehearsals.Set
	if none.Len() != 0 || len(none.All()) != 0 {
		t.Fatal("a nil set declares nothing")
	}
}

func assertInvalidRehearsalDefinitions(t *testing.T) {
	t.Helper()
	if _, err := rehearsals.NewSet(rehearsals.Definition{Name: "Production"}); !errors.Is(err, rehearsals.ErrInvalidName) {
		t.Fatal(err)
	}
	if _, err := rehearsals.NewSet(rehearsals.Definition{Name: "Staging"}, rehearsals.Definition{Name: "staging"}); !errors.Is(err, rehearsals.ErrDuplicate) {
		t.Fatal(err)
	}
	for _, invalid := range []rehearsals.Definition{
		{Name: "Staging", Overrides: rehearsals.Overrides{Permission: rehearsals.PermissionWiden + 1}},
		{Name: "Staging", Access: rehearsals.Gates{Authorize: " Testers"}},
		{Name: "Staging", Overrides: rehearsals.Overrides{Permission: rehearsals.PermissionNarrow, Gates: rehearsals.Gates{Authorize: "Testers "}}},
	} {
		if _, err := rehearsals.NewSet(invalid); !errors.Is(err, rehearsals.ErrInvalidDefinition) {
			t.Fatal(invalid, err)
		}
	}
}

// audiences stands in for the availability engine: a gate names a role the caller must hold.
// It fails when asked inside a rehearsal, since gates are evaluated as in production.
type audiences struct{ err error }

func (a audiences) AvailableTo(ctx context.Context, principal identity.Principal, gates []rehearsals.AvailabilityGate) (bool, error) {
	if a.err != nil {
		return false, a.err
	}
	if !rehearsals.FromContext(ctx).IsProduction() {
		return false, errors.New("the gates must be evaluated as in production")
	}
	for _, gate := range gates {
		if !principal.HasRole(gate.(string)) {
			return false, nil
		}
	}
	return true, nil
}

// roles stands in for the registered policies: a policy names a role the caller must hold.
type roles struct{}

func (roles) Authorized(ctx context.Context, principal identity.Principal, policy string, rehearsal rehearsals.Definition) (bool, error) {
	if !rehearsals.FromContext(ctx).IsProduction() || rehearsal.Name == "" {
		return false, errors.New("the policy must see the rehearsal from production")
	}
	return principal.HasRole(policy), nil
}

func gatedSet(t *testing.T) *rehearsals.Set {
	t.Helper()
	set, err := rehearsals.NewSet(
		rehearsals.Definition{Name: "Staging",
			Access:    rehearsals.Gates{Available: []rehearsals.AvailabilityGate{"Rehearsers"}, Authorize: "Testers"},
			Overrides: rehearsals.Overrides{Permission: rehearsals.PermissionNarrow, Gates: rehearsals.Gates{Authorize: "Testers"}}},
		rehearsals.Definition{Name: "Open", Access: rehearsals.Gates{Authorize: "Testers"}},
		rehearsals.Definition{Name: "Trial"},
	)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func principal(id string, roles ...string) identity.Principal {
	return identity.NewPrincipal(identity.PrincipalData{ID: id, AuthenticationType: "test", Roles: roles})
}

func TestResolveFollowsTheTrustRules(t *testing.T) {
	set := gatedSet(t)
	both := principal("ada", "Rehearsers", "Testers")
	audience := principal("bob", "Rehearsers")
	tester := principal("eve", "Testers")
	open := rehearsals.SwitchingOptions{AllowRehearsalSwitching: true}
	gates := rehearsals.GatesPolicy{Availability: audiences{}, Authorizer: roles{}}
	headers := func(pairs ...string) http.Header {
		header := http.Header{}
		for i := 0; i < len(pairs); i += 2 {
			header.Add(pairs[i], pairs[i+1])
		}
		return header
	}
	cases := []struct {
		name        string
		resolver    rehearsals.Resolver
		header      http.Header
		principal   identity.Principal
		refusal     rehearsals.Refusal
		rehearsal   rehearsals.Name
		overrides   string
		permission  rehearsals.Permission
		trust       rehearsals.Trust
		dropped     bool
		nonDefaults bool
	}{
		{name: "nothing asked is production", resolver: rehearsals.Resolver{Rehearsals: set}, header: headers()},
		{name: "a malformed name is refused", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.Header, "Staging!"), refusal: rehearsals.Malformed},
		{name: "a header sent twice is refused", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.Header, "Staging", "X-Cratis-Rehearsal", "Staging"), refusal: rehearsals.Malformed},
		{name: "Development accepts the headers with widen", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.Header, "trial", rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.AQ"),
			rehearsal: "Trial", overrides: "v1.0123456789abcdef.AQ", permission: rehearsals.PermissionWiden, trust: rehearsals.TrustDevelopment, nonDefaults: true},
		{name: "Development refuses an undeclared rehearsal", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.Header, "Elsewhere"), refusal: rehearsals.Undeclared},
		{name: "an undeclared rehearsal is refused", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: gates}, header: headers(rehearsals.Header, "Elsewhere"), principal: both, refusal: rehearsals.Undeclared},
		{name: "a closed application lock refuses", resolver: rehearsals.Resolver{Rehearsals: set, Policy: gates}, header: headers(rehearsals.Header, "Staging"), principal: both, refusal: rehearsals.SwitchingNotAllowed},
		{name: "an anonymous caller is forbidden", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: gates}, header: headers(rehearsals.Header, "Staging"), refusal: rehearsals.NotPermitted},
		{name: "a caller without the audience is refused as not available", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: gates}, header: headers(rehearsals.Header, "Staging"), principal: tester, refusal: rehearsals.NotAvailable},
		{name: "a caller failing the policy is forbidden", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: gates}, header: headers(rehearsals.Header, "Staging"), principal: audience, refusal: rehearsals.NotPermitted},
		{name: "a rehearsal without gates is forbidden", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: gates}, header: headers(rehearsals.Header, "Trial"), principal: both, refusal: rehearsals.NotPermitted},
		{name: "the default policy without engines lets nobody in", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open}, header: headers(rehearsals.Header, "Staging"), principal: both, refusal: rehearsals.NotAvailable},
		{name: "a caller passing the gates works in the rehearsal and overrides as declared", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: gates}, header: headers(rehearsals.Header, "Staging", rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.Ag"), principal: both,
			rehearsal: "Staging", overrides: "v1.0123456789abcdef.Ag", permission: rehearsals.PermissionNarrow, trust: rehearsals.TrustPolicy, nonDefaults: true},
		{name: "a policy alone decides", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: gates}, header: headers(rehearsals.Header, "Open", rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.Ag"), principal: tester,
			rehearsal: "Open", trust: rehearsals.TrustPolicy, dropped: true, nonDefaults: true},
		{name: "overrides in production are dropped", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: gates}, header: headers(rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.Ag"), principal: both, dropped: true},
		{name: "overrides sent twice are dropped", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.AvailabilityOverridesHeader, "a", rehearsals.AvailabilityOverridesHeader, "b"),
			permission: rehearsals.PermissionWiden, trust: rehearsals.TrustDevelopment, dropped: true},
		{name: "the branch header is never read", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.BranchHeader, "Staging"),
			permission: rehearsals.PermissionWiden, trust: rehearsals.TrustDevelopment},
		{name: "a forwarded permission is never read", resolver: rehearsals.Resolver{Rehearsals: set}, header: headers(rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.AQ", rehearsals.AvailabilityOverridePermissionHeader, "widen"),
			dropped: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Elsewhere"}})
			resolution, err := c.resolver.Resolve(ctx, c.header, c.principal)
			if err != nil {
				t.Fatal(err)
			}
			got := resolution.Context
			switch {
			case resolution.Refusal != c.refusal, got.Name() != c.rehearsal, got.AvailabilityOverrides != c.overrides, got.OverridePermission != c.permission, got.Trust != c.trust, resolution.OverridesDropped != c.dropped, got.IsNonDefault() != c.nonDefaults:
				t.Fatalf("%+v", resolution)
			}
		})
	}
	failing := rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: rehearsals.GatesPolicy{Availability: audiences{err: errors.New("the audience store is down")}, Authorizer: roles{}}}
	if _, err := failing.Resolve(t.Context(), headers(rehearsals.Header, "Staging"), both); err == nil {
		t.Fatal("a failing policy must fail the request, not refuse it")
	}
}

func TestRefusalsHaveDistinctWireForms(t *testing.T) {
	for refusal, wire := range map[rehearsals.Refusal]string{
		rehearsals.Accepted: "", rehearsals.Malformed: "undeclared", rehearsals.Undeclared: "undeclared", rehearsals.SwitchingNotAllowed: "switching-not-allowed",
		rehearsals.NotPermitted: "forbidden", rehearsals.NotAvailable: "not-available",
	} {
		if refusal.Wire() != wire {
			t.Fatal(refusal, refusal.Wire())
		}
	}
	for _, access := range []rehearsals.Access{rehearsals.AccessSelectable, rehearsals.AccessNotAvailable, rehearsals.AccessForbidden} {
		text, _ := access.MarshalText()
		var parsed rehearsals.Access
		if err := parsed.UnmarshalText(text); err != nil || parsed != access {
			t.Fatal(access, string(text), err)
		}
	}
}

func TestSelectableModelsAndSwitchingStatus(t *testing.T) {
	set := gatedSet(t)
	both := principal("ada", "Rehearsers", "Testers")
	tester := principal("eve", "Testers")
	audience := principal("bob", "Rehearsers")
	resolver := rehearsals.Resolver{Rehearsals: set, Switching: rehearsals.SwitchingOptions{AllowRehearsalSwitching: true}, Policy: rehearsals.GatesPolicy{Availability: audiences{}, Authorizer: roles{}}}
	assertSelectableRehearsals(t, resolver, rehearsalSelectionCallers{both: both, tester: tester, audience: audience})
	models, err := resolver.Models(t.Context(), tester)
	switch {
	case err != nil, len(models) != 3, models[0].Access != rehearsals.AccessSelectable, models[1].Name != "Staging", models[1].Access != rehearsals.AccessNotAvailable, models[2].Access != rehearsals.AccessForbidden:
		t.Fatal(models, err)
	}
	closed := rehearsals.Resolver{Rehearsals: set, Policy: rehearsals.GatesPolicy{Availability: audiences{}, Authorizer: roles{}}}
	if models, _ = closed.Models(t.Context(), both); models[1].Access != rehearsals.AccessForbidden {
		t.Fatal("a closed application lock is forbidden: the application owner opens it", models)
	}

	assertRehearsalSwitchingStatus(t, resolver, both, audience)
}

type rehearsalSelectionCallers struct {
	both, tester, audience identity.Principal
}

func assertSelectableRehearsals(t *testing.T, resolver rehearsals.Resolver, callers rehearsalSelectionCallers) {
	t.Helper()
	selectable, err := resolver.Selectable(t.Context(), callers.both, "staging")
	switch {
	case err != nil, !slices.Equal(selectable.Rehearsals, []string{"Open", "Staging"}), selectable.OverridePermission != "narrow", selectable.Refusal != "":
		t.Fatal(selectable, err)
	}
	for requested, want := range map[string]rehearsals.SelectableRehearsals{
		"":          {Rehearsals: []string{"Open"}, OverridePermission: "none"},
		"Staging":   {Rehearsals: []string{"Open"}, OverridePermission: "none", Refusal: "not-available"},
		"Open":      {Rehearsals: []string{"Open"}, OverridePermission: "none"},
		"Elsewhere": {Rehearsals: []string{"Open"}, OverridePermission: "none", Refusal: "undeclared"},
		"<forged>":  {Rehearsals: []string{"Open"}, OverridePermission: "none", Refusal: "undeclared"},
	} {
		switch got, err := resolver.Selectable(t.Context(), callers.tester, requested); {
		case err != nil, !slices.Equal(got.Rehearsals, want.Rehearsals), got.OverridePermission != want.OverridePermission, got.Refusal != want.Refusal:
			t.Fatal(requested, got, err)
		}
	}
	switch got, _ := resolver.Selectable(t.Context(), callers.audience, "Staging"); {
	case got.Refusal != "forbidden", len(got.Rehearsals) != 0, got.Rehearsals == nil:
		t.Fatal(got)
	}
	closed := rehearsals.Resolver{Rehearsals: resolver.Rehearsals, Policy: rehearsals.GatesPolicy{Availability: audiences{}, Authorizer: roles{}}}
	if got, _ := closed.Selectable(t.Context(), callers.both, "Staging"); got.Refusal != "switching-not-allowed" || len(got.Rehearsals) != 0 {
		t.Fatal(got)
	}
}

func assertRehearsalSwitchingStatus(t *testing.T, resolver rehearsals.Resolver, both, audience identity.Principal) {
	t.Helper()
	staging, _ := resolver.Rehearsals.Lookup("Staging")
	status, _ := resolver.Describe(t.Context(), both, rehearsals.Context{Rehearsal: staging, OverridePermission: rehearsals.PermissionNarrow})
	if status != (rehearsals.SwitchingStatus{Tenant: "fixed", Rehearsal: "selectable", User: "fixed", Overrides: "narrow"}) {
		t.Fatal(status)
	}
	if status, _ = resolver.Describe(t.Context(), both, rehearsals.Context{}); status.Overrides != "none" {
		t.Fatal("production runs as declared outside Development", status)
	}
	if status, _ = resolver.Describe(t.Context(), audience, rehearsals.Context{}); status.Rehearsal != "not-allowed" {
		t.Fatal(status)
	}
	development := rehearsals.Resolver{Rehearsals: resolver.Rehearsals, Development: true}
	if status, _ = development.Describe(t.Context(), identity.Principal{}, rehearsals.Context{}); status != (rehearsals.SwitchingStatus{Tenant: "selectable", Rehearsal: "selectable", User: "selectable", Overrides: "widen"}) {
		t.Fatal(status)
	}
	if got, _ := development.Selectable(t.Context(), identity.Principal{}, "Trial"); len(got.Rehearsals) != 3 || got.OverridePermission != "widen" {
		t.Fatal("Development is open", got)
	}
	if status, _ = (rehearsals.Resolver{Switching: rehearsals.SwitchingOptions{AllowTenantSwitching: true}}).Describe(t.Context(), both, rehearsals.Context{}); status != (rehearsals.SwitchingStatus{Tenant: "selectable", Rehearsal: "fixed", User: "fixed", Overrides: "none"}) {
		t.Fatal(status)
	}
}

func TestEnterRunsWorkInADeclaredRehearsal(t *testing.T) {
	set, err := rehearsals.NewSet(rehearsals.Definition{Name: "Staging", Grants: []string{"Preview"}})
	if err != nil {
		t.Fatal(err)
	}
	if rehearsals.FromContext(t.Context()).IsNonDefault() {
		t.Fatal("work without a rehearsal runs in production")
	}
	ctx, err := set.Enter(t.Context(), "staging")
	if err != nil {
		t.Fatal(err)
	}
	switch current := rehearsals.FromContext(ctx); {
	case current.Name() != "Staging", current.Trust != rehearsals.TrustScope, !slices.Equal(current.Rehearsal.Grants, []string{"Preview"}):
		t.Fatal(current)
	}
	if _, err := set.Enter(t.Context(), "Trial"); !errors.Is(err, rehearsals.ErrUndeclared) {
		t.Fatal(err)
	}
}

func TestPermissionWireForm(t *testing.T) {
	for _, permission := range []rehearsals.Permission{rehearsals.PermissionNone, rehearsals.PermissionNarrow, rehearsals.PermissionWiden} {
		text, _ := permission.MarshalText()
		var parsed rehearsals.Permission
		if err := parsed.UnmarshalText(text); err != nil || parsed != permission {
			t.Fatal(permission, string(text), err)
		}
	}
	var parsed rehearsals.Permission
	if err := parsed.UnmarshalText([]byte("Widen")); err == nil {
		t.Fatal("the wire form is lowercase")
	}
}

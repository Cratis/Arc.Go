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
	if _, err := rehearsals.NewSet(rehearsals.Definition{Name: "Production"}); !errors.Is(err, rehearsals.ErrInvalidName) {
		t.Fatal(err)
	}
	if _, err := rehearsals.NewSet(rehearsals.Definition{Name: "Staging"}, rehearsals.Definition{Name: "staging"}); !errors.Is(err, rehearsals.ErrDuplicate) {
		t.Fatal(err)
	}
	set, err := rehearsals.NewSet(
		rehearsals.Definition{Name: "Trial", Grants: []string{" Preview ", "", "Preview"}, Suspends: []string{"/Payments/Settlement/", "Payments/Settlement", " "}},
		rehearsals.Definition{Name: "Staging", Description: "Against partners' test systems"},
	)
	if err != nil {
		t.Fatal(err)
	}
	trial, ok := set.Lookup("TRIAL")
	if !ok || !slices.Equal(trial.Grants, []string{"Preview"}) || !slices.Equal(trial.Suspends, []string{"Payments/Settlement"}) {
		t.Fatal(trial)
	}
	models := set.Models()
	if len(models) != 2 || models[0].Name != "Staging" || models[0].Grants == nil || models[1].Name != "Trial" {
		t.Fatal(models)
	}
	var none *rehearsals.Set
	if none.Len() != 0 || len(none.Models()) != 0 {
		t.Fatal("a nil set declares nothing")
	}
}

type deniedPolicy struct{ err error }

func (p deniedPolicy) CanSelectRehearsal(context.Context, identity.Principal, rehearsals.Definition) (bool, error) {
	return false, p.err
}

func (p deniedPolicy) OverridePermissionFor(context.Context, identity.Principal) (rehearsals.Permission, error) {
	return rehearsals.PermissionNone, p.err
}

func TestResolveFollowsTheTrustRules(t *testing.T) {
	set, err := rehearsals.NewSet(rehearsals.Definition{Name: "Staging"})
	if err != nil {
		t.Fatal(err)
	}
	rehearser := identity.NewPrincipal(identity.PrincipalData{ID: "ada", AuthenticationType: "test", Roles: []string{"Rehearser"}})
	other := identity.NewPrincipal(identity.PrincipalData{ID: "bob", AuthenticationType: "test"})
	open := rehearsals.SwitchingOptions{AllowRehearsalSwitching: true, RehearsalRoles: []string{"Rehearser"}, OverridePermission: rehearsals.PermissionNarrow, OverrideRoles: []string{"Rehearser"}}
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
		{name: "Development accepts the headers with widen", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.Header, "staging", rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.AQ"),
			rehearsal: "Staging", overrides: "v1.0123456789abcdef.AQ", permission: rehearsals.PermissionWiden, trust: rehearsals.TrustDevelopment, nonDefaults: true},
		{name: "Development refuses an undeclared rehearsal", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.Header, "Trial"), refusal: rehearsals.Undeclared},
		{name: "an undeclared rehearsal is refused", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open}, header: headers(rehearsals.Header, "Trial"), principal: rehearser, refusal: rehearsals.Undeclared},
		{name: "a closed application lock refuses", resolver: rehearsals.Resolver{Rehearsals: set}, header: headers(rehearsals.Header, "Staging"), principal: rehearser, refusal: rehearsals.SwitchingNotAllowed},
		{name: "the policy refuses an anonymous caller", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open}, header: headers(rehearsals.Header, "Staging"), refusal: rehearsals.NotPermitted},
		{name: "the policy refuses a caller without the role", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open}, header: headers(rehearsals.Header, "Staging"), principal: other, refusal: rehearsals.NotPermitted},
		{name: "a custom policy refuses", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: deniedPolicy{}}, header: headers(rehearsals.Header, "Staging"), principal: rehearser, refusal: rehearsals.NotPermitted},
		{name: "the policy admits a caller in the role", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open}, header: headers(rehearsals.Header, "Staging", rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.Ag"), principal: rehearser,
			rehearsal: "Staging", overrides: "v1.0123456789abcdef.Ag", permission: rehearsals.PermissionNarrow, trust: rehearsals.TrustPolicy, nonDefaults: true},
		{name: "overrides without permission are dropped", resolver: rehearsals.Resolver{Rehearsals: set, Switching: open}, header: headers(rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.Ag"), principal: other, trust: rehearsals.TrustPolicy, dropped: true},
		{name: "overrides sent twice are dropped", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.AvailabilityOverridesHeader, "a", rehearsals.AvailabilityOverridesHeader, "b"),
			permission: rehearsals.PermissionWiden, trust: rehearsals.TrustDevelopment, dropped: true},
		{name: "the branch header is never read", resolver: rehearsals.Resolver{Rehearsals: set, Development: true}, header: headers(rehearsals.BranchHeader, "Staging"),
			permission: rehearsals.PermissionWiden, trust: rehearsals.TrustDevelopment},
		{name: "a forwarded permission is never read", resolver: rehearsals.Resolver{Rehearsals: set}, header: headers(rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.AQ", rehearsals.AvailabilityOverridePermissionHeader, "widen"),
			trust: rehearsals.TrustPolicy, dropped: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resolution, err := c.resolver.Resolve(t.Context(), c.header, c.principal)
			if err != nil {
				t.Fatal(err)
			}
			got := resolution.Context
			if resolution.Refusal != c.refusal || got.Name() != c.rehearsal || got.AvailabilityOverrides != c.overrides || got.OverridePermission != c.permission ||
				got.Trust != c.trust || resolution.OverridesDropped != c.dropped || got.IsNonDefault() != c.nonDefaults {
				t.Fatalf("%+v", resolution)
			}
		})
	}
	failing := rehearsals.Resolver{Rehearsals: set, Switching: open, Policy: deniedPolicy{err: errors.New("the policy store is down")}}
	if _, err := failing.Resolve(t.Context(), headers(rehearsals.Header, "Staging"), rehearser); err == nil {
		t.Fatal("a failing policy must fail the request, not refuse it")
	}
}

func TestSelectableAndSwitchingStatus(t *testing.T) {
	set, err := rehearsals.NewSet(rehearsals.Definition{Name: "Staging"}, rehearsals.Definition{Name: "Trial"})
	if err != nil {
		t.Fatal(err)
	}
	rehearser := identity.NewPrincipal(identity.PrincipalData{ID: "ada", AuthenticationType: "test", Roles: []string{"Rehearser"}})
	resolver := rehearsals.Resolver{Rehearsals: set, Switching: rehearsals.SwitchingOptions{AllowRehearsalSwitching: true, RehearsalRoles: []string{"Rehearser"}, OverridePermission: rehearsals.PermissionWiden}}
	selectable, err := resolver.Selectable(t.Context(), rehearser)
	if err != nil || !slices.Equal(selectable.Rehearsals, []string{"Staging", "Trial"}) || selectable.OverridePermission != "widen" {
		t.Fatal(selectable, err)
	}
	if anonymous, _ := resolver.Selectable(t.Context(), identity.Principal{}); len(anonymous.Rehearsals) != 0 || anonymous.Rehearsals == nil || anonymous.OverridePermission != "none" {
		t.Fatal(anonymous)
	}
	status, _ := resolver.Describe(t.Context(), rehearser)
	if status != (rehearsals.SwitchingStatus{Tenant: "fixed", Rehearsal: "selectable", User: "fixed", Overrides: "widen"}) {
		t.Fatal(status)
	}
	other := identity.NewPrincipal(identity.PrincipalData{ID: "bob", AuthenticationType: "test"})
	if status, _ = resolver.Describe(t.Context(), other); status.Rehearsal != "not-allowed" {
		t.Fatal(status)
	}
	development := rehearsals.Resolver{Rehearsals: set, Development: true}
	if status, _ = development.Describe(t.Context(), identity.Principal{}); status != (rehearsals.SwitchingStatus{Tenant: "selectable", Rehearsal: "selectable", User: "selectable", Overrides: "widen"}) {
		t.Fatal(status)
	}
	if status, _ = (rehearsals.Resolver{Switching: rehearsals.SwitchingOptions{AllowTenantSwitching: true}}).Describe(t.Context(), rehearser); status != (rehearsals.SwitchingStatus{Tenant: "selectable", Rehearsal: "fixed", User: "fixed", Overrides: "none"}) {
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
	if current := rehearsals.FromContext(ctx); current.Name() != "Staging" || current.Trust != rehearsals.TrustScope || !slices.Equal(current.Rehearsal.Grants, []string{"Preview"}) {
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

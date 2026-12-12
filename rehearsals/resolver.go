// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals

import (
	"context"
	"net/http"
	"strings"

	"github.com/cratis/arc.go/identity"
)

// The headers of the shared rehearsal contract.
const (
	// Header selects the rehearsal of a request; absent is production.
	Header = "x-cratis-rehearsal"
	// BranchHeader is never selectable from outside, and never read from a caller.
	BranchHeader = "x-cratis-branch"
	// AvailabilityOverridesHeader carries the caller's v1 availability overrides.
	AvailabilityOverridesHeader = "x-cratis-availability-overrides"
	// AvailabilityOverridePermissionHeader is written by AuthProxy under its forwarded identity
	// proof. Arc.Go cannot verify that proof and never reads this header.
	AvailabilityOverridePermissionHeader = "x-cratis-availability-override-permission"
)

// Refusal is why a requested rehearsal is refused.
type Refusal uint8

const (
	// Accepted is no refusal.
	Accepted Refusal = iota
	// Malformed means the header is not a rehearsal name, or is sent more than once.
	Malformed
	// Undeclared means the application does not declare the rehearsal.
	Undeclared
	// SwitchingNotAllowed means the application lock on rehearsal switching is closed.
	SwitchingNotAllowed
	// NotPermitted means the switching policy refused the caller.
	NotPermitted
)

// String returns the name of the refusal.
func (r Refusal) String() string {
	switch r {
	case Malformed:
		return "Malformed"
	case Undeclared:
		return "Undeclared"
	case SwitchingNotAllowed:
		return "SwitchingNotAllowed"
	case NotPermitted:
		return "NotPermitted"
	default:
		return "Accepted"
	}
}

// Resolution is what a request asked for and what it was given.
type Resolution struct {
	// Context is the accepted context; production when refused.
	Context Context
	// Refusal is why the request was refused, or Accepted.
	Refusal Refusal
	// Requested is the rehearsal header as sent, for logs.
	Requested string
	// OverridesDropped reports overrides that were sent and may not be applied.
	OverridesDropped bool
}

// Resolver decides per request which rehearsal a caller works in, and how far its availability
// overrides may switch. Its fields are borrowed and must be safe for concurrent use.
type Resolver struct {
	// Rehearsals are the declared rehearsals.
	Rehearsals *Set
	// Switching are the application's switching settings.
	Switching SwitchingOptions
	// Policy decides per caller; nil uses [RolesPolicy] over Switching.
	Policy Policy
	// Development accepts the headers as sent, with the widen permission.
	Development bool
}

func (r Resolver) policy() Policy {
	if r.Policy == nil {
		return RolesPolicy(r.Switching)
	}
	return r.Policy
}

// Resolve resolves the rehearsal and overrides headers of a request for an authenticated
// principal (or an anonymous one):
//
//   - A rehearsal header that is not a rehearsal name, or sent more than once, is Malformed.
//   - A Development host accepts the headers as sent, with the widen permission.
//   - Any other host needs the application lock (AllowRehearsalSwitching) and the policy for a
//     rehearsal; the overrides permission comes from the policy.
//
// A refused rehearsal is never turned into production. Overrides the caller may not apply are
// dropped and reported. An error is the policy's and fails the request.
func (r Resolver) Resolve(ctx context.Context, header http.Header, principal identity.Principal) (Resolution, error) {
	requested, malformed := read(header, Header)
	overrides, overridesMalformed := read(header, AvailabilityOverridesHeader)
	if malformed || requested != "" && !ValidName(requested) {
		return Resolution{Refusal: Malformed, Requested: requested}, nil
	}
	if r.Development {
		return r.accept(requested, overrides, PermissionWiden, TrustDevelopment, overridesMalformed), nil
	}
	if requested == "" && overrides == "" {
		return Resolution{OverridesDropped: overridesMalformed}, nil
	}
	permission := PermissionNone
	if overrides != "" {
		var err error
		if permission, err = r.policy().OverridePermissionFor(ctx, principal); err != nil {
			return Resolution{}, err
		}
	}
	if requested == "" {
		return r.accept("", overrides, permission, TrustPolicy, overridesMalformed), nil
	}
	definition, ok := r.Rehearsals.Lookup(requested)
	if !ok {
		return Resolution{Refusal: Undeclared, Requested: requested}, nil
	}
	if !r.Switching.AllowRehearsalSwitching {
		return Resolution{Refusal: SwitchingNotAllowed, Requested: requested}, nil
	}
	allowed, err := r.policy().CanSelectRehearsal(ctx, principal, definition)
	if err != nil {
		return Resolution{}, err
	}
	if !allowed {
		return Resolution{Refusal: NotPermitted, Requested: requested}, nil
	}
	return r.accept(requested, overrides, permission, TrustPolicy, overridesMalformed), nil
}

func (r Resolver) accept(requested, overrides string, permission Permission, trust Trust, dropped bool) Resolution {
	resolution := Resolution{Requested: requested}
	if requested != "" {
		definition, ok := r.Rehearsals.Lookup(requested)
		if !ok {
			return Resolution{Refusal: Undeclared, Requested: requested}
		}
		resolution.Context.Rehearsal = definition
	}
	if permission == PermissionNone && overrides != "" {
		overrides = ""
		dropped = true
	}
	resolution.Context.AvailabilityOverrides = overrides
	resolution.Context.OverridePermission = permission
	resolution.OverridesDropped = dropped
	resolution.Context.Trust = trust
	return resolution
}

// read returns the single trimmed value of a header, matching its name without regard to
// case, or malformed when it is sent more than once.
func read(header http.Header, name string) (string, bool) {
	var values []string
	for key, value := range header {
		if strings.EqualFold(key, name) {
			values = append(values, value...)
		}
	}
	switch len(values) {
	case 0:
		return "", false
	case 1:
		return strings.TrimSpace(values[0]), false
	default:
		return "", true
	}
}

// Selectable returns the rehearsals the caller may select and how far it may override
// availability, as AuthProxy confirms a selection. An anonymous caller may select nothing.
func (r Resolver) Selectable(ctx context.Context, principal identity.Principal) (SelectableRehearsals, error) {
	selectable := SelectableRehearsals{Rehearsals: []string{}, OverridePermission: PermissionNone.String()}
	if !principal.IsAuthenticated() {
		return selectable, nil
	}
	policy := r.policy()
	if r.Switching.AllowRehearsalSwitching {
		for _, definition := range r.Rehearsals.All() {
			allowed, err := policy.CanSelectRehearsal(ctx, principal, definition)
			if err != nil {
				return SelectableRehearsals{}, err
			}
			if allowed {
				selectable.Rehearsals = append(selectable.Rehearsals, string(definition.Name))
			}
		}
	}
	permission, err := policy.OverridePermissionFor(ctx, principal)
	if err != nil {
		return SelectableRehearsals{}, err
	}
	selectable.OverridePermission = permission.String()
	return selectable, nil
}

// Describe returns what the caller may switch, as GET /.cratis/me reports it. User switching is
// selectable only in Development; it is never possible in production.
func (r Resolver) Describe(ctx context.Context, principal identity.Principal) (SwitchingStatus, error) {
	status := SwitchingStatus{Tenant: StateFixed, Rehearsal: StateFixed, User: StateFixed, Overrides: PermissionNone.String()}
	if r.Development || r.Switching.AllowTenantSwitching {
		status.Tenant = StateSelectable
	}
	if r.Development {
		status.User = StateSelectable
		status.Overrides = PermissionWiden.String()
		if r.Rehearsals.Len() > 0 {
			status.Rehearsal = StateSelectable
		}
		return status, nil
	}
	selectable, err := r.Selectable(ctx, principal)
	if err != nil {
		return SwitchingStatus{}, err
	}
	if r.Rehearsals.Len() > 0 {
		status.Rehearsal = StateNotAllowed
		if len(selectable.Rehearsals) > 0 {
			status.Rehearsal = StateSelectable
		}
	}
	status.Overrides = selectable.OverridePermission
	return status, nil
}

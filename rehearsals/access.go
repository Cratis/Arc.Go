// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals

import (
	"context"
	"fmt"

	"github.com/cratis/arc.go/identity"
)

// Access says whether a caller may select a rehearsal and, when not, who to ask.
type Access uint8

const (
	// AccessSelectable means the caller may select the rehearsal.
	AccessSelectable Access = iota
	// AccessNotAvailable means the rehearsal is not available to the caller: the operator grants
	// the audiences it is available for.
	AccessNotAvailable
	// AccessForbidden means the caller is not permitted to select the rehearsal: the application
	// owner decides who is.
	AccessForbidden
)

// The wire forms of accesses and refusals, as GET /.cratis/rehearsals, the selection
// confirmation and a refused request's 403 body write them.
const (
	WireSelectable          = "selectable"
	WireNotAvailable        = "not-available"
	WireForbidden           = "forbidden"
	WireSwitchingNotAllowed = "switching-not-allowed"
	WireUndeclared          = "undeclared"
	WireNotProven           = "not-proven"
)

// String returns the wire form: selectable, not-available or forbidden.
func (a Access) String() string {
	wire, _ := a.outcome()
	return wire
}

// MarshalText writes the wire form.
func (a Access) MarshalText() ([]byte, error) { return []byte(a.String()), nil }

// UnmarshalText reads the wire form, exactly selectable, not-available or forbidden.
func (a *Access) UnmarshalText(text []byte) error {
	switch string(text) {
	case WireSelectable:
		*a = AccessSelectable
	case WireNotAvailable:
		*a = AccessNotAvailable
	case WireForbidden:
		*a = AccessForbidden
	default:
		return fmt.Errorf("rehearsals: %q is not a rehearsal access", string(text))
	}
	return nil
}

// Refusal returns the refusal of a caller with this access, or Accepted when it may select the
// rehearsal.
func (a Access) Refusal() Refusal {
	_, refusal := a.outcome()
	return refusal
}

func (a Access) outcome() (string, Refusal) {
	switch a {
	case AccessSelectable:
		return WireSelectable, Accepted
	case AccessNotAvailable:
		return WireNotAvailable, NotAvailable
	default:
		return WireForbidden, NotPermitted
	}
}

// AvailabilityGate is one availability gate: an availability.Expression, such as
// availability.AvailableFor("Rehearsers"), availability.AvailableWith("Block") or
// availability.AvailableWhen(...). This package cannot name that type, because the availability
// package reads the rehearsal of a request; building the application refuses any other value.
type AvailabilityGate = any

// Gates are what a caller passes to be let in: availability first, then authorization.
type Gates struct {
	// Available are the availability gates, all of which must hold. The caller's audiences are
	// evaluated as in production: tenant, user and system grants only, never a rehearsal's preset
	// or rehearsal-level grants, so a rehearsal cannot grant access to itself.
	Available []AvailabilityGate
	// Authorize names the authorization policy the caller must satisfy, registered with
	// Builder.Policies(). The policy sees an authorization.Target of kind authorization.Rehearsal,
	// named after the rehearsal, and the [Definition] as its resource.
	Authorize string
}

// IsDeclared reports whether any gate is declared. Outside Development, nobody passes gates that
// declare nothing.
func (g Gates) IsDeclared() bool { return len(g.Available) > 0 || g.Authorize != "" }

func (g Gates) clone() Gates {
	g.Available = append([]AvailabilityGate(nil), g.Available...)
	return g
}

// Overrides says how far callers may override availability inside a rehearsal, and who may.
// Outside Development, a rehearsal that declares no overrides runs as declared, and production
// always does.
type Overrides struct {
	// Permission is how far a caller passing Gates may override availability.
	Permission Permission
	// Gates are what a caller passes to be given Permission.
	Gates Gates
}

// Availability decides availability gates for a caller, with its audiences as in production.
// The availability engine implements it; implementations must be safe for concurrent use.
type Availability interface {
	// AvailableTo reports whether every gate holds for the caller. A gate that cannot be decided
	// does not hold. An error means the gates could not be evaluated.
	AvailableTo(ctx context.Context, principal identity.Principal, gates []AvailabilityGate) (bool, error)
}

// Authorizer decides a named authorization policy for a caller and a rehearsal. Implementations
// must be safe for concurrent use.
type Authorizer interface {
	// Authorized reports whether the caller satisfies the policy for the rehearsal. An error means
	// the policy could not be decided.
	Authorized(ctx context.Context, principal identity.Principal, policy string, rehearsal Definition) (bool, error)
}

// GatesPolicy is the default [Policy]: it evaluates the gates a rehearsal declares, availability
// first, then authorization.
//
// A caller may select a rehearsal when it is authenticated, the rehearsal is available to it and
// it satisfies the rehearsal's policy. A rehearsal that declares neither cannot be selected; one
// that declares only one of them is decided by that one. Overrides follow the same rules with the
// gates of [Definition.Overrides], and only inside a rehearsal. The gates are evaluated with the
// work in production, so whatever they read never sees the rehearsal being decided.
//
// A Development host is open: every rehearsal is selectable and every caller may override
// availability both ways.
type GatesPolicy struct {
	// Development opens every rehearsal and every override.
	Development bool
	// Availability decides availability gates; without it, a rehearsal that declares availability
	// gates is available to nobody.
	Availability Availability
	// Authorizer decides the policies; without it, a rehearsal that declares a policy is forbidden
	// to everyone.
	Authorizer Authorizer
}

// AccessTo decides whether the caller may select the rehearsal.
func (p GatesPolicy) AccessTo(ctx context.Context, principal identity.Principal, rehearsal Definition) (Access, error) {
	if p.Development {
		return AccessSelectable, nil
	}
	return p.decide(ctx, principal, rehearsal, rehearsal.Access)
}

// OverridePermissionFor decides how far the caller may override availability inside the
// rehearsal.
func (p GatesPolicy) OverridePermissionFor(ctx context.Context, principal identity.Principal, rehearsal Definition) (Permission, error) {
	if p.Development {
		return PermissionWiden, nil
	}
	overrides := rehearsal.Overrides
	if overrides.Permission == PermissionNone {
		return PermissionNone, nil
	}
	access, err := p.decide(ctx, principal, rehearsal, overrides.Gates)
	if err != nil || access != AccessSelectable {
		return PermissionNone, err
	}
	return overrides.Permission, nil
}

func (p GatesPolicy) decide(ctx context.Context, principal identity.Principal, rehearsal Definition, gates Gates) (Access, error) {
	if !gates.IsDeclared() || !principal.IsAuthenticated() {
		return AccessForbidden, nil
	}
	// The gates are evaluated as in production: whatever they read must not see the rehearsal
	// being decided.
	ctx = WithContext(ctx, Context{})
	available, err := p.availableTo(ctx, principal, gates.Available)
	if err != nil {
		return AccessForbidden, err
	}
	if !available {
		return AccessNotAvailable, nil
	}
	return p.authorizationAccess(ctx, principal, rehearsal, gates.Authorize)
}

func (p GatesPolicy) availableTo(ctx context.Context, principal identity.Principal, gates []AvailabilityGate) (bool, error) {
	if len(gates) == 0 {
		return true, nil
	}
	if p.Availability == nil {
		return false, nil
	}
	return p.Availability.AvailableTo(ctx, principal, gates)
}

func (p GatesPolicy) authorizationAccess(ctx context.Context, principal identity.Principal, rehearsal Definition, policy string) (Access, error) {
	if policy == "" {
		return AccessSelectable, nil
	}
	if p.Authorizer == nil {
		return AccessForbidden, nil
	}
	authorized, err := p.Authorizer.Authorized(ctx, principal, policy, rehearsal)
	if err != nil {
		return AccessForbidden, err
	}
	if !authorized {
		return AccessForbidden, nil
	}
	return AccessSelectable, nil
}

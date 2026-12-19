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
	// ExpectedRehearsalHeader states the rehearsal a caller expects, without selecting it.
	ExpectedRehearsalHeader = "x-cratis-expected-rehearsal"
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
	// Malformed means the header is not a rehearsal name, or is sent more than once. Such a name
	// cannot be declared, so its wire form is undeclared.
	Malformed
	// Undeclared means the application does not declare the rehearsal.
	Undeclared
	// SwitchingNotAllowed means the application lock on rehearsal switching is closed.
	SwitchingNotAllowed
	// NotPermitted means the caller is not authorized, lacks a configured rehearsal role, or the
	// rehearsal declares no gate at all. Its wire form is forbidden: ask the application owner.
	NotPermitted
	// NotAvailable means the rehearsal is not available to the caller: it holds none of the
	// audiences the rehearsal is available for. Ask the operator.
	NotAvailable
)

// String returns the name of the refusal.
func (r Refusal) String() string {
	if name, ok := refusalNames[r]; ok {
		return name
	}
	return "Accepted"
}

var refusalNames = map[Refusal]string{
	Malformed:           "Malformed",
	Undeclared:          "Undeclared",
	SwitchingNotAllowed: "SwitchingNotAllowed",
	NotPermitted:        "NotPermitted",
	NotAvailable:        "NotAvailable",
}

// Wire returns the wire form of a refusal: not-available, forbidden, switching-not-allowed or
// undeclared; empty for Accepted.
func (r Refusal) Wire() string {
	if wire, ok := refusalWires[r]; ok {
		return wire
	}
	return WireForbidden
}

var refusalWires = map[Refusal]string{
	Accepted:            "",
	NotAvailable:        WireNotAvailable,
	SwitchingNotAllowed: WireSwitchingNotAllowed,
	Undeclared:          WireUndeclared,
	Malformed:           WireUndeclared,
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
	// Policy decides per caller; nil uses a [GatesPolicy] without availability and authorization,
	// which lets nobody in outside Development.
	Policy Policy
	// Development accepts the headers as sent, with the widen permission.
	Development bool
}

func (r Resolver) policy() Policy {
	if r.Policy == nil {
		return GatesPolicy{Development: r.Development}
	}
	return r.Policy
}

// Resolve resolves the rehearsal and overrides headers of a request for an authenticated
// principal (or an anonymous one):
//
//   - A rehearsal header that is not a rehearsal name, or sent more than once, is Malformed.
//   - A Development host accepts the headers as sent, with the widen permission.
//   - Any other host needs the application lock (AllowRehearsalSwitching) and the policy for a
//     rehearsal: its availability first (NotAvailable), then its authorization (NotPermitted).
//     A configured rehearsal role is also required after the policy allows selection.
//     Overrides are only applied inside a rehearsal that allows them for the caller; production
//     runs as declared.
//
// A refused rehearsal is never turned into production. Overrides the caller may not apply are
// dropped and reported. An error is the policy's and fails the request.
func (r Resolver) Resolve(ctx context.Context, header http.Header, principal identity.Principal) (Resolution, error) {
	requested, malformed := read(header, Header)
	overrides, overridesMalformed := read(header, AvailabilityOverridesHeader)
	sent := sentHeaders{requested: requested, overrides: overrides, overridesMalformed: overridesMalformed}
	invalidName := requested != "" && !ValidName(requested)
	if malformed || invalidName {
		return Resolution{Refusal: Malformed, Requested: requested}, nil
	}
	if r.Development {
		return r.accept(sent, PermissionWiden, TrustDevelopment), nil
	}
	if requested == "" {
		return Resolution{OverridesDropped: overrides != "" || overridesMalformed}, nil
	}
	return r.resolveDeclared(ctx, principal, sent)
}

// sentHeaders are the well-formed rehearsal and availability overrides headers of a request.
type sentHeaders struct {
	requested          string
	overrides          string
	overridesMalformed bool
}

// resolveDeclared resolves a named rehearsal outside Development: it must be declared, the caller
// must pass its policy, and the policy decides the override permission.
func (r Resolver) resolveDeclared(ctx context.Context, principal identity.Principal, sent sentHeaders) (Resolution, error) {
	definition, ok := r.Rehearsals.Lookup(sent.requested)
	if !ok {
		return Resolution{Refusal: Undeclared, Requested: sent.requested}, nil
	}
	refusal, err := r.RefusalFor(ctx, principal, definition)
	if err != nil {
		return Resolution{}, err
	}
	if refusal != Accepted {
		return Resolution{Refusal: refusal, Requested: sent.requested}, nil
	}
	permission, err := r.policy().OverridePermissionFor(ctx, principal, definition)
	if err != nil {
		return Resolution{}, err
	}
	return r.accept(sent, permission, TrustPolicy), nil
}

func (r Resolver) accept(sent sentHeaders, permission Permission, trust Trust) Resolution {
	requested, overrides, dropped := sent.requested, sent.overrides, sent.overridesMalformed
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

// RefusalFor decides why the caller may not select the declared rehearsal, or Accepted when it
// may. Outside Development the application lock is checked before the policy, and the configured
// rehearsal roles can narrow a successful policy decision.
func (r Resolver) RefusalFor(ctx context.Context, principal identity.Principal, rehearsal Definition) (Refusal, error) {
	if !r.Development && !r.Switching.AllowRehearsalSwitching {
		return SwitchingNotAllowed, nil
	}
	access, err := r.policy().AccessTo(ctx, principal, rehearsal)
	if err != nil {
		return Accepted, err
	}
	refusal := access.Refusal()
	if r.Development || refusal != Accepted {
		return refusal, nil
	}
	if !r.Switching.holdsRehearsalRole(principal) {
		return NotPermitted, nil
	}
	return Accepted, nil
}

// AccessTo decides whether the caller may select the declared rehearsal and, when not, who to
// ask. A closed application lock is forbidden: the application owner opens it.
func (r Resolver) AccessTo(ctx context.Context, principal identity.Principal, rehearsal Definition) (Access, error) {
	refusal, err := r.RefusalFor(ctx, principal, rehearsal)
	switch {
	case err != nil:
		return AccessForbidden, err
	case refusal == Accepted:
		return AccessSelectable, nil
	case refusal == NotAvailable:
		return AccessNotAvailable, nil
	default:
		return AccessForbidden, nil
	}
}

// Models returns the declared rehearsals as GET /.cratis/rehearsals lists them, each with the
// caller's access.
func (r Resolver) Models(ctx context.Context, principal identity.Principal) ([]Model, error) {
	models := []Model{}
	for _, definition := range r.Rehearsals.All() {
		access, err := r.AccessTo(ctx, principal, definition)
		if err != nil {
			return nil, err
		}
		models = append(models, definition.Model(access))
	}
	return models, nil
}

// Selectable returns the rehearsals the caller may select, as AuthProxy confirms a selection. For
// the requested rehearsal, if any, it carries how far the caller may override availability inside
// it, or why the caller may not select it.
func (r Resolver) Selectable(ctx context.Context, principal identity.Principal, requested string) (SelectableRehearsals, error) {
	selectable, refusals, err := r.decideAll(ctx, principal)
	if err != nil {
		return SelectableRehearsals{}, err
	}
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return selectable, nil
	}
	definition, ok := r.Rehearsals.Lookup(requested)
	if !ValidName(requested) || !ok {
		selectable.Refusal = Undeclared.Wire()
		return selectable, nil
	}
	if refusal, refused := refusals[strings.ToLower(string(definition.Name))]; refused {
		selectable.Refusal = refusal.Wire()
		return selectable, nil
	}
	permission, err := r.policy().OverridePermissionFor(ctx, principal, definition)
	if err != nil {
		return SelectableRehearsals{}, err
	}
	selectable.OverridePermission = permission.String()
	return selectable, nil
}

// decideAll returns the rehearsals the caller may select and, by lower-cased name, why it may not
// select the others.
func (r Resolver) decideAll(ctx context.Context, principal identity.Principal) (SelectableRehearsals, map[string]Refusal, error) {
	selectable := SelectableRehearsals{Rehearsals: []string{}, OverridePermission: PermissionNone.String()}
	refusals := map[string]Refusal{}
	for _, definition := range r.Rehearsals.All() {
		refusal, err := r.RefusalFor(ctx, principal, definition)
		if err != nil {
			return SelectableRehearsals{}, nil, err
		}
		if refusal == Accepted {
			selectable.Rehearsals = append(selectable.Rehearsals, string(definition.Name))
		} else {
			refusals[strings.ToLower(string(definition.Name))] = refusal
		}
	}
	return selectable, refusals, nil
}

// Describe returns what the caller may switch, as GET /.cratis/me reports it, for a request
// running in current. User switching is selectable only in Development; it is never possible in
// production. Outside Development, overrides are only possible inside a rehearsal, with the
// permission the request runs with.
func (r Resolver) Describe(ctx context.Context, principal identity.Principal, current Context) (SwitchingStatus, error) {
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
	rehearsal, err := r.rehearsalState(ctx, principal)
	if err != nil {
		return SwitchingStatus{}, err
	}
	status.Rehearsal = rehearsal
	if !current.IsProduction() {
		status.Overrides = current.OverridePermission.String()
	}
	return status, nil
}

// rehearsalState is fixed without rehearsals, otherwise whether the caller may select one of them.
func (r Resolver) rehearsalState(ctx context.Context, principal identity.Principal) (string, error) {
	if r.Rehearsals.Len() == 0 {
		return StateFixed, nil
	}
	selectable, err := r.Selectable(ctx, principal, "")
	if err != nil {
		return "", err
	}
	if len(selectable.Rehearsals) > 0 {
		return StateSelectable, nil
	}
	return StateNotAllowed, nil
}

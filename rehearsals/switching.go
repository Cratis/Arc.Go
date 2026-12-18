// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals

import (
	"context"
	"strings"

	"github.com/cratis/arc.go/identity"
)

// SwitchingOptions are the application's switching settings. Everything is off by default:
// nothing is switchable until the application opens it. Who may select a rehearsal and override
// availability inside it is declared on the rehearsal ([Definition.Access] and
// [Definition.Overrides]).
type SwitchingOptions struct {
	// AllowTenantSwitching reports tenant selection as selectable outside Development.
	AllowTenantSwitching bool
	// AllowRehearsalSwitching is the application lock on rehearsal selection outside Development.
	AllowRehearsalSwitching bool
	// RehearsalRoles requires one of these roles in addition to the rehearsal's gates outside
	// Development. An empty list adds no restriction.
	//
	// Deprecated: Declare access on the rehearsal with [Definition.Access] instead.
	RehearsalRoles []string
	// OverridePermission is ignored and reported at startup when it is not [PermissionNone].
	//
	// Deprecated: Declare overrides on the rehearsal with [Definition.Overrides] instead.
	OverridePermission Permission
	// OverrideRoles is ignored and reported at startup when the list is not empty.
	//
	// Deprecated: Declare overrides on the rehearsal with [Definition.Overrides] instead.
	OverrideRoles []string
}

func (o SwitchingOptions) holdsRehearsalRole(principal identity.Principal) bool {
	required := false
	for _, role := range o.RehearsalRoles {
		role = strings.TrimSpace(role)
		if role == "" {
			continue
		}
		if principal.HasRole(role) {
			return true
		}
		required = true
	}
	return !required
}

// SelectionOffered reports whether GET /.cratis/rehearsals/selectable is mapped: when rehearsal
// switching is allowed. Overrides are only possible inside a rehearsal, so they are confirmed with
// it.
func (o SwitchingOptions) SelectionOffered() bool { return o.AllowRehearsalSwitching }

// Policy decides per caller which rehearsal it may select and how far it may override
// availability inside it. The application lock (AllowRehearsalSwitching) is checked before the
// policy is asked. Implementations must be safe for concurrent use. An error fails the request;
// it is never a refusal.
type Policy interface {
	// AccessTo decides whether the caller may select the declared rehearsal.
	AccessTo(ctx context.Context, principal identity.Principal, rehearsal Definition) (Access, error)
	// OverridePermissionFor decides how far the caller may override availability inside the
	// rehearsal it works in.
	OverridePermissionFor(ctx context.Context, principal identity.Principal, rehearsal Definition) (Permission, error)
}

// The states GET /.cratis/me reports for tenant, rehearsal and user switching.
const (
	// StateSelectable means the caller may switch.
	StateSelectable = "selectable"
	// StateFixed means nothing can be switched on this host.
	StateFixed = "fixed"
	// StateNotAllowed means switching exists but the caller may not.
	StateNotAllowed = "not-allowed"
)

// SwitchingStatus is what GET /.cratis/me reports under "switching".
type SwitchingStatus struct {
	Tenant    string `json:"tenant"`
	Rehearsal string `json:"rehearsal"`
	User      string `json:"user"`
	// Overrides is the override permission the request runs with: none, narrow or widen. Outside
	// Development it is none in production.
	Overrides string `json:"overrides"`
}

// SelectableRehearsals is what GET /.cratis/rehearsals/selectable returns.
type SelectableRehearsals struct {
	// Rehearsals are the names of the rehearsals the caller may select.
	Rehearsals []string `json:"rehearsals"`
	// OverridePermission is how far the caller may override availability inside the asked
	// rehearsal: none, narrow or widen. Production has none.
	OverridePermission string `json:"overridePermission"`
	// Refusal is why the caller may not select the asked rehearsal: not-available, forbidden,
	// switching-not-allowed or undeclared; empty when it may, or when none was asked.
	Refusal string `json:"refusal,omitempty"`
}

// RefusalResponse is the body of a request refused for its rehearsal, answered with 403.
type RefusalResponse struct {
	// Refusal is not-available, forbidden, switching-not-allowed or undeclared.
	Refusal string `json:"refusal"`
}

// Purpose is why AuthProxy confirms a selection, so only real changes are audited.
type Purpose uint8

const (
	// PurposeSelect confirms a new selection.
	PurposeSelect Purpose = iota
	// PurposeRevalidate confirms a selection again.
	PurposeRevalidate
)

// ParsePurpose reads exactly select or revalidate.
func ParsePurpose(value string) (Purpose, bool) {
	switch value {
	case "select":
		return PurposeSelect, true
	case "revalidate":
		return PurposeRevalidate, true
	}
	return PurposeSelect, false
}

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals

import (
	"context"
	"slices"
	"strings"

	"github.com/cratis/arc.go/identity"
)

// SwitchingOptions are the application's switching settings. Everything is off by default:
// nothing is switchable until the application opens it.
type SwitchingOptions struct {
	// AllowTenantSwitching reports tenant selection as selectable outside Development.
	AllowTenantSwitching bool
	// AllowRehearsalSwitching is the application lock on rehearsal selection outside Development.
	AllowRehearsalSwitching bool
	// RehearsalRoles are the roles of which a caller needs one to select a rehearsal; none
	// means any authenticated caller.
	RehearsalRoles []string
	// OverridePermission is how far callers in OverrideRoles may override availability.
	OverridePermission Permission
	// OverrideRoles are the roles of which a caller needs one to override availability; none
	// means any authenticated caller.
	OverrideRoles []string
}

// SelectionOffered reports whether GET /.cratis/rehearsals/selectable is mapped: rehearsal
// switching or an override permission is configured.
func (o SwitchingOptions) SelectionOffered() bool {
	return o.AllowRehearsalSwitching || o.OverridePermission != PermissionNone
}

// Policy decides per caller what it may switch, outside Development. Implementations must be
// safe for concurrent use. An error fails the request; it is never a refusal.
type Policy interface {
	// CanSelectRehearsal reports whether the caller may work in the rehearsal.
	CanSelectRehearsal(ctx context.Context, principal identity.Principal, rehearsal Definition) (bool, error)
	// OverridePermissionFor says how far the caller may override availability.
	OverridePermissionFor(ctx context.Context, principal identity.Principal) (Permission, error)
}

// RolesPolicy is the default [Policy]: it admits authenticated callers in the configured roles.
func RolesPolicy(options SwitchingOptions) Policy {
	return rolesPolicy{
		allowRehearsals: options.AllowRehearsalSwitching,
		rehearsalRoles:  slices.Clone(options.RehearsalRoles),
		permission:      options.OverridePermission,
		overrideRoles:   slices.Clone(options.OverrideRoles),
	}
}

type rolesPolicy struct {
	allowRehearsals bool
	rehearsalRoles  []string
	permission      Permission
	overrideRoles   []string
}

func (p rolesPolicy) CanSelectRehearsal(_ context.Context, principal identity.Principal, _ Definition) (bool, error) {
	return p.allowRehearsals && inAnyRole(principal, p.rehearsalRoles), nil
}

func (p rolesPolicy) OverridePermissionFor(_ context.Context, principal identity.Principal) (Permission, error) {
	if inAnyRole(principal, p.overrideRoles) {
		return p.permission, nil
	}
	return PermissionNone, nil
}

func inAnyRole(principal identity.Principal, roles []string) bool {
	if !principal.IsAuthenticated() {
		return false
	}
	required := false
	for _, role := range roles {
		role = strings.TrimSpace(role)
		if role == "" {
			continue
		}
		required = true
		if principal.HasRole(role) {
			return true
		}
	}
	return !required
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
	// Overrides is the caller's availability override permission: none, narrow or widen.
	Overrides string `json:"overrides"`
}

// SelectableRehearsals is what GET /.cratis/rehearsals/selectable returns.
type SelectableRehearsals struct {
	Rehearsals         []string `json:"rehearsals"`
	OverridePermission string   `json:"overridePermission"`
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

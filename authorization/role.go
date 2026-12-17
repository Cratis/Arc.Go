// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authorization

import (
	"slices"
)

// RoleReference names a role: a [Role] value, or a [RoleName] for a role that is not declared in this application, such
// as a role of Cratis Identity.
type RoleReference interface {
	// RoleName is the case-sensitive name of the role.
	RoleName() string
}

// RoleName names a role without declaring it. It is a [RoleReference].
type RoleName string

// RoleName returns the name.
func (n RoleName) RoleName() string { return string(n) }

// Role is a role the application declares as a value, so the name is written once and used everywhere it is required:
//
//	var Reader = authorization.NewRole("Reader", authorization.Describe("Reads the workspace"))
//	var Maintainer = authorization.NewRole("Maintainer",
//		authorization.Describe("Runs the workspace"),
//		authorization.Carries(Reader, authorization.RoleName("cratis-identity:access-administrator")))
//
// Require it with [Names]: Requirements: []metadata.AuthorizationRequirement{{Roles: authorization.Names(Maintainer)}}.
// Declare it with [Options.Roles] so it is in the authorization manifest at GET /.cratis/authorization. Declaring a role
// grants it to nobody and changes no check. The zero Role has no name and is refused.
type Role struct {
	name         string
	description  string
	carries      []string
	operatorOnly bool
	systemOwner  bool
}

// RoleOption states what a role declares beyond its name.
type RoleOption func(*Role)

// NewRole declares a role. The name is case-sensitive.
func NewRole(name string, options ...RoleOption) Role {
	r := Role{name: name}
	for _, option := range options {
		if option != nil {
			option(&r)
		}
	}
	return r
}

// Describe says what the role is for, for whoever assigns it.
func Describe(description string) RoleOption {
	return func(r *Role) { r.description = description }
}

// Carries states roles that a holder of the role also holds. A role cannot carry itself.
func Carries(roles ...RoleReference) RoleOption {
	return func(r *Role) {
		for _, role := range roles {
			if role != nil {
				r.carries = append(r.carries, role.RoleName())
			}
		}
	}
}

// OperatorOnly states that only the operator of the application may assign the role.
func OperatorOnly() RoleOption {
	return func(r *Role) { r.operatorOnly = true }
}

// SystemOwnerRole states that the role is for the organization that owns the solution: it is surfaced and assignable only in
// the system owner tenant, and a holder there holds it in every tenant they enter. It is not [OperatorOnly], which says who may
// assign a role rather than where. Declaring it grants it to nobody.
func SystemOwnerRole() RoleOption {
	return func(r *Role) { r.systemOwner = true }
}

// RoleName returns the name of the role.
func (r Role) RoleName() string { return r.name }

// Description returns what the role is for, or an empty string.
func (r Role) Description() string { return r.description }

// CarriedRoles returns the names of the roles a holder also holds, as declared. It is a copy.
func (r Role) CarriedRoles() []string { return slices.Clone(r.carries) }

// IsOperatorOnly reports whether only the operator may assign the role.
func (r Role) IsOperatorOnly() bool { return r.operatorOnly }

// IsSystemOwnerRole reports whether the role is for the organization that owns the solution.
func (r Role) IsSystemOwnerRole() bool { return r.systemOwner }

// Names returns the names of roles, to put them in a requirement:
// metadata.AuthorizationRequirement{Roles: authorization.Names(Maintainer, Reader)}.
// A nil reference is left out.
func Names(roles ...RoleReference) []string {
	names := make([]string, 0, len(roles))
	for _, role := range roles {
		if role != nil {
			names = append(names, role.RoleName())
		}
	}
	return names
}

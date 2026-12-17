// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authorization

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cratis/arc.go/metadata"
)

// OperationKindCommand is the kind of a command in the manifest.
const OperationKindCommand = "Command"

// OperationKindQuery is the kind of a query in the manifest.
const OperationKindQuery = "Query"

// RoleDeclaration is a role in the manifest.
type RoleDeclaration struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Carries      []string `json:"carries"`
	OperatorOnly bool     `json:"operatorOnly"`
	SystemOwner  bool     `json:"systemOwner"`
}

// OperationAuthorization is what a command or a query requires, in the manifest.
type OperationAuthorization struct {
	Kind            string   `json:"kind"`
	Name            string   `json:"name"`
	Roles           []string `json:"roles"`
	Policies        []string `json:"policies"`
	Scopes          []string `json:"scopes"`
	AllowsAnonymous bool     `json:"allowsAnonymous"`
}

// Manifest is what an application declares about authorization: the roles, ordered by name, and what every command
// and query requires. It is what GET /.cratis/authorization answers, in the shape of Arc on .NET.
type Manifest struct {
	Roles      []RoleDeclaration        `json:"roles"`
	Operations []OperationAuthorization `json:"operations"`
}

// Operation is a command or a query and the authorization that applies to it.
type Operation struct {
	// Kind is [OperationKindCommand] or [OperationKindQuery].
	Kind string
	// Name identifies the operation: the type identity of a command, the fully qualified name of a query.
	Name string
	// Authorization is the effective declaration; nil means undeclared.
	Authorization *metadata.Authorization
}

// BuildManifest composes the manifest of the declared roles and the operations. A role an operation names without a
// declaration is in it with an empty description. A role with a blank name, a role that carries a blank role or itself and
// a role declared twice with different content are refused with [ErrInvalidConfiguration].
func BuildManifest(declared []Role, operations []Operation) (Manifest, error) {
	roles := map[string]RoleDeclaration{}
	for _, role := range declared {
		declaration, err := normalize(role)
		if err != nil {
			return Manifest{}, err
		}
		if existing, found := roles[declaration.Name]; found && !sameRole(existing, declaration) {
			return Manifest{}, fmt.Errorf("%w: the role %q is declared more than once with different content", ErrInvalidConfiguration, declaration.Name)
		}
		roles[declaration.Name] = declaration
	}
	items := make([]OperationAuthorization, 0, len(operations))
	for _, operation := range operations {
		item := describe(operation)
		for _, name := range item.Roles {
			if _, found := roles[name]; !found {
				roles[name] = RoleDeclaration{Name: name, Carries: []string{}}
			}
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b OperationAuthorization) int {
		return cmpStrings(a.Kind, b.Kind, a.Name, b.Name)
	})
	ordered := make([]RoleDeclaration, 0, len(roles))
	for _, role := range roles {
		ordered = append(ordered, role)
	}
	slices.SortFunc(ordered, func(a, b RoleDeclaration) int { return strings.Compare(a.Name, b.Name) })
	return Manifest{Roles: ordered, Operations: items}, nil
}

func cmpStrings(first, second, third, fourth string) int {
	if c := strings.Compare(first, second); c != 0 {
		return c
	}
	return strings.Compare(third, fourth)
}

func normalize(role Role) (RoleDeclaration, error) {
	if strings.TrimSpace(role.name) == "" {
		return RoleDeclaration{}, fmt.Errorf("%w: a declared role has a blank name", ErrInvalidConfiguration)
	}
	carries := distinctSorted(role.carries)
	for _, carried := range carries {
		if strings.TrimSpace(carried) == "" {
			return RoleDeclaration{}, fmt.Errorf("%w: the role %q carries a role with a blank name", ErrInvalidConfiguration, role.name)
		}
		if carried == role.name {
			return RoleDeclaration{}, fmt.Errorf("%w: the role %q carries itself", ErrInvalidConfiguration, role.name)
		}
	}
	return RoleDeclaration{Name: role.name, Description: role.description, Carries: carries, OperatorOnly: role.operatorOnly, SystemOwner: role.systemOwner}, nil
}

func sameRole(a, b RoleDeclaration) bool {
	return a.Name == b.Name && a.Description == b.Description && a.OperatorOnly == b.OperatorOnly && a.SystemOwner == b.SystemOwner && slices.Equal(a.Carries, b.Carries)
}

func describe(operation Operation) OperationAuthorization {
	item := OperationAuthorization{Kind: operation.Kind, Name: operation.Name}
	var roles, policies []string
	if declaration := operation.Authorization; declaration != nil {
		item.AllowsAnonymous = declaration.AllowAnonymous
		for _, requirement := range declaration.Requirements {
			roles = append(roles, requirement.Roles...)
			if requirement.Policy != "" {
				policies = append(policies, requirement.Policy)
			}
		}
	}
	item.Roles = distinctSorted(roles)
	item.Policies = distinctSorted(policies)
	item.Scopes = []string{}
	return item
}

func distinctSorted(values []string) []string {
	result := slices.Clone(values)
	slices.Sort(result)
	result = slices.Compact(result)
	if result == nil {
		return []string{}
	}
	return result
}

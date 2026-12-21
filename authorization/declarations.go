// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authorization

import (
	"slices"

	"github.com/cratis/arc.go/metadata"
)

type requirement struct {
	roles        []string
	registration registration
}
type declaration struct {
	public       bool
	guest        bool
	requirements []requirement
}

// sameAuthorization compares explicit declaration content, including presence
// and requirement order. Nil and empty lists describe the same requirements.
func sameAuthorization(a, b *metadata.Authorization) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.AllowAnonymous != b.AllowAnonymous || len(a.Requirements) != len(b.Requirements) {
		return false
	}
	for i, requirement := range a.Requirements {
		if !sameRequirement(requirement, b.Requirements[i]) {
			return false
		}
	}
	return true
}

func sameRequirement(a, b metadata.AuthorizationRequirement) bool {
	if a.Policy != b.Policy {
		return false
	}
	return slices.Equal(a.Roles, b.Roles) && slices.Equal(a.AuthenticationSchemes, b.AuthenticationSchemes)
}

func (r *Registry) compile(target Target, source *metadata.Authorization) (declaration, error) {
	if source == nil {
		return declaration{public: true}, nil
	}
	if source.AllowAnonymous && len(source.Requirements) > 0 {
		return declaration{}, configuration(target, "", ErrInvalidConfiguration)
	}
	compiled := declaration{public: source.AllowAnonymous, guest: len(source.Requirements) > 0}
	for _, item := range source.Requirements {
		registration, err := r.compileRegistration(target, item)
		if err != nil {
			return declaration{}, err
		}
		if !allowsGuest(item, registration) {
			compiled.guest = false
		}
		compiled.requirements = append(compiled.requirements, requirement{roles: slices.Clone(item.Roles), registration: registration})
	}
	return compiled, nil
}

func (r *Registry) compileRegistration(target Target, item metadata.AuthorizationRequirement) (registration, error) {
	if !validRequirementNames(item) {
		return registration{}, configuration(target, item.Policy, ErrInvalidConfiguration)
	}
	if len(item.AuthenticationSchemes) > 0 {
		return registration{}, configuration(target, item.Policy, ErrUnsupportedScheme)
	}
	if item.Policy == "" {
		return registration{}, nil
	}
	policy, exists := r.policies[item.Policy]
	if !exists {
		return registration{}, configuration(target, item.Policy, ErrUnknownPolicy)
	}
	return policy, nil
}

func validRequirementNames(item metadata.AuthorizationRequirement) bool {
	if !validNames(item.Roles) {
		return false
	}
	if item.Policy != "" && !validName(item.Policy) {
		return false
	}
	return validNames(item.AuthenticationSchemes)
}

func validNames(names []string) bool {
	for _, name := range names {
		if !validName(name) {
			return false
		}
	}
	return true
}

func allowsGuest(item metadata.AuthorizationRequirement, policy registration) bool {
	return len(item.Roles) == 0 && item.Policy != "" && policy.anonymous
}

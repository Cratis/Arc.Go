// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package metadata

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/cratis/arc.go/internal/modelshape"
)

func applyAuthorizationTag(model *Model, text string) error {
	if model.Authorization != nil {
		return fmt.Errorf("%w: conflicting authorization tags", ErrInvalidModel)
	}
	var err error
	model.Authorization, err = parseAuthorization(text)
	return err
}

func parseAuthorization(text string) (*Authorization, error) {
	auth := &Authorization{}
	if text == "" {
		return auth, nil
	}
	for _, group := range strings.Split(text, ";") {
		requirement, err := parseModelRequirement(group)
		if err != nil {
			return nil, err
		}
		auth.Requirements = append(auth.Requirements, requirement)
	}
	return auth, nil
}

func parseModelRequirement(group string) (AuthorizationRequirement, error) {
	var requirement AuthorizationRequirement
	if group == "" {
		return requirement, ErrInvalidModel
	}
	options, err := modelshape.Options(group)
	if err != nil {
		return requirement, errors.Join(ErrInvalidModel, err)
	}
	for _, option := range options {
		if err := applyModelRequirementOption(&requirement, option); err != nil {
			return AuthorizationRequirement{}, err
		}
	}
	return requirement, nil
}

func applyModelRequirementOption(requirement *AuthorizationRequirement, option modelshape.Option) error {
	if !option.HasValue || option.Value == "" {
		return ErrInvalidModel
	}
	switch option.Name {
	case "roles":
		requirement.Roles = strings.Split(option.Value, "|")
	case "policy":
		requirement.Policy = option.Value
	default:
		return fmt.Errorf("%w: unsupported authorization option %q", ErrInvalidModel, option.Name)
	}
	return nil
}

func validateModelAuthorization(auth *Authorization) error {
	if auth == nil {
		return nil
	}
	if auth.AllowAnonymous && len(auth.Requirements) > 0 {
		return ErrInvalidModel
	}
	for _, requirement := range auth.Requirements {
		if err := validateModelRequirement(requirement); err != nil {
			return err
		}
	}
	return nil
}

func validateModelRequirement(requirement AuthorizationRequirement) error {
	if len(requirement.AuthenticationSchemes) > 0 {
		return fmt.Errorf("%w: authentication schemes unsupported", ErrInvalidModel)
	}
	if requirement.Policy != "" && !validMetadataName(requirement.Policy) {
		return ErrInvalidModel
	}
	for _, role := range requirement.Roles {
		if !validMetadataName(role) {
			return ErrInvalidModel
		}
	}
	return nil
}

func validMetadataName(name string) bool {
	if name == "" || strings.TrimSpace(name) != name {
		return false
	}
	for _, c := range name {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

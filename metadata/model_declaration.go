// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package metadata

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/cratis/arc.go/internal/modelshape"
	"github.com/cratis/arc.go/validation"
)

func inspectModelDeclaration(model *Model, t reflect.Type) error {
	var declared bool
	for i := 0; i < t.NumField(); i++ {
		var err error
		declared, err = inspectDeclarationField(model, t.Field(i), declared)
		if err != nil {
			return err
		}
	}
	return nil
}

func inspectDeclarationField(model *Model, field reflect.StructField, declared bool) (bool, error) {
	arc, hasArc := field.Tag.Lookup("arc")
	auth, hasAuth := field.Tag.Lookup("authorize")
	if field.Name != "_" {
		return declared, checkTaggedModelMember(field, hasArc, hasAuth)
	}
	if !hasArc && !hasAuth {
		return declared, nil
	}
	if declared || field.Tag.Get("json") != "-" {
		return false, ErrInvalidModel
	}
	if err := applyDeclaration(model, arc); err != nil {
		return false, err
	}
	if hasAuth {
		return true, applyAuthorizationTag(model, auth)
	}
	return true, nil
}

func checkTaggedModelMember(field reflect.StructField, hasArc, hasAuth bool) error {
	if hasAuth {
		return fmt.Errorf("%w: authorization belongs on a blank declaration field", ErrInvalidModel)
	}
	if !hasArc {
		return nil
	}
	jsonName, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if jsonName == "" && flattensModelMember(field) {
		return fmt.Errorf("%w: tagged embedded members need an explicit JSON name", ErrInvalidModel)
	}
	if !field.IsExported() || jsonName == "-" {
		return fmt.Errorf("%w: arc field tags require readable members", ErrInvalidModel)
	}
	return nil
}

func flattensModelMember(field reflect.StructField) bool {
	base := field.Type
	if base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	return field.Anonymous && base.Kind() == reflect.Struct
}

func inspectModelMembers(model *Model, t reflect.Type) error {
	fields, err := modelshape.Fields(t)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidModel, err)
	}
	for _, field := range fields {
		if err := inspectModelMember(model, field); err != nil {
			return err
		}
	}
	return nil
}

func inspectModelMember(model *Model, field modelshape.Field) error {
	if err := applyModelMemberOptions(model, field); err != nil {
		return err
	}
	if _, ok := field.Tag.Lookup("authorize"); ok {
		return fmt.Errorf("%w: authorization belongs on a blank declaration field", ErrInvalidModel)
	}
	if _, err := validation.ParseTags(field.Tag.Get("validate")); err != nil {
		return errors.Join(ErrInvalidModel, err)
	}
	_, err := ParseQueryTags(field.Tag.Get("query"))
	return err
}

func applyModelMemberOptions(model *Model, field modelshape.Field) error {
	options, err := modelshape.Options(field.Tag.Get("arc"))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidModel, err)
	}
	return applyModelOptions(options, func(option modelshape.Option) error {
		return applyModelMemberOption(model, field.Name, option)
	})
}

func applyModelMemberOption(model *Model, name string, option modelshape.Option) error {
	if option.HasValue {
		return ErrInvalidModel
	}
	switch option.Name {
	case "key":
		if model.KeyMember != "" {
			return fmt.Errorf("%w: multiple command keys", ErrInvalidModel)
		}
		model.KeyMember = name
	case "identity":
		if model.IdentityMember != "" {
			return fmt.Errorf("%w: multiple model identities", ErrInvalidModel)
		}
		model.IdentityMember = name
	default:
		return fmt.Errorf("%w: unknown arc field option %q", ErrInvalidModel, option.Name)
	}
	return nil
}

func applyDeclaration(model *Model, text string) error {
	options, err := modelshape.Options(text)
	if err != nil {
		return errors.Join(ErrInvalidModel, err)
	}
	return applyModelOptions(options, func(option modelshape.Option) error {
		return applyDeclarationOption(model, option)
	})
}

func applyModelOptions(options []modelshape.Option, apply func(modelshape.Option) error) error {
	for _, option := range options {
		if err := apply(option); err != nil {
			return err
		}
	}
	return nil
}

func applyDeclarationOption(model *Model, option modelshape.Option) error {
	switch option.Name {
	case "name", "namespace", "path", "block-on":
		return applyDeclarationValue(model, option)
	case "command", "readmodel", "authorize", "allow-anonymous", "exclude-from-discovery":
		return applyDeclarationFlag(model, option)
	default:
		return fmt.Errorf("%w: unknown arc declaration option %q", ErrInvalidModel, option.Name)
	}
}

func applyDeclarationValue(model *Model, option modelshape.Option) error {
	if !option.HasValue {
		return ErrInvalidModel
	}
	switch option.Name {
	case "name":
		model.Type.Name = option.Value
	case "namespace":
		model.Type.Namespace = option.Value
	case "path":
		model.Path = option.Value
	case "block-on":
		return applyDeclarationSeverity(model, option.Value)
	}
	return nil
}

func applyDeclarationSeverity(model *Model, value string) error {
	severity, ok := map[string]validation.Severity{"unknown": validation.Unknown, "information": validation.Information, "warning": validation.Warning, "error": validation.Error}[value]
	if !ok {
		return ErrInvalidModel
	}
	model.BlockOnValidationSeverity = &severity
	return nil
}

func applyDeclarationFlag(model *Model, option modelshape.Option) error {
	if option.HasValue {
		return ErrInvalidModel
	}
	switch option.Name {
	case "command", "readmodel":
		if model.Kind != "" {
			return ErrInvalidModel
		}
		model.Kind = ModelKind(option.Name)
	case "authorize", "allow-anonymous":
		if model.Authorization != nil {
			return ErrInvalidModel
		}
		model.Authorization = &Authorization{AllowAnonymous: option.Name == "allow-anonymous"}
	case "exclude-from-discovery":
		model.ExcludeFromDiscovery = true
	}
	return nil
}

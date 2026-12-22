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

// ErrInvalidModel identifies malformed model declarations or supported field tags.
var ErrInvalidModel = errors.New("invalid model metadata")

// ModelKind identifies explicit model opt-in; empty leaves selection to registration.
type ModelKind string

const (
	// CommandModel identifies a command declaration.
	CommandModel ModelKind = "command"
	// ReadModel identifies a read-model declaration.
	ReadModel ModelKind = "readmodel"
)

// Model is declaration metadata shared by handwritten and generated registration.
// It owns its authorization slices and severity pointer. Explicit registration
// options override individual fields after InspectModel; validate the merged model.
type Model struct {
	// Kind is optional; registration supplies the expected artifact kind.
	Kind ModelKind
	// Type is the stable public identity, never derived from the import path.
	Type TypeName
	// Path is an optional literal absolute route override.
	Path string
	// Authorization is the optional explicit declaration.
	Authorization *Authorization
	// BlockOnValidationSeverity is an optional command validation floor.
	BlockOnValidationSeverity *validation.Severity
	// ExcludeFromDiscovery hides discovery metadata, not execution endpoints.
	ExcludeFromDiscovery bool
	// KeyMember names an explicitly tagged command key in wire form.
	KeyMember string
	// IdentityMember names an explicitly tagged read-model identity in wire form.
	IdentityMember string
}

// InspectModel reads one named struct (or its pointer), using namespace as the
// default and the Go type name as the default name. Source comments are not read.
// An optional single blank field supplies metadata without an embedded base type:
//
//	_ struct{} `json:"-" arc:"command,name=Add,path=/items/add,block-on=warning" authorize:"roles=Editor|Admin,policy=CanWrite"`
//
// arc supports command/readmodel, name, namespace, path, block-on, authorize,
// allow-anonymous and exclude-from-discovery. authorize on arc requires an actor;
// the separate authorize tag uses semicolon-separated AND requirements, each with
// roles (pipe-separated OR) and/or policy. Empty authorize means authentication.
// Comma-separated options escape comma, equals and backslash with backslash.
// Unknown/duplicate options and multiple blank declarations are errors. Other
// tag namespaces are untouched. Field arc tags support only key and identity.
func InspectModel(t reflect.Type, namespace string) (Model, error) {
	if t == nil {
		return Model{}, ErrInvalidModel
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.Name() == "" {
		return Model{}, ErrInvalidModel
	}
	model := Model{Type: TypeName{Namespace: namespace, Name: t.Name()}}
	if err := inspectModelDeclaration(&model, t); err != nil {
		return Model{}, err
	}
	if err := inspectModelMembers(&model, t); err != nil {
		return Model{}, err
	}
	return model, model.Validate()
}

// Validate checks the same declaration rules for generated and manual metadata.
// Policy existence is checked later by authorization.Registry.Build.
func (m Model) Validate() error {
	if !validModelKind(m.Kind) {
		return ErrInvalidModel
	}
	if err := validateType(m.Type); err != nil {
		return errors.Join(ErrInvalidModel, err)
	}
	if err := validateModelPath(m.Path); err != nil {
		return err
	}
	if !validModelSeverity(m.Kind, m.BlockOnValidationSeverity) {
		return ErrInvalidModel
	}
	return validateModelAuthorization(m.Authorization)
}

func validModelKind(kind ModelKind) bool {
	switch kind {
	case "", CommandModel, ReadModel:
		return true
	default:
		return false
	}
}

func validateModelPath(path string) error {
	if path == "" {
		return nil
	}
	if err := validatePath(path); err != nil {
		return errors.Join(ErrInvalidModel, err)
	}
	return nil
}

func validModelSeverity(kind ModelKind, severity *validation.Severity) bool {
	if severity == nil {
		return true
	}
	if kind == ReadModel {
		return false
	}
	return *severity >= validation.Unknown && *severity <= validation.Error
}

// QueryTags describes explicit query input options. Scalar conversion and
// Optional compatibility are validated by query registration, not this parser.
type QueryTags struct {
	// Required distinguishes required input from a supplied zero value.
	Required bool
	// Default is raw scalar text; HasDefault distinguishes default= from absence.
	Default string
	// HasDefault reports an explicitly supplied default.
	HasDefault bool
	// PreservePresence retains missing/null/empty distinctions.
	PreservePresence bool
	// CallerIdentity is CallerIdentityID or CallerIdentityUserName when the field is filled from
	// the authenticated principal instead of the request; empty for an ordinary argument.
	CallerIdentity string
}

const (
	// CallerIdentityID marks a field filled from the authenticated principal's sub claim.
	CallerIdentityID = "id"
	// CallerIdentityUserName marks a field filled from preferred_username, else the principal name.
	CallerIdentityUserName = "userName"
)

// HasCallerIdentityMarker reports whether a query tag has an option named callerIdentity in any
// capitalization. It is deliberately broader than ParseQueryTags so a misspelled marker is refused
// at registration instead of being treated as an ordinary argument, but it matches the option name
// only: a value such as default=callerIdentity is not a marker. A tag that cannot be parsed into
// options and mentions the word is treated as a marker, so detection never fails open.
func HasCallerIdentityMarker(text string) bool {
	options, err := modelshape.Options(text)
	if err != nil {
		return strings.Contains(strings.ToLower(text), "calleridentity")
	}
	for _, option := range options {
		if strings.EqualFold(option.Name, "callerIdentity") {
			return true
		}
	}
	return false
}

// ParseQueryTags accepts required, default=value and preservePresence. Options
// use comma separation and backslash escaping for comma, equals and backslash.
// Required/default is contradictory; a default may preserve raw presence while
// supplying a separate effective value.
func ParseQueryTags(text string) (QueryTags, error) {
	options, err := modelshape.Options(text)
	if err != nil {
		return QueryTags{}, errors.Join(ErrInvalidModel, err)
	}
	var tags QueryTags
	for _, option := range options {
		if err := applyQueryOption(&tags, option); err != nil {
			return QueryTags{}, err
		}
	}
	if tags.HasDefault && tags.Required {
		return QueryTags{}, ErrInvalidModel
	}
	if tags.CallerIdentity != "" && (tags.HasDefault || tags.Required || tags.PreservePresence) {
		return QueryTags{}, fmt.Errorf("%w: callerIdentity cannot be combined with other query options", ErrInvalidModel)
	}
	return tags, nil
}

func applyQueryOption(tags *QueryTags, option modelshape.Option) error {
	switch option.Name {
	case "required":
		if option.HasValue {
			return ErrInvalidModel
		}
		tags.Required = true
	case "preservePresence":
		if option.HasValue {
			return ErrInvalidModel
		}
		tags.PreservePresence = true
	case "default":
		if !option.HasValue {
			return ErrInvalidModel
		}
		tags.HasDefault, tags.Default = true, option.Value
	case "callerIdentity":
		if option.Value != CallerIdentityID && option.Value != CallerIdentityUserName {
			return fmt.Errorf("%w: callerIdentity must be %q or %q", ErrInvalidModel, CallerIdentityID, CallerIdentityUserName)
		}
		tags.CallerIdentity = option.Value
	default:
		return fmt.Errorf("%w: unknown query option %q", ErrInvalidModel, option.Name)
	}
	return nil
}

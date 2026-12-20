// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/cratis/arc.go/internal/modelshape"
)

// RuleDescriptor is the portable, serializable server/client rule contract.
// Arguments are JSON string/number scalars, validated against Name before use.
// Nil Severity means Error. ServerOnly rules must supply their own server
// validator; neither the portable executor nor generator silently skips them.
type RuleDescriptor struct {
	Property   string            `json:"property,omitempty"`
	Name       string            `json:"name"`
	Arguments  []json.RawMessage `json:"arguments,omitempty"`
	Message    string            `json:"message,omitempty"`
	Severity   *Severity         `json:"severity,omitempty"`
	Source     string            `json:"source,omitempty"`
	ServerOnly bool              `json:"serverOnly,omitempty"`
	Optional   bool              `json:"optional,omitempty"`
	Concept    bool              `json:"concept,omitempty"`
}

// ParseRules reads the rules field tag's JSON array without executing validators.
// kind is string, number, boolean, collection or object. Paths are wire names.
// Explicit messages are required so both projections preserve server messages.
// Unsupported rules/regex/severity are construction errors, not weaker checks.
func ParseRules(text, property, kind string) ([]RuleDescriptor, error) {
	if text == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	var rules []RuleDescriptor
	if err := decoder.Decode(&rules); err != nil {
		return nil, fmt.Errorf("%w: rules for %s: %v", ErrInvalidRegistration, property, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing rule input", ErrInvalidRegistration)
	}
	for i := range rules {
		if err := preparePortableRule(&rules[i], property, kind); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

// Portable is an immutable concurrently callable validator built from field tags.
// Handwritten validators and concept inference remain separate server contracts.
type Portable[T any] struct{ rules []portableRule }
type portableRule struct {
	descriptor RuleDescriptor
	index      []int
}

// NewPortable compiles the explicitly declared rules tags on T's wire fields.
// It does not run constructors, application validators or codecs. Nullable
// values skip non-presence rules, matching the pinned JavaScript rules.
func NewPortable[T any]() (*Portable[T], error) {
	t := reflect.TypeFor[T]()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	fields, err := modelshape.Fields(t)
	if err != nil {
		return nil, err
	}
	validator := &Portable[T]{}
	for _, field := range fields {
		rules, err := ParseRules(field.Tag.Get("rules"), field.Name, portableKind(field.Type))
		if err != nil {
			return nil, err
		}
		for _, rule := range rules {
			validator.rules = append(validator.rules, portableRule{rule, field.Index})
		}
	}
	return validator, nil
}

// Validate evaluates compiled rules without mutating or retaining the model.
func (p *Portable[T]) Validate(ctx context.Context, model T) ([]Result, error) {
	if p == nil {
		return nil, ErrInvalidValidator
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	value := reflect.ValueOf(model)
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return nil, nil
		}
		value = value.Elem()
	}
	return p.validateRules(ctx, value)
}

func (p *Portable[T]) validateRules(ctx context.Context, value reflect.Value) ([]Result, error) {
	var results []Result
	for _, rule := range p.rules {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if portableValid(rule.descriptor, modelshape.Value(value, rule.index)) {
			continue
		}
		results = append(results, portableResult(rule.descriptor))
	}
	return results, nil
}

func portableKind(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "collection"
	default:
		return "object"
	}
}

func portableResult(rule RuleDescriptor) Result {
	severity := Error
	if rule.Severity != nil {
		severity = *rule.Severity
	}
	return Result{Severity: severity, Message: rule.Message, Members: []string{rule.Property}, Reason: Rule}
}

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

func (e *evaluation) read(ctx context.Context, path string) (any, error) {
	trimmed := strings.TrimPrefix(path, "$context.")
	segments := strings.Split(trimmed, ".")
	head, rest := segments[0], segments[1:]
	var value any
	switch {
	case hasKey(e.environment.Ambient, head):
		value = e.environment.Ambient[head]
	case hasKey(e.values, head):
		value = e.values[head]
	case e.environment.Values[head] != nil:
		var err error
		value, err = e.providedValue(ctx, head)
		if err != nil {
			return nil, err
		}
	default:
		return Absent, nil
	}
	if value == Absent {
		return Absent, nil
	}
	return navigate(value, rest), nil
}

func (e *evaluation) providedValue(ctx context.Context, name string) (any, error) {
	provided, err := e.environment.Values[name](ctx, e.environment.Ambient)
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) {
			return nil, err
		}
		return nil, &Failure{Message: fmt.Sprintf("The context value '%s' could not be read", name), Cause: err}
	}
	if provided == nil {
		provided = Absent
	}
	e.values[name] = provided
	return provided, nil
}

func hasKey(values map[string]any, key string) bool {
	_, present := values[key]
	return present
}

func navigate(value any, segments []string) any {
	current := value
	for _, segment := range segments {
		next, ok := member(current, segment)
		if !ok {
			return Absent
		}
		current = next
	}
	if current == nil && len(segments) > 0 {
		return Absent
	}
	return current
}

// member reads a field of a map or struct by name, case-insensitively as a last resort.
func member(value any, name string) (any, bool) {
	reflected := dereference(reflect.ValueOf(value))
	switch reflected.Kind() {
	case reflect.Map:
		return mapMember(reflected, name)
	case reflect.Struct:
		return structMember(reflected, name)
	default:
		return nil, false
	}
}

func dereference(value reflect.Value) reflect.Value {
	for isReference(value) {
		if value.IsNil() {
			return reflect.Value{}
		}
		value = value.Elem()
	}
	return value
}

func isReference(value reflect.Value) bool {
	return value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface
}

func mapMember(value reflect.Value, name string) (any, bool) {
	if value.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	if found := value.MapIndex(reflect.ValueOf(name).Convert(value.Type().Key())); found.IsValid() {
		return found.Interface(), true
	}
	for _, key := range value.MapKeys() {
		if strings.EqualFold(key.String(), name) {
			return value.MapIndex(key).Interface(), true
		}
	}
	return nil, false
}

func structMember(value reflect.Value, name string) (any, bool) {
	for i := range value.NumField() {
		if matchesField(value.Type().Field(i), name) {
			return value.Field(i).Interface(), true
		}
	}
	return nil, false
}

func matchesField(field reflect.StructField, name string) bool {
	return field.IsExported() && (strings.EqualFold(field.Name, name) || strings.EqualFold(jsonName(field), name))
}

func jsonName(field reflect.StructField) string {
	tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	return tag
}

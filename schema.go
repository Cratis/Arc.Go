// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/cratis/arc.go/concepts"
	"github.com/cratis/arc.go/internal/modelshape"
	"github.com/cratis/arc.go/serialization"
	fconcepts "github.com/cratis/fundamentals.go/concepts"
)

// RegisterSchema installs a copied JSON schema override for an exact Go type.
// Overrides must be schema objects or booleans. They do not run application codecs.
func RegisterSchema[T any](b *Builder, document json.RawMessage) error {
	if b == nil {
		return ErrInvalidOptions
	}
	if b.attempted {
		return ErrFrozen
	}
	var value any
	if err := json.Unmarshal(document, &value); err != nil {
		return err
	}
	if err := validateSchema(value, 0); err != nil {
		return err
	}
	typ := reflect.TypeFor[T]()
	if b.schemas == nil {
		b.schemas = make(map[reflect.Type]json.RawMessage)
	}
	if _, exists := b.schemas[typ]; exists {
		return ErrInvalidOptions
	}
	b.schemas[typ] = append(json.RawMessage(nil), document...)
	return nil
}
func validateSchema(value any, depth int) error {
	if depth > 64 {
		return ErrSchemaUnavailable
	}
	if _, ok := value.(bool); ok {
		return nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return ErrSchemaUnavailable
	}
	for key, v := range object {
		if err := validateSchemaKeyword(key, v, depth); err != nil {
			return err
		}
	}
	return nil
}
func validateSchemaKeyword(key string, value any, depth int) error {
	switch key {
	case "type":
		return validateSchemaTypes(value)
	case "properties", "$defs", "definitions":
		return validateSchemaObject(value, depth)
	case "items", "additionalProperties", "not", "if", "then", "else":
		return validateSchema(value, depth+1)
	case "allOf", "anyOf", "oneOf":
		return validateSchemaArray(value, depth)
	case "required":
		return validateSchemaRequired(value)
	case "$ref":
		if _, ok := value.(string); !ok {
			return ErrSchemaUnavailable
		}
	}
	return nil
}
func validateSchemaTypes(value any) error {
	values, ok := value.([]any)
	if !ok {
		return validateSchemaTypeName(value)
	}
	if len(values) == 0 {
		return ErrSchemaUnavailable
	}
	for _, name := range values {
		if err := validateSchemaTypeName(name); err != nil {
			return err
		}
	}
	return nil
}
func validateSchemaTypeName(value any) error {
	text, ok := value.(string)
	if !ok || !strings.Contains("|object|array|string|number|integer|boolean|null|", "|"+text+"|") {
		return ErrSchemaUnavailable
	}
	return nil
}
func validateSchemaObject(value any, depth int) error {
	entries, ok := value.(map[string]any)
	if !ok {
		return ErrSchemaUnavailable
	}
	for _, schema := range entries {
		if err := validateSchema(schema, depth+1); err != nil {
			return err
		}
	}
	return nil
}
func validateSchemaArray(value any, depth int) error {
	entries, ok := value.([]any)
	if !ok || len(entries) == 0 {
		return ErrSchemaUnavailable
	}
	for _, schema := range entries {
		if err := validateSchema(schema, depth+1); err != nil {
			return err
		}
	}
	return nil
}
func validateSchemaRequired(value any) error {
	entries, ok := value.([]any)
	if !ok {
		return ErrSchemaUnavailable
	}
	for _, name := range entries {
		if _, ok := name.(string); !ok {
			return ErrSchemaUnavailable
		}
	}
	return nil
}
func (a *Application) schema(t reflect.Type) (any, error) {
	return a.schemaType(t, make(map[reflect.Type]bool), 0)
}
func optionalType(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() != reflect.Struct || t.PkgPath() != reflect.TypeFor[serialization.Optional[int]]().PkgPath() {
		return nil, false
	}
	if !strings.HasPrefix(t.Name(), "Optional[") {
		return nil, false
	}
	return t.Field(0).Type, true
}
func (a *Application) schemaType(t reflect.Type, seen map[reflect.Type]bool, depth int) (any, error) {
	if document, ok := a.schemas[t]; ok {
		return json.RawMessage(append([]byte(nil), document...)), nil
	}
	if depth >= modelshape.MaxDepth || seen[t] {
		return unsupportedSchemaType(t)
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return map[string]any{}, nil
	}
	if element, ok := optionalType(t); ok {
		s, err := a.schemaType(element, seen, depth+1)
		return nullable(s), err
	}
	if t.Kind() == reflect.Pointer {
		s, err := a.schemaType(t.Elem(), seen, depth+1)
		return nullable(s), err
	}
	return a.schemaValueType(t, seen, depth)
}
func unsupportedSchemaType(t reflect.Type) (any, error) {
	return nil, fmt.Errorf("%w: type %v; register an explicit schema", ErrSchemaUnavailable, t)
}
func (a *Application) schemaValueType(t reflect.Type, seen map[reflect.Type]bool, depth int) (any, error) {
	if schema, handled, err := a.schemaConceptType(t, seen, depth); err != nil || handled {
		return schema, err
	}
	if t == reflect.TypeFor[time.Time]() {
		return map[string]any{"type": "string", "format": "date-time"}, nil
	}
	if hasSchemaCodec(t) {
		return unsupportedSchemaType(t)
	}
	seen[t] = true
	defer delete(seen, t)
	return a.schemaKind(t, seen, depth)
}
func (a *Application) schemaConceptType(t reflect.Type, seen map[reflect.Type]bool, depth int) (any, bool, error) {
	representation, ok, err := fconcepts.Underlying(t)
	if err != nil || !ok {
		return nil, false, err
	}
	scalar := representation.Type
	switch scalar {
	case reflect.TypeFor[concepts.UUID]():
		return map[string]any{"type": "string", "format": "uuid"}, true, nil
	case reflect.TypeFor[concepts.DateOnly]():
		return map[string]any{"type": "string", "format": "date"}, true, nil
	case reflect.TypeFor[concepts.TimeOnly]():
		return map[string]any{"type": "string", "format": "time"}, true, nil
	case reflect.TypeFor[concepts.TimeSpan]():
		return map[string]any{"type": "string", "description": "Invariant .NET duration"}, true, nil
	}
	if scalar == t {
		return nil, false, nil
	}
	schema, err := a.schemaType(scalar, seen, depth+1)
	return schema, true, err
}
func hasSchemaCodec(t reflect.Type) bool {
	for _, codec := range []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]()} {
		if t.Implements(codec) || reflect.PointerTo(t).Implements(codec) {
			return true
		}
	}
	return false
}
func (a *Application) schemaKind(t reflect.Type, seen map[reflect.Type]bool, depth int) (any, error) {
	switch kind := t.Kind(); kind {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}, nil
	case reflect.String:
		return map[string]any{"type": "string"}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}, nil
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}, nil
	case reflect.Array, reflect.Slice, reflect.Map:
		return a.schemaCollectionType(t, seen, depth, kind)
	case reflect.Struct:
		return a.schemaStructType(t, seen, depth)
	default:
		return unsupportedSchemaType(t)
	}
}
func (a *Application) schemaCollectionType(t reflect.Type, seen map[reflect.Type]bool, depth int, kind reflect.Kind) (any, error) {
	if kind != reflect.Map && t.Elem().Kind() == reflect.Uint8 {
		return map[string]any{"type": "string", "contentEncoding": "base64"}, nil
	}
	if kind == reflect.Map && t.Key().Kind() != reflect.String {
		return unsupportedSchemaType(t)
	}
	items, err := a.schemaType(t.Elem(), seen, depth+1)
	if err != nil {
		return nil, err
	}
	if kind == reflect.Map {
		return map[string]any{"type": "object", "additionalProperties": items}, nil
	}
	return map[string]any{"type": "array", "items": items}, nil
}
func (a *Application) schemaStructType(t reflect.Type, seen map[reflect.Type]bool, depth int) (any, error) {
	fields, err := modelshape.Fields(t)
	if err != nil {
		return nil, err
	}
	properties := map[string]any{}
	required := []string{}
	for _, f := range fields {
		s, err := a.schemaType(f.Type, seen, depth+1)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", f.Name, err)
		}
		properties[f.Name] = s
		if isRequiredSchemaField(f) {
			required = append(required, f.Name)
		}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required}, nil
}
func isRequiredSchemaField(f modelshape.Field) bool {
	_, optional := optionalType(f.Type)
	if f.Type.Kind() == reflect.Pointer || optional {
		return false
	}
	return !f.OmitEmpty && !f.OmitZero
}
func nullable(schema any) any {
	return map[string]any{"anyOf": []any{schema, map[string]any{"type": "null"}}}
}

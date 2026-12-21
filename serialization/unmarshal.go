// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package serialization

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
)

// DuplicateMemberError identifies ambiguous supplied names for one declared field.
// Use errors.As to inspect it. Unknown properties are ignored, including duplicates.
type DuplicateMemberError struct {
	// Member is the declared wire name, not the supplied value.
	Member string
}

// Error describes the rejected member without exposing its value.
func (e *DuplicateMemberError) Error() string {
	return fmt.Sprintf("duplicate JSON member %q", e.Member)
}

// Unmarshal binds one complete JSON value into a non-nil pointer. It starts with a
// fresh value and only replaces the target after success. Struct names are matched
// exactly, unknown members ignored, and exact duplicate declared keys rejected.
// Optional preserves missing/null/zero. Non-nullable scalars reject null. Custom
// JSON and text unmarshaler implementations own their binding rules. Untyped numbers become
// json.Number to preserve integer precision. Inputs are not retained.
func Unmarshal(data []byte, target any) error {
	v := reflect.ValueOf(target)
	if !isUnmarshalTarget(v) {
		return fmt.Errorf("JSON target must be a non-nil pointer")
	}
	if err := ValidateType(v.Elem().Type()); err != nil {
		return err
	}
	if err := validateJSON(data); err != nil {
		return err
	}
	fresh := reflect.New(v.Elem().Type()).Elem()
	if err := unmarshal(bytes.TrimSpace(data), fresh, 0); err != nil {
		return err
	}
	v.Elem().Set(fresh)
	return nil
}

func isUnmarshalTarget(v reflect.Value) bool {
	return v.IsValid() && v.Kind() == reflect.Pointer && !v.IsNil()
}

func unmarshal(data []byte, v reflect.Value, depth int) error {
	if depth > 64 {
		return fmt.Errorf("JSON nesting exceeds 64 levels")
	}
	if err := ValidateType(v.Type()); err != nil {
		return err
	}
	if handled, err := unmarshalCustom(data, v, depth); handled {
		return err
	}
	if bytes.Equal(data, []byte("null")) {
		return unmarshalNull(v)
	}
	return unmarshalByKind(data, v, depth)
}

func unmarshalCustom(data []byte, v reflect.Value, depth int) (bool, error) {
	if !v.CanAddr() || !v.Addr().CanInterface() {
		return false, nil
	}
	if optional, ok := v.Addr().Interface().(interface{ bindOptional([]byte, int) error }); ok {
		return true, optional.bindOptional(data, depth)
	}
	if custom, ok := v.Addr().Interface().(json.Unmarshaler); ok {
		return true, custom.UnmarshalJSON(data)
	}
	if _, ok := v.Addr().Interface().(encoding.TextUnmarshaler); ok {
		// encoding/json invokes text codecs for strings, ignores null, and rejects other tokens.
		return true, json.Unmarshal(data, v.Addr().Interface())
	}
	return false, nil
}

func unmarshalNull(v reflect.Value) error {
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return nil
	}
	return fmt.Errorf("null requires a nullable target")
}

func unmarshalByKind(data []byte, v reflect.Value, depth int) error {
	switch v.Kind() {
	case reflect.Interface:
		return unmarshalInterface(data, v, depth)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return unmarshal(data, v.Elem(), depth+1)
	case reflect.Struct:
		return unmarshalStruct(data, v, depth)
	case reflect.Slice, reflect.Array:
		return unmarshalSequence(data, v, depth)
	case reflect.Map:
		return unmarshalMap(data, v, depth)
	case reflect.Float32, reflect.Float64:
		return unmarshalFloat(data, v)
	}
	return json.Unmarshal(data, v.Addr().Interface())
}

func unmarshalInterface(data []byte, v reflect.Value, depth int) error {
	if derivedBase(v.Type()) {
		return unmarshalDerived(data, v, depth)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(v.Addr().Interface())
}

func unmarshalSequence(data []byte, v reflect.Value, depth int) error {
	if v.Type().Elem().Kind() == reflect.Uint8 {
		return json.Unmarshal(data, v.Addr().Interface())
	}
	var values []json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	if v.Kind() == reflect.Array && len(values) != v.Len() {
		return fmt.Errorf("array length mismatch")
	}
	if v.Kind() == reflect.Slice {
		v.Set(reflect.MakeSlice(v.Type(), len(values), len(values)))
	}
	for i, value := range values {
		if err := unmarshal(value, v.Index(i), depth+1); err != nil {
			return err
		}
	}
	return nil
}

func unmarshalFloat(data []byte, v reflect.Value) error {
	if !isSpecialFloat(data) {
		return json.Unmarshal(data, v.Addr().Interface())
	}
	f, err := strconv.ParseFloat(string(data[1:len(data)-1]), v.Type().Bits())
	if err != nil {
		return err
	}
	v.SetFloat(f)
	return nil
}

func isSpecialFloat(data []byte) bool {
	return string(data) == `"NaN"` || string(data) == `"Infinity"` || string(data) == `"-Infinity"`
}

func unmarshalStruct(data []byte, v reflect.Value, depth int) error {
	if err := validateDerivedDiscriminator(data, v); err != nil {
		return err
	}
	members, err := fields(v.Type())
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') {
		return fmt.Errorf("expected JSON object")
	}
	binding := structBinding{target: v, members: members, seen: make(map[string]bool), depth: depth}
	for decoder.More() {
		if err := binding.unmarshalMember(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

func validateDerivedDiscriminator(data []byte, v reflect.Value) error {
	declaration, found := derivedFor(v.Type())
	if !found {
		return nil
	}
	id, present, err := derivedDiscriminator(data)
	if err != nil {
		return err
	}
	if !present {
		return nil
	}
	if declaration.Default || id != declaration.ID {
		return fmt.Errorf("derived discriminator %q does not match %v", id, v.Type())
	}
	return nil
}

type structBinding struct {
	target  reflect.Value
	members []field
	seen    map[string]bool
	depth   int
}

func (b *structBinding) unmarshalMember(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	name, ok := token.(string)
	if !ok {
		return fmt.Errorf("expected JSON member name")
	}
	var raw json.RawMessage
	if err = decoder.Decode(&raw); err != nil {
		return err
	}
	for _, f := range b.members {
		if name != f.name {
			continue
		}
		return b.bindMember(raw, f)
	}
	return nil
}

func (b *structBinding) bindMember(raw json.RawMessage, f field) error {
	if b.seen[f.name] {
		return &DuplicateMemberError{Member: f.name}
	}
	b.seen[f.name] = true
	value, fieldErr := fieldValue(b.target, f.index, true)
	if fieldErr != nil {
		return fieldErr
	}
	if err := unmarshal(raw, value, b.depth+1); err != nil {
		return fmt.Errorf("bind %s: %w", f.name, err)
	}
	return nil
}

func unmarshalMap(data []byte, v reflect.Value, depth int) error {
	if v.Type().Key().Kind() != reflect.String {
		return fmt.Errorf("non-string dictionary keys require a custom JSON codec")
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	v.Set(reflect.MakeMapWithSize(v.Type(), len(values)))
	for key, data := range values {
		value := reflect.New(v.Type().Elem()).Elem()
		if err := unmarshal(data, value, depth+1); err != nil {
			return err
		}
		v.SetMapIndex(reflect.ValueOf(key).Convert(v.Type().Key()), value)
	}
	return nil
}

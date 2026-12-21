// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package serialization

import (
	"encoding"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
)

// Marshal encodes Arc camelCase structs, retaining zeros and omitting nil object
// properties. Nil elements in collections remain null. Custom JSON and text
// marshaler implementations own their wire format. String-key maps retain null
// entries. Embedded structs promote exported fields using encoding/json precedence.
// Non-string map keys need a custom codec. Framework nesting is limited to 64
// levels; cycles fail rather than recursing indefinitely. No input is retained.
func Marshal(value any) ([]byte, error) { return marshal(reflect.ValueOf(value), 0) }

func marshal(v reflect.Value, depth int) ([]byte, error) {
	if err := validateMarshalValue(v, depth); err != nil {
		return nil, err
	}
	if nilValue(v) {
		return []byte("null"), nil
	}
	if data, handled, err := marshalOptional(v, depth); handled {
		return data, err
	}
	if data, handled, err := marshalEnvelope(v, depth); handled {
		return data, err
	}
	if data, handled, err := marshalCustom[json.Marshaler](v); handled {
		return data, err
	}
	if data, handled, err := marshalCustom[encoding.TextMarshaler](v); handled {
		return data, err
	}
	return marshalByKind(v, depth)
}

func validateMarshalValue(v reflect.Value, depth int) error {
	if depth > 64 {
		return fmt.Errorf("JSON nesting exceeds 64 levels (possibly cyclic)")
	}
	if v.IsValid() {
		return ValidateType(v.Type())
	}
	return nil
}

func marshalOptional(v reflect.Value, depth int) ([]byte, bool, error) {
	if !v.CanInterface() {
		return nil, false, nil
	}
	optional, ok := v.Interface().(interface{ optionalValue() (any, bool, bool) })
	if !ok {
		return nil, false, nil
	}
	value, present, null := optional.optionalValue()
	if !present || null {
		return []byte("null"), true, nil
	}
	data, err := marshal(reflect.ValueOf(value), depth+1)
	return data, true, err
}

func marshalEnvelope(v reflect.Value, depth int) ([]byte, bool, error) {
	// Framework envelopes use the same traversal budget for their nested payloads.
	encode := func(value any) ([]byte, error) {
		return marshal(reflect.ValueOf(value), depth+1)
	}
	if v.CanInterface() {
		if custom, ok := v.Interface().(interface {
			MarshalJSONWith(func(any) ([]byte, error)) ([]byte, error)
		}); ok {
			data, err := custom.MarshalJSONWith(encode)
			return data, true, err
		}
	}
	return nil, false, nil
}

func marshalCustom[T any](v reflect.Value) ([]byte, bool, error) {
	if hasInterfaceableAddress(v) {
		if custom, ok := v.Addr().Interface().(T); ok {
			data, err := json.Marshal(custom)
			return data, true, err
		}
	}
	if !v.CanInterface() {
		return nil, false, nil
	}
	custom, ok := v.Interface().(T)
	if !ok {
		return nil, false, nil
	}
	data, err := json.Marshal(custom)
	return data, true, err
}

func hasInterfaceableAddress(v reflect.Value) bool {
	return v.Kind() != reflect.Pointer && v.CanAddr() && v.Addr().CanInterface()
}

func marshalByKind(v reflect.Value, depth int) ([]byte, error) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return marshalIndirect(v, depth)
	case reflect.Struct:
		return marshalStruct(v, depth)
	case reflect.Map:
		return marshalMap(v, depth)
	case reflect.Slice, reflect.Array:
		return marshalSequence(v, depth)
	case reflect.Float32, reflect.Float64:
		return marshalFloat(v)
	}
	return json.Marshal(v.Interface())
}

func marshalIndirect(v reflect.Value, depth int) ([]byte, error) {
	if v.Kind() == reflect.Interface && derivedBase(v.Type()) {
		declaration, found := derivedFor(v.Elem().Type())
		if !found || declaration.Base != v.Type() {
			return nil, fmt.Errorf("undeclared derived type %v for %v", v.Elem().Type(), v.Type())
		}
	}
	return marshal(v.Elem(), depth+1)
}

func marshalSequence(v reflect.Value, depth int) ([]byte, error) {
	if v.Type().Elem().Kind() == reflect.Uint8 {
		return json.Marshal(v.Interface())
	}
	items := make([]json.RawMessage, v.Len())
	for i := range items {
		data, err := marshal(v.Index(i), depth+1)
		if err != nil {
			return nil, err
		}
		items[i] = data
	}
	return json.Marshal(items)
}

func marshalFloat(v reflect.Value) ([]byte, error) {
	f := v.Float()
	if math.IsNaN(f) {
		return []byte(`"NaN"`), nil
	}
	if math.IsInf(f, 1) {
		return []byte(`"Infinity"`), nil
	}
	if math.IsInf(f, -1) {
		return []byte(`"-Infinity"`), nil
	}
	return json.Marshal(v.Interface())
}

func marshalStruct(v reflect.Value, depth int) ([]byte, error) {
	members, err := fields(v.Type())
	if err != nil {
		return nil, err
	}
	object := make(map[string]json.RawMessage, len(members))
	for _, f := range members {
		data, include, err := marshalMember(v, f, depth)
		if err != nil {
			return nil, err
		}
		if include {
			object[f.name] = data
		}
	}
	return marshalDerivedObject(v, object)
}

func marshalMember(v reflect.Value, f field, depth int) ([]byte, bool, error) {
	value, err := fieldValue(v, f.index, false)
	if err != nil {
		return nil, false, err
	}
	if omitMember(value, f) {
		return nil, false, nil
	}
	data, err := marshal(value, depth+1)
	if err != nil {
		return nil, false, fmt.Errorf("encode %s: %w", f.name, err)
	}
	return data, true, nil
}

func omitMember(value reflect.Value, f field) bool {
	if nilValue(value) {
		return true
	}
	if f.omitEmpty && emptyValue(value) {
		return true
	}
	if f.omitZero && zeroValue(value) {
		return true
	}
	if value.CanInterface() {
		if optional, ok := value.Interface().(interface{ optionalValue() (any, bool, bool) }); ok {
			_, present, _ := optional.optionalValue()
			return !present
		}
	}
	return false
}

func marshalDerivedObject(v reflect.Value, object map[string]json.RawMessage) ([]byte, error) {
	if declaration, found := derivedFor(v.Type()); found && !declaration.Default {
		data, err := json.Marshal(declaration.ID)
		if err != nil {
			return nil, err
		}
		object["_derivedTypeId"] = data
	}
	return json.Marshal(object)
}

func marshalMap(v reflect.Value, depth int) ([]byte, error) {
	if v.Type().Key().Kind() != reflect.String {
		return nil, fmt.Errorf("non-string dictionary keys require a custom JSON codec")
	}
	object := make(map[string]json.RawMessage, v.Len())
	iterator := v.MapRange()
	for iterator.Next() {
		data, err := marshal(iterator.Value(), depth+1)
		if err != nil {
			return nil, err
		}
		object[iterator.Key().String()] = data
	}
	return json.Marshal(object)
}

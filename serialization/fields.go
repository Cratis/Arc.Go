// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package serialization

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"unicode"
)

// CamelCase uses Arc's acronym-friendly policy: ID and URLValue remain unchanged;
// ordinary PascalCase names become camelCase. Explicit json tags take precedence.
func CamelCase(name string) string {
	runes := []rune(name)
	if len(runes) == 0 || !unicode.IsUpper(runes[0]) {
		return name
	}
	if len(runes) > 1 && unicode.IsUpper(runes[1]) {
		return name
	}
	runes[0] = unicode.ToLower(runes[0])
	return string(runes)
}

type field struct {
	index     []int
	name      string
	tagged    bool
	omitEmpty bool
	omitZero  bool
}

type fieldPlan struct {
	once    sync.Once
	members []field
	err     error
}

var fieldPlans sync.Map // reflect.Type -> *fieldPlan

func fields(t reflect.Type) ([]field, error) {
	entry, loaded := fieldPlans.Load(t)
	if !loaded {
		entry, _ = fieldPlans.LoadOrStore(t, &fieldPlan{})
	}
	plan := entry.(*fieldPlan)
	plan.once.Do(func() { plan.members, plan.err = buildFields(t) })
	return plan.members, plan.err
}

func buildFields(t reflect.Type) ([]field, error) {
	var candidates []field
	if err := collectFields(t, nil, make(map[reflect.Type]bool), &candidates); err != nil {
		return nil, err
	}
	var result []field
	seen := make(map[string]bool)
	for _, candidate := range candidates {
		if seen[candidate.name] {
			continue
		}
		seen[candidate.name] = true
		best, count := dominantField(candidate, candidates)
		if count <= 1 {
			result = append(result, best)
			continue
		}
		if len(best.index) == 1 {
			return nil, fmt.Errorf("ambiguous JSON members %q and %q", best.name, best.name)
		}
		// Equally dominant promoted fields cancel each other, like encoding/json.
	}
	return result, nil
}

func dominantField(best field, candidates []field) (field, int) {
	count := 0
	for _, other := range candidates {
		if other.name != best.name {
			continue
		}
		if takesPrecedence(other, best) {
			best = other
			count = 1
		} else if len(other.index) == len(best.index) && other.tagged == best.tagged {
			count++
		}
	}
	return best, count
}

func takesPrecedence(other, best field) bool {
	if len(other.index) < len(best.index) {
		return true
	}
	if len(other.index) != len(best.index) {
		return false
	}
	return other.tagged && !best.tagged
}

func collectFields(t reflect.Type, prefix []int, ancestors map[reflect.Type]bool, result *[]field) error {
	if ancestors[t] {
		return nil
	}
	ancestors[t] = true
	defer delete(ancestors, t)
	for i := 0; i < t.NumField(); i++ {
		if err := collectField(t.Field(i), i, prefix, ancestors, result); err != nil {
			return err
		}
	}
	return nil
}

func collectField(f reflect.StructField, i int, prefix []int, ancestors map[reflect.Type]bool, result *[]field) error {
	base := f.Type
	if base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	if !f.IsExported() && !isEmbeddedStruct(f, base) {
		return nil
	}
	tag := strings.Split(f.Tag.Get("json"), ",")
	if tag[0] == "-" {
		return nil
	}
	index := append(append([]int(nil), prefix...), i)
	if promotesFields(f, tag, base) {
		return collectFields(base, index, ancestors, result)
	}
	entry, err := taggedField(f, index, tag)
	if err != nil {
		return err
	}
	*result = append(*result, entry)
	return nil
}

func isEmbeddedStruct(f reflect.StructField, base reflect.Type) bool {
	return f.Anonymous && base.Kind() == reflect.Struct
}

func promotesFields(f reflect.StructField, tag []string, base reflect.Type) bool {
	return f.Anonymous && tag[0] == "" && base.Kind() == reflect.Struct
}

func taggedField(f reflect.StructField, index []int, tag []string) (field, error) {
	name := tag[0]
	if name == "" {
		name = CamelCase(f.Name)
	}
	entry := field{index: index, name: name, tagged: tag[0] != ""}
	for _, option := range tag[1:] {
		switch option {
		case "omitempty":
			entry.omitEmpty = true
		case "omitzero":
			entry.omitZero = true
		case "":
		default:
			return field{}, fmt.Errorf("unsupported JSON option %q", option)
		}
	}
	return entry, nil
}

func fieldValue(v reflect.Value, index []int, allocate bool) (reflect.Value, error) {
	for _, i := range index {
		parent, stop, err := dereferenceField(v, allocate)
		if stop {
			return parent, err
		}
		v = parent.Field(i)
	}
	return v, nil
}

func dereferenceField(v reflect.Value, allocate bool) (reflect.Value, bool, error) {
	if v.Kind() != reflect.Pointer {
		return v, false, nil
	}
	if !v.IsNil() {
		return v.Elem(), false, nil
	}
	if !allocate {
		return reflect.Value{}, true, nil
	}
	if !v.CanSet() {
		return reflect.Value{}, true, fmt.Errorf("cannot allocate unexported embedded pointer %s", v.Type())
	}
	v.Set(reflect.New(v.Type().Elem()))
	return v.Elem(), false, nil
}

func nilValue(v reflect.Value) bool {
	if !v.IsValid() {
		return true
	}
	switch v.Kind() {
	case reflect.Interface:
		return v.IsNil() || nilValue(v.Elem())
	case reflect.Pointer, reflect.Slice, reflect.Map:
		return v.IsNil()
	}
	return false
}

func emptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Interface, reflect.Pointer:
		return v.IsZero()
	}
	return false
}

func zeroValue(v reflect.Value) bool {
	if nilValue(v) {
		return true
	}
	zeroer := reflect.TypeFor[interface{ IsZero() bool }]()
	if v.CanInterface() && v.Type().Implements(zeroer) {
		return v.Interface().(interface{ IsZero() bool }).IsZero()
	}
	if v.Kind() != reflect.Pointer && reflect.PointerTo(v.Type()).Implements(zeroer) {
		if !v.CanAddr() {
			// encoding/json boxes unaddressable values for pointer-receiver IsZero.
			copy := reflect.New(v.Type()).Elem()
			copy.Set(v)
			v = copy
		}
		if v.Addr().CanInterface() {
			return v.Addr().Interface().(interface{ IsZero() bool }).IsZero()
		}
	}
	return v.IsZero()
}

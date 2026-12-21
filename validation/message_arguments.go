// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation

import (
	"math"
	"reflect"
)

func scalarArguments(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	result := make(map[string]any, len(source))
	for name, value := range source {
		if scalar, ok := scalarArgument(value); ok {
			result[name] = scalar
		}
	}
	return result
}

func scalarArgument(value any) (any, bool) {
	v := reflect.ValueOf(value)
	// Do not unwrap application types, which may have their own redaction.
	if !v.IsValid() || v.Type().PkgPath() != "" {
		return nil, false
	}
	var number float64
	switch v.Kind() {
	case reflect.String:
		return v.String(), true
	case reflect.Bool:
		return v.Bool(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		number = float64(v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		number = float64(v.Uint())
	case reflect.Float32, reflect.Float64:
		number = v.Float()
	default:
		return nil, false
	}
	return number, validArgumentNumber(number)
}

func validArgumentNumber(number float64) bool {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return false
	}
	const maxSafeInteger = 1<<53 - 1
	return math.Trunc(number) != number || math.Abs(number) <= maxSafeInteger
}

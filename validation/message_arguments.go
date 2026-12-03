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
		v := reflect.ValueOf(value)
		// Do not unwrap application types, which may have their own redaction.
		if !v.IsValid() || v.Type().PkgPath() != "" {
			continue
		}
		var number float64
		switch v.Kind() {
		case reflect.String:
			result[name] = v.String()
			continue
		case reflect.Bool:
			result[name] = v.Bool()
			continue
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			number = float64(v.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			number = float64(v.Uint())
		case reflect.Float32, reflect.Float64:
			number = v.Float()
		default:
			continue
		}
		const maxSafeInteger = 1<<53 - 1
		if !math.IsNaN(number) && !math.IsInf(number, 0) && (math.Trunc(number) != number || math.Abs(number) <= maxSafeInteger) {
			result[name] = number
		}
	}
	return result
}

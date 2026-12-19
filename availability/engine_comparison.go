// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"reflect"
	"slices"
	"strings"
)

func number(value any) (float64, bool) {
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(reflected.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(reflected.Uint()), true
	case reflect.Float32, reflect.Float64:
		return reflected.Float(), true
	default:
		return 0, false
	}
}

func equal(a, b any) bool {
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			return x == y
		}
		return false
	}
	if _, ok := number(b); ok {
		return false
	}
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	return reflect.DeepEqual(a, b)
}

func order(a, b any, holds func(int) bool) Outcome {
	if result, ok := numericOrder(a, b); ok {
		return decided(holds(result))
	}
	x, xOK := a.(string)
	y, yOK := b.(string)
	if xOK && yOK {
		return decided(holds(strings.Compare(x, y)))
	}
	// A value that cannot be ordered against the operand cannot open the gate.
	return Unknown
}

func numericOrder(a, b any) (int, bool) {
	x, ok := number(a)
	if !ok {
		return 0, false
	}
	y, ok := number(b)
	if !ok {
		return 0, false
	}
	switch {
	case x < y:
		return -1, true
	case x > y:
		return 1, true
	default:
		return 0, true
	}
}

func decided(holds bool) Outcome {
	if holds {
		return Available
	}
	return Unavailable
}

func compare(operator Operator, value any, operands []any) Outcome {
	if operator == IsTrue {
		return decided(value == true)
	}
	if len(operands) == 0 && requiresOperand(operator) {
		return Unknown
	}
	var first any
	if len(operands) > 0 {
		first = operands[0]
	}
	switch operator {
	case Equal:
		return decided(equal(value, first))
	case NotEqual:
		return decided(!equal(value, first))
	case In:
		return decided(slices.ContainsFunc(operands, func(operand any) bool { return equal(value, operand) }))
	case NotIn:
		return decided(!slices.ContainsFunc(operands, func(operand any) bool { return equal(value, operand) }))
	default:
		return compareOrder(operator, value, first)
	}
}

func requiresOperand(operator Operator) bool { return operator != In && operator != NotIn }

func compareOrder(operator Operator, value, operand any) Outcome {
	switch operator {
	case GreaterThan:
		return order(value, operand, func(c int) bool { return c > 0 })
	case GreaterThanOrEqual:
		return order(value, operand, func(c int) bool { return c >= 0 })
	case LessThan:
		return order(value, operand, func(c int) bool { return c < 0 })
	case LessThanOrEqual:
		return order(value, operand, func(c int) bool { return c <= 0 })
	default:
		return Unknown
	}
}

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"math"
	"math/big"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Numeric strings are invariant, not locale-dependent. Limit exponent work
// before big.Rat allocation; Decimal128's exponent range fits within this bound.
var numericText = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

func readNumber(r bson.ValueReader) (*big.Rat, error) {
	switch r.Type() {
	case bson.TypeInt32:
		return integerRat(r.ReadInt32())
	case bson.TypeInt64:
		return integerRat(r.ReadInt64())
	case bson.TypeDouble:
		value, ok := readFiniteDouble(r)
		if !ok {
			return nil, ErrValue
		}
		return new(big.Rat).SetFloat64(value), nil
	case bson.TypeDecimal128:
		return decimalRat(r.ReadDecimal128())
	case bson.TypeString:
		value, err := r.ReadString()
		if err != nil {
			return nil, ErrValue
		}
		return parseNumber(value)
	}
	return nil, ErrValue
}

func integerRat[T int32 | int64](value T, err error) (*big.Rat, error) {
	if err != nil {
		return nil, ErrValue
	}
	return new(big.Rat).SetInt64(int64(value)), nil
}

func decimalRat(value bson.Decimal128, err error) (*big.Rat, error) {
	if err != nil {
		return nil, ErrValue
	}
	return parseNumber(value.String())
}

func readFiniteDouble(r bson.ValueReader) (float64, bool) {
	value, err := r.ReadDouble()
	return value, err == nil && isFiniteDouble(value)
}

func isFiniteDouble(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func parseNumber(text string) (*big.Rat, error) {
	if len(text) > 128 || !numericText.MatchString(text) {
		return nil, ErrValue
	}
	if !validNumberExponent(text) {
		return nil, ErrValue
	}
	number, ok := new(big.Rat).SetString(text)
	if !ok {
		return nil, ErrValue
	}
	return number, nil
}

func validNumberExponent(text string) bool {
	i := strings.IndexAny(text, "eE")
	if i < 0 {
		return true
	}
	exponent, err := strconv.ParseInt(text[i+1:], 10, 32)
	return err == nil && exponent >= -10_000 && exponent <= 10_000
}

func decodeNumber(r bson.ValueReader, v reflect.Value) error {
	if readsDoubleAsFloat(r, v) {
		return decodeDouble(r, v)
	}
	number, err := readNumber(r)
	if err != nil {
		return err
	}
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return decodeRatInteger(number, v, true)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return decodeRatInteger(number, v, false)
	case reflect.Float32, reflect.Float64:
		return decodeRatFloat(number, v)
	default:
		return ErrValue
	}
}

func readsDoubleAsFloat(r bson.ValueReader, v reflect.Value) bool {
	return (v.Kind() == reflect.Float32 || v.Kind() == reflect.Float64) && r.Type() == bson.TypeDouble
}

func decodeDouble(r bson.ValueReader, v reflect.Value) error {
	value, ok := readFiniteDouble(r)
	if !ok || v.OverflowFloat(value) {
		return ErrValue
	}
	v.SetFloat(value) // Preserve IEEE negative zero on Double reads.
	return nil
}

func decodeRatInteger(number *big.Rat, v reflect.Value, signed bool) error {
	if !number.IsInt() {
		return ErrValue
	}
	n := number.Num()
	if signed {
		if !n.IsInt64() || v.OverflowInt(n.Int64()) {
			return ErrValue
		}
		v.SetInt(n.Int64())
		return nil
	}
	if !n.IsUint64() || v.OverflowUint(n.Uint64()) {
		return ErrValue
	}
	v.SetUint(n.Uint64())
	return nil
}

func decodeRatFloat(number *big.Rat, v reflect.Value) error {
	value, _ := number.Float64()
	if math.IsInf(value, 0) || v.OverflowFloat(value) {
		return ErrValue
	}
	v.SetFloat(value)
	return nil
}

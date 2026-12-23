// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"math"
	"reflect"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/cratis/fundamentals.go/concepts"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func encodeScalar(w bson.ValueWriter, v reflect.Value) error {
	switch value := v.Interface().(type) {
	case concepts.UUID:
		return w.WriteBinaryWithSubtype(value[:], 4)
	case concepts.DateOnly:
		year, month, day := value.Date()
		return w.WriteDateTime(time.Date(year, month, day, 12, 0, 0, 0, time.UTC).UnixMilli())
	case concepts.TimeOnly:
		return w.WriteDateTime(value.Ticks() / 10_000)
	case concepts.TimeSpan:
		return w.WriteString(value.String())
	case time.Time:
		return encodeDateTime(w, value)
	}
	return encodePrimitive(w, v)
}

func encodeDateTime(w bson.ValueWriter, value time.Time) error {
	millis := value.UnixMilli()
	// Reject overflow instead of wrapping a time beyond BSON's int64 range.
	if !time.UnixMilli(millis).Equal(value.Truncate(time.Millisecond)) {
		return ErrValue
	}
	return w.WriteDateTime(millis)
}

func encodePrimitive(w bson.ValueWriter, v reflect.Value) error {
	switch v.Kind() {
	case reflect.String:
		text := v.String()
		if !utf8.ValidString(text) {
			return ErrValue
		}
		return w.WriteString(text)
	case reflect.Bool:
		return w.WriteBoolean(v.Bool())
	default:
		return encodeNumber(w, v)
	}
}

func encodeNumber(w bson.ValueWriter, v reflect.Value) error {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32:
		return encodeInt32(w, v.Int())
	case reflect.Int64:
		return w.WriteInt64(v.Int())
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return w.WriteInt64(int64(v.Uint()))
	case reflect.Uint, reflect.Uint64:
		return encodeUnsignedDecimal(w, v.Uint())
	case reflect.Float32, reflect.Float64:
		return encodeDouble(w, v.Float())
	}
	return ErrValue
}

func encodeInt32(w bson.ValueWriter, value int64) error {
	if value < math.MinInt32 || value > math.MaxInt32 {
		return ErrValue
	}
	return w.WriteInt32(int32(value))
}

func encodeUnsignedDecimal(w bson.ValueWriter, value uint64) error {
	decimal, err := bson.ParseDecimal128(strconv.FormatUint(value, 10))
	if err != nil {
		return ErrValue
	}
	return w.WriteDecimal128(decimal)
}

func encodeDouble(w bson.ValueWriter, value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return ErrValue
	}
	return w.WriteDouble(value)
}

func decodeScalar(r bson.ValueReader, v reflect.Value) error {
	switch v.Type() {
	case reflect.TypeFor[concepts.UUID]():
		return decodeUUID(r, v)
	case reflect.TypeFor[time.Time](), reflect.TypeFor[concepts.DateOnly]():
		return decodeDateTime(r, v)
	case reflect.TypeFor[concepts.TimeOnly]():
		return decodeTimeOnly(r, v)
	case reflect.TypeFor[concepts.TimeSpan]():
		return decodeParsedString(r, v, concepts.ParseTimeSpan)
	}
	return decodePrimitive(r, v)
}

func decodeUUID(r bson.ValueReader, v reflect.Value) error {
	if r.Type() == bson.TypeString {
		return decodeParsedString(r, v, concepts.ParseUUID)
	}
	id, err := readBinaryUUID(r)
	if err != nil {
		return err
	}
	v.Set(reflect.ValueOf(id))
	return nil
}

func readBinaryUUID(r bson.ValueReader) (concepts.UUID, error) {
	var id concepts.UUID
	data, subtype, err := r.ReadBinary()
	if err != nil || !validBinaryUUID(data, subtype) {
		return id, ErrValue
	}
	copy(id[:], data)
	return id, nil
}

func validBinaryUUID(data []byte, subtype byte) bool {
	return subtype == 4 && len(data) == 16
}

func decodeTimeOnly(r bson.ValueReader, v reflect.Value) error {
	if r.Type() == bson.TypeString {
		return decodeParsedString(r, v, parseStoredTimeOnly)
	}
	return decodeDateTime(r, v)
}

// parseStoredTimeOnly accepts only HH:mm:ss.fffffff. ParseTimeOnly also accepts
// a shorter or missing fraction; the length rules those out.
func parseStoredTimeOnly(text string) (concepts.TimeOnly, error) {
	if len(text) != len("HH:mm:ss.fffffff") {
		return concepts.TimeOnly{}, ErrValue
	}
	return concepts.ParseTimeOnly(text)
}

func decodeDateTime(r bson.ValueReader, v reflect.Value) error {
	millis, err := r.ReadDateTime()
	if err != nil {
		return ErrValue
	}
	value := time.UnixMilli(millis).UTC()
	switch v.Type() {
	case reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(value))
	case reflect.TypeFor[concepts.DateOnly]():
		return setDateOnly(v, value)
	case reflect.TypeFor[concepts.TimeOnly]():
		return setTimeOnly(v, value)
	}
	return nil
}

func setDateOnly(v reflect.Value, value time.Time) error {
	date, err := concepts.NewDateOnly(value.Year(), value.Month(), value.Day())
	if err != nil {
		return ErrValue
	}
	v.Set(reflect.ValueOf(date))
	return nil
}

func setTimeOnly(v reflect.Value, value time.Time) error {
	ticks := int64(value.Hour()*3600+value.Minute()*60+value.Second())*10_000_000 + int64(value.Nanosecond()/100)
	clock, err := concepts.NewTimeOnly(ticks)
	if err != nil {
		return ErrValue
	}
	v.Set(reflect.ValueOf(clock))
	return nil
}

func decodeParsedString[T any](r bson.ValueReader, v reflect.Value, parse func(string) (T, error)) error {
	text, err := r.ReadString()
	if err != nil {
		return ErrValue
	}
	value, err := parse(text)
	if err != nil {
		return ErrValue
	}
	v.Set(reflect.ValueOf(value))
	return nil
}

func decodePrimitive(r bson.ValueReader, v reflect.Value) error {
	switch v.Kind() {
	case reflect.String:
		return decodeString(r, v)
	case reflect.Bool:
		return decodeBool(r, v)
	default:
		return decodeNumber(r, v)
	}
}

func decodeString(r bson.ValueReader, v reflect.Value) error {
	value, err := r.ReadString()
	if err != nil || !utf8.ValidString(value) {
		return ErrValue
	}
	v.SetString(value)
	return nil
}

func decodeBool(r bson.ValueReader, v reflect.Value) error {
	value, err := r.ReadBoolean()
	if err != nil {
		return ErrValue
	}
	v.SetBool(value)
	return nil
}

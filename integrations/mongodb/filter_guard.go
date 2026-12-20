// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"bytes"
	"reflect"
	"strconv"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"
)

// These limits apply to every instruction boundary, including opaque Arc JSON
// detachment. The graph budget counts nodes and string/byte payloads, not BSON
// output; the writer independently enforces the exact encoded byte budget.
const maxFilterBytes = 16 << 20
const maxFilterDepth = 64

type filterIdentity struct {
	typeOf  reflect.Type
	pointer uintptr
}

type filterGuard struct {
	remaining int
	active    map[filterIdentity]bool
	types     map[reflect.Type]bool
}

func guardFilter(filter bson.D, limit int) error {
	g := filterGuard{
		remaining: maxFilterBytes,
		active:    make(map[filterIdentity]bool),
		types:     make(map[reflect.Type]bool),
	}
	return g.visit(reflect.ValueOf(filter), 0, limit)
}

func (g *filterGuard) charge(n int) error {
	if n > g.remaining {
		return ErrLimit
	}
	g.remaining -= n
	return nil
}

func (g *filterGuard) visit(v reflect.Value, depth, limit int) error {
	if depth > maxFilterDepth {
		return ErrValue
	}
	if err := g.charge(1); err != nil {
		return err
	}
	if !v.IsValid() {
		return nil
	}
	if isFilterScalar(v.Type()) {
		return nil
	}
	if handled, err := g.visitRaw(v, depth, limit); handled {
		return err
	}
	if err := checkFilterCodec(v.Type(), depth); err != nil {
		return err
	}
	// Driver struct descriptions follow inline field types even when values
	// are nil. Inspect static types before any pointer/container fast path.
	if err := g.visitType(v.Type(), 0); err != nil {
		return err
	}
	return g.visitWithCycleCheck(v, depth, limit)
}

// Only known driver scalar types with private state are exempt from field
// traversal. No application hook is executed to discover its representation.
func isFilterScalar(t reflect.Type) bool {
	switch t {
	case reflect.TypeFor[time.Time](), reflect.TypeFor[bson.Decimal128](), reflect.TypeFor[bson.ObjectID]():
		return true
	}
	return false
}

func (g *filterGuard) visitRaw(v reflect.Value, depth, limit int) (bool, error) {
	if !v.CanInterface() {
		return false, nil
	}
	switch raw := v.Interface().(type) {
	case bson.Raw:
		return true, g.visitRawDocument(raw, false, depth, limit)
	case bsoncore.Document:
		return true, g.visitRawDocument(raw, false, depth, limit)
	case bsoncore.Array:
		return true, g.visitRawDocument(raw, true, depth, limit)
	case bson.RawValue:
		if err := g.charge(len(raw.Value)); err != nil {
			return true, err
		}
		return true, guardRawValue(bsoncore.Value{Type: bsoncore.Type(raw.Type), Data: raw.Value}, depth, limit)
	}
	return false, nil
}

func (g *filterGuard) visitRawDocument(raw []byte, array bool, depth, limit int) error {
	if err := g.charge(len(raw)); err != nil {
		return err
	}
	return guardRawDocument(raw, array, depth, limit)
}

func filterBaseType(base reflect.Type, depth int) (reflect.Type, error) {
	pointerTypes := make(map[reflect.Type]bool)
	for base.Kind() == reflect.Pointer {
		// Legal named pointer types can refer back to themselves, even when
		// the value is nil. Bound type traversal before any value fast path.
		if pointerTypes[base] {
			return nil, ErrValue
		}
		if depth+len(pointerTypes) >= maxFilterDepth {
			return nil, ErrValue
		}
		pointerTypes[base] = true
		base = base.Elem()
	}
	return base, nil
}

func hasKnownFilterCodec(base reflect.Type) bool {
	switch base {
	case reflect.TypeFor[bson.D](), reflect.TypeFor[bson.DateTime](), reflect.TypeFor[bson.ObjectID](),
		reflect.TypeFor[bson.Decimal128](), reflect.TypeFor[time.Time](), reflect.TypeFor[bson.Raw]():
		return true
	}
	return false
}

func checkFilterCodec(t reflect.Type, depth int) error {
	base, err := filterBaseType(t, depth)
	if err != nil {
		return err
	}
	if filterCodecUnsupported(t, base) {
		return &operationError{"filter encoding hook is unsupported", ErrValue}
	}
	return nil
}

func filterCodecUnsupported(t, base reflect.Type) bool {
	known := hasKnownFilterCodec(base)
	if base == reflect.TypeFor[bson.Vector]() {
		return true
	}
	return !known && hasCustomCodec(t)
}

func (g *filterGuard) visitWithCycleCheck(v reflect.Value, depth, limit int) error {
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		return g.visitTracked(v, depth, limit)
	default:
		return g.visitKind(v, depth, limit)
	}
}

func (g *filterGuard) visitTracked(v reflect.Value, depth, limit int) error {
	if v.IsNil() {
		return nil
	}
	var pointer uintptr
	if v.Kind() == reflect.Map {
		pointer = uintptr(v.UnsafePointer())
	} else {
		pointer = v.Pointer()
	}
	id := filterIdentity{v.Type(), pointer}
	if g.active[id] {
		return ErrValue
	}
	g.active[id] = true
	// Keep the identity active for the entire remaining kind-specific walk.
	defer delete(g.active, id)
	return g.visitKind(v, depth, limit)
}

func (g *filterGuard) visitKind(v reflect.Value, depth, limit int) error {
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return nil
		}
		return g.visit(v.Elem(), depth+1, limit)
	case reflect.String:
		return g.charge(v.Len())
	case reflect.Array, reflect.Slice:
		return g.visitSequence(v, depth, limit)
	case reflect.Map:
		return g.visitMap(v, depth, limit)
	case reflect.Struct:
		return g.visitStruct(v, depth, limit)
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
	default:
		return ErrValue
	}
	return nil
}

func (g *filterGuard) visitSequence(v reflect.Value, depth, limit int) error {
	if v.Type().Elem().Kind() == reflect.Uint8 {
		return g.charge(v.Len())
	}
	if v.Len() > g.remaining {
		return ErrLimit
	}
	for i := 0; i < v.Len(); i++ {
		if err := g.visit(v.Index(i), depth+1, limit); err != nil {
			return err
		}
	}
	return nil
}

func (g *filterGuard) visitMap(v reflect.Value, depth, limit int) error {
	if v.Type().Key().Kind() != reflect.String || v.Len() > g.remaining {
		return ErrValue
	}
	it := v.MapRange()
	for it.Next() {
		if err := g.charge(it.Key().Len()); err != nil {
			return err
		}
		if err := g.visit(it.Value(), depth+1, limit); err != nil {
			return err
		}
	}
	return nil
}

func (g *filterGuard) visitStruct(v reflect.Value, depth, limit int) error {
	for i := 0; i < v.NumField(); i++ {
		field := v.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		if err := g.charge(len(field.Name) + len(field.Tag)); err != nil {
			return err
		}
		if err := g.visit(v.Field(i), depth+1, limit); err != nil {
			return err
		}
	}
	return nil
}

func guardRawDocument(raw []byte, array bool, depth, limit int) error {
	if len(raw) > limit {
		return ErrLimit
	}
	if depth > maxFilterDepth || len(raw) < 5 {
		return ErrValue
	}
	size, rest, ok := bsoncore.ReadLength(raw)
	if !ok || int64(size) != int64(len(raw)) {
		return ErrValue
	}
	if raw[len(raw)-1] != 0 {
		return ErrValue
	}
	return guardRawElements(rest[:len(rest)-1], array, depth, limit)
}

func guardRawElements(rest []byte, array bool, depth, limit int) error {
	index := 0
	for len(rest) > 0 {
		element, next, ok := bsoncore.ReadElement(rest)
		if !ok {
			return ErrValue
		}
		if err := guardRawElementKey(element, array, index); err != nil {
			return err
		}
		index++
		value, err := element.ValueErr()
		if err != nil {
			return ErrValue
		}
		if err := guardRawValue(value, depth+1, limit); err != nil {
			return err
		}
		rest = next
	}
	return nil
}

func guardRawElementKey(element bsoncore.Element, array bool, index int) error {
	key, keyErr := element.KeyBytesErr()
	if keyErr != nil || !utf8.Valid(key) {
		return ErrValue
	}
	if array && !bytes.Equal(key, []byte(strconv.Itoa(index))) {
		return ErrValue
	}
	return nil
}

func guardRawValue(value bsoncore.Value, depth, limit int) error {
	if len(value.Data) > limit {
		return ErrLimit
	}
	_, remainder, valid := bsoncore.ReadValue(value.Data, value.Type)
	if depth > maxFilterDepth {
		return ErrValue
	}
	if !valid || len(remainder) != 0 {
		return ErrValue
	}
	return guardRawValuePayload(value, depth, limit)
}

func guardRawValuePayload(value bsoncore.Value, depth, limit int) error {
	switch value.Type {
	case bsoncore.TypeEmbeddedDocument, bsoncore.TypeArray:
		return guardRawDocument(value.Data, value.Type == bsoncore.TypeArray, depth, limit)
	case bsoncore.TypeCodeWithScope:
		return guardRawCodeWithScope(value.Data, depth, limit)
	case bsoncore.TypeString, bsoncore.TypeJavaScript, bsoncore.TypeSymbol:
		return guardRawStringValue(value.Data, 0)
	case bsoncore.TypeDBPointer:
		return guardRawStringValue(value.Data, 12)
	case bsoncore.TypeBoolean:
		return guardRawBoolean(value.Data)
	case bsoncore.TypeBinary:
		return guardRawBinary(value.Data)
	case bsoncore.TypeRegex:
		return guardRawRegex(value.Data)
	}
	return nil
}

func guardRawCodeWithScope(raw []byte, depth, limit int) error {
	size, code, ok := bsoncore.ReadLength(raw)
	if !ok || int64(size) != int64(len(raw)) {
		return ErrValue
	}
	scope, err := guardRawString(code)
	if err != nil {
		return err
	}
	return guardRawDocument(scope, false, depth+1, limit)
}

func guardRawStringValue(raw []byte, remainderSize int) error {
	rest, err := guardRawString(raw)
	if err != nil || len(rest) != remainderSize {
		return ErrValue
	}
	return nil
}

func guardRawBoolean(raw []byte) error {
	if raw[0] > 1 {
		return ErrValue
	}
	return nil
}

func guardRawBinary(raw []byte) error {
	size, payload, ok := bsoncore.ReadLength(raw)
	if !ok || int64(size)+1 != int64(len(payload)) {
		return ErrValue
	}
	if payload[0] == 2 {
		inner, data, ok := bsoncore.ReadLength(payload[1:])
		if !ok || int64(inner) != int64(len(data)) {
			return ErrValue
		}
	}
	return nil
}

func guardRawRegex(raw []byte) error {
	pattern, rest, ok := bsoncore.ReadKeyBytes(raw)
	if !ok || !utf8.Valid(pattern) {
		return ErrValue
	}
	options, rest, ok := bsoncore.ReadKeyBytes(rest)
	if !ok || len(rest) != 0 {
		return ErrValue
	}
	if !utf8.Valid(options) {
		return ErrValue
	}
	// BSON regex options must be alphabetically ordered. The driver sorts
	// on write; accepting another order would silently normalize raw BSON.
	for i := 1; i < len(options); i++ {
		if options[i] <= options[i-1] {
			return ErrValue
		}
	}
	return nil
}

// guardRawString validates the length, final NUL and UTF-8 before any decoder
// copies a BSON string. The remainder permits DBPointer and code-with-scope.
func guardRawString(raw []byte) ([]byte, error) {
	size, rest, ok := bsoncore.ReadLength(raw)
	if !ok {
		return nil, ErrValue
	}
	if size < 1 || int64(size) > int64(len(rest)) {
		return nil, ErrValue
	}
	if rest[size-1] != 0 || !utf8.Valid(rest[:size-1]) {
		return nil, ErrValue
	}
	return rest[size:], nil
}

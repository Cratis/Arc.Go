// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"encoding"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/cratis/fundamentals.go/concepts"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type field struct {
	index    int
	jsonName string
	name     string
	omit     bool
	codec    *codec
}

type codec struct {
	typeOf         reflect.Type
	representation concepts.Representation
	fields         []field
	element        *codec
	identity       bool // Decodes _id, where a TimeOnly must be a date.
	height         int  // Longest downward path, independent of discovery order.
}

type discovery struct {
	codecs map[reflect.Type]*codec
	active map[reflect.Type]bool
}

const maxCodecDepth = 64

func (d *discovery) discover(t reflect.Type, depth int) (*codec, error) {
	if !d.canDiscover(t, depth) {
		return nil, ErrUnsupportedModel
	}
	if c := d.codecs[t]; c != nil {
		if depth+c.height > maxCodecDepth {
			return nil, ErrUnsupportedModel
		}
		return c, nil
	}
	if len(d.codecs)+len(d.active) >= 256 {
		return nil, ErrUnsupportedModel
	}
	d.active[t] = true
	defer delete(d.active, t)
	c := &codec{typeOf: t}
	if stop, err := d.discoverShape(c, depth); stop {
		return nil, err
	}
	c.measureHeight()
	d.codecs[t] = c
	return c, nil
}

func (d *discovery) canDiscover(t reflect.Type, depth int) bool {
	if t == nil || depth > maxCodecDepth {
		return false
	}
	return !d.active[t] && !hasBSONCodec(t)
}

func (d *discovery) discoverShape(c *codec, depth int) (stop bool, err error) {
	t := c.typeOf
	if t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		c.element, err = d.discover(t.Elem(), depth+1)
		return err != nil, err
	}
	r, recognized, err := concepts.Underlying(t)
	if err != nil {
		return true, ErrUnsupportedModel
	}
	if recognized {
		c.representation = r
		return false, nil
	}
	if t == reflect.TypeFor[time.Time]() {
		return false, nil
	}
	return d.discoverNative(c, depth)
}

func (d *discovery) discoverNative(c *codec, depth int) (stop bool, err error) {
	t := c.typeOf
	if hasCustomCodec(t) {
		return true, ErrUnsupportedModel
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32,
		reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return false, nil
	case reflect.Struct:
		return d.discoverFields(c, depth)
	default:
		return true, ErrUnsupportedModel
	}
}

func (d *discovery) discoverFields(c *codec, depth int) (stop bool, err error) {
	t := c.typeOf
	if t.Name() == "" || t.NumField() == 0 {
		return true, ErrUnsupportedModel
	}
	jsonNames, bsonNames := map[string]bool{}, map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		mapped, jsonOmit, ok := mappedField(f, i)
		if !ok || mapped.conflicts(jsonNames, bsonNames, jsonOmit) {
			return true, ErrUnsupportedModel
		}
		jsonNames[mapped.jsonName], bsonNames[mapped.name] = true, true
		fc, err := d.discover(f.Type, depth+1)
		if err != nil {
			return true, err
		}
		if mapped.name == "_id" {
			fc = fc.forIdentity()
		}
		mapped.codec = fc
		c.fields = append(c.fields, mapped)
	}
	return false, nil
}

func mappedField(f reflect.StructField, index int) (mapped field, jsonOmit, ok bool) {
	if !f.IsExported() || f.Anonymous {
		return field{}, false, false
	}
	jsonName, jsonOmit, ok := fieldTag(f.Tag.Get("json"))
	if !ok {
		return field{}, false, false
	}
	name, omit := jsonName, jsonOmit
	if tag, exists := f.Tag.Lookup("bson"); exists {
		name, omit, ok = fieldTag(tag)
		if !ok {
			return field{}, false, false
		}
	}
	return field{index: index, jsonName: jsonName, name: name, omit: omit}, jsonOmit, true
}

func (f field) conflicts(jsonNames, bsonNames map[string]bool, jsonOmit bool) bool {
	if jsonNames[f.jsonName] || bsonNames[f.name] {
		return true
	}
	return f.name == "_id" && (f.omit || jsonOmit)
}

func (c *codec) measureHeight() {
	if c.element != nil {
		c.height = c.element.height + 1
	}
	for _, field := range c.fields {
		c.height = max(c.height, field.codec.height+1)
	}
}

func fieldTag(tag string) (string, bool, bool) {
	parts := strings.Split(tag, ",")
	if !validField(parts[0]) || parts[0] == "-" {
		return "", false, false
	}
	omit := false
	for _, option := range parts[1:] {
		if option != "omitempty" || omit {
			return "", false, false
		}
		omit = true
	}
	return parts[0], omit, true
}

// BSON hooks, including IsZero field inspection, can execute application code
// outside the driver's registry. Check every type and pointer method set before
// container/concept/cache fast paths. Required
// JSON/text concept conversion remains supported through the declared codecs.
func hasBSONCodec(t reflect.Type) bool {
	for _, contract := range []reflect.Type{
		reflect.TypeFor[bson.Marshaler](), reflect.TypeFor[bson.Unmarshaler](),
		reflect.TypeFor[bson.ValueMarshaler](), reflect.TypeFor[bson.ValueUnmarshaler](),
		reflect.TypeFor[bson.Zeroer](),
	} {
		if contract == reflect.TypeFor[bson.Zeroer]() && knownPrimitiveZeroer(t) {
			continue
		}
		if t.Implements(contract) || reflect.PointerTo(t).Implements(contract) {
			return true
		}
	}
	return false
}

// These exact pinned primitives inspect only scalar state or payload lengths.
// Do not admit named wrappers or embedded/promoted application implementations.
// This exempts IsZero only; other hooks and structural budgets still apply.
func knownPrimitiveZeroer(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t {
	case reflect.TypeFor[time.Time](), reflect.TypeFor[concepts.UUID](),
		reflect.TypeFor[bson.ObjectID](), reflect.TypeFor[bson.Decimal128](),
		reflect.TypeFor[bson.Binary](), reflect.TypeFor[bson.Regex](),
		reflect.TypeFor[bson.DBPointer](), reflect.TypeFor[bson.Timestamp](),
		reflect.TypeFor[bson.RawValue]():
		return true
	}
	return false
}

func hasCustomCodec(t reflect.Type) bool {
	if hasBSONCodec(t) {
		return true
	}
	for _, contract := range []reflect.Type{
		reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler](),
		reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler](),
	} {
		if t.Implements(contract) || reflect.PointerTo(t).Implements(contract) {
			return true
		}
	}
	return false
}

// forIdentity copies a scalar codec, or a pointer to one, for an _id field.
// Filters and keys encode a TimeOnly as a date, so a text _id would materialize
// as an identity that no typed filter can find.
func (c *codec) forIdentity() *codec {
	identity := *c
	identity.identity = true
	if c.typeOf.Kind() == reflect.Pointer {
		identity.element = c.element.forIdentity()
	}
	return &identity
}

func (c *codec) scalar() bool {
	return c.element == nil && len(c.fields) == 0
}

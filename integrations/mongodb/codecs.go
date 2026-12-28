// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"encoding/json"
	"errors"
	"reflect"

	"github.com/cratis/fundamentals.go/concepts"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// NewRegistry validates the supplied type graphs without calling application
// codecs, ConceptValue methods, or constructors. It returns an independent,
// caller-owned driver registry. Finish all registration before concurrent use;
// do not mutate a registry after installing it on a driver handle.
// Persisted model fields require explicit JSON names; optional BSON names are
// storage overrides. Unsupported mappings return ErrUnsupportedModel.
// Decoding a registered value is failure-atomic, including nested destinations.
func NewRegistry(types ...reflect.Type) (*bson.Registry, error) {
	registry, _, err := newRegistry(types...)
	return registry, err
}

func newRegistry(types ...reflect.Type) (*bson.Registry, map[reflect.Type]*codec, error) {
	if len(types) == 0 {
		return nil, nil, ErrUnsupportedModel
	}
	d := discovery{map[reflect.Type]*codec{}, map[reflect.Type]bool{}}
	for _, t := range types {
		if _, err := d.discover(t, 0); err != nil {
			return nil, nil, err
		}
	}
	r := bson.NewRegistry()
	for t, c := range d.codecs {
		r.RegisterTypeEncoder(t, c)
		r.RegisterTypeDecoder(t, c)
	}
	return r, d.codecs, nil
}

// EncodeValue implements the driver's codec contract.
func (c *codec) EncodeValue(_ bson.EncodeContext, writer bson.ValueWriter, value reflect.Value) error {
	if !value.IsValid() || value.Type() != c.typeOf {
		return ErrValue
	}
	if err := c.encode(writer, value); err != nil {
		return ErrValue
	}
	return nil
}

// DecodeValue implements the driver's codec contract with a fresh destination.
func (c *codec) DecodeValue(_ bson.DecodeContext, reader bson.ValueReader, value reflect.Value) error {
	if !canDecodeInto(value, c.typeOf) {
		return ErrValue
	}
	temporary := reflect.New(c.typeOf).Elem()
	if err := c.decode(reader, temporary); err != nil {
		return ErrValue
	}
	value.Set(temporary)
	return nil
}

func canDecodeInto(v reflect.Value, want reflect.Type) bool {
	return v.IsValid() && v.CanSet() && v.Type() == want
}

func (c *codec) encode(w bson.ValueWriter, v reflect.Value) error {
	switch {
	case c.typeOf.Kind() == reflect.Pointer:
		return c.encodePointer(w, v)
	case c.representation.Type != nil:
		return c.encodeConcept(w, v)
	case c.typeOf.Kind() == reflect.Slice:
		return c.encodeArray(w, v)
	case len(c.fields) == 0:
		return encodeScalar(w, v)
	default:
		return c.encodeDocument(w, v)
	}
}

func (c *codec) encodePointer(w bson.ValueWriter, v reflect.Value) error {
	if v.IsNil() {
		return w.WriteNull()
	}
	return c.element.encode(w, v.Elem())
}

func (c *codec) decode(r bson.ValueReader, v reflect.Value) error {
	switch {
	case r.Type() == bson.TypeNull:
		return c.decodeNull(r, v)
	case c.typeOf.Kind() == reflect.Pointer:
		v.Set(reflect.New(c.typeOf.Elem()))
		return c.element.decode(r, v.Elem())
	case c.representation.Type != nil:
		return c.decodeConceptValue(r, v)
	case c.typeOf.Kind() == reflect.Slice:
		return c.decodeArray(r, v)
	case len(c.fields) == 0:
		return c.decodeScalar(r, v)
	default:
		return c.decodeDocument(r, v)
	}
}

func (c *codec) decodeScalar(r bson.ValueReader, v reflect.Value) error {
	if c.identity && v.Type() == reflect.TypeFor[concepts.TimeOnly]() {
		return decodeDateTime(r, v)
	}
	return decodeScalar(r, v)
}

func (c *codec) decodeNull(r bson.ValueReader, v reflect.Value) error {
	kind := c.typeOf.Kind()
	if kind != reflect.Pointer && kind != reflect.Slice {
		return ErrValue
	}
	if err := r.ReadNull(); err != nil {
		return err
	}
	if kind == reflect.Slice {
		v.Set(reflect.MakeSlice(c.typeOf, 0, 0))
	}
	return nil
}

func (c *codec) encodeConcept(w bson.ValueWriter, v reflect.Value) error {
	data, err := json.Marshal(v.Interface())
	if err != nil || concepts.CheckJSON(c.representation, data) != nil {
		return ErrValue
	}
	underlying := reflect.New(c.representation.Type)
	if err := json.Unmarshal(data, underlying.Interface()); err != nil {
		return ErrValue
	}
	return encodeScalar(w, underlying.Elem())
}

func (c *codec) decodeConceptValue(r bson.ValueReader, v reflect.Value) error {
	if r.Type() == bson.TypeEmbeddedDocument {
		return c.decodeConceptDocument(r, v)
	}
	return c.decodeConcept(r, v)
}

func (c *codec) decodeConceptDocument(r bson.ValueReader, v reflect.Value) error {
	document, err := r.ReadDocument()
	if err != nil {
		return err
	}
	key, element, err := document.ReadElement()
	if err != nil || !isConceptValueKey(key) {
		return ErrValue
	}
	if err := c.decodeConcept(element, v); err != nil {
		return err
	}
	if _, _, err := document.ReadElement(); !errors.Is(err, bson.ErrEOD) {
		return ErrValue
	}
	return nil
}

func isConceptValueKey(key string) bool {
	return key == "Value" || key == "value"
}

func (c *codec) decodeConcept(r bson.ValueReader, v reflect.Value) error {
	underlying := reflect.New(c.representation.Type).Elem()
	if err := c.decodeScalar(r, underlying); err != nil {
		return err
	}
	data, err := json.Marshal(underlying.Interface())
	if err != nil || concepts.CheckJSON(c.representation, data) != nil {
		return ErrValue
	}
	if err := json.Unmarshal(data, v.Addr().Interface()); err != nil {
		return ErrValue
	}
	return nil
}

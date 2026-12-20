// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"errors"
	"reflect"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func (c *codec) encodeArray(w bson.ValueWriter, v reflect.Value) error {
	array, err := w.WriteArray()
	if err != nil {
		return err
	}
	for i := 0; i < v.Len(); i++ {
		element, err := array.WriteArrayElement()
		if err != nil {
			return err
		}
		if err := c.element.encode(element, v.Index(i)); err != nil {
			return err
		}
	}
	return array.WriteArrayEnd()
}

func (c *codec) decodeArray(r bson.ValueReader, v reflect.Value) error {
	array, err := r.ReadArray()
	if err != nil {
		return err
	}
	v.Set(reflect.MakeSlice(c.typeOf, 0, 0))
	for {
		element, err := array.ReadValue()
		if errors.Is(err, bson.ErrEOA) {
			return nil
		}
		if err != nil {
			return err
		}
		value := reflect.New(c.typeOf.Elem()).Elem()
		if err := c.element.decode(element, value); err != nil {
			return err
		}
		v.Set(reflect.Append(v, value))
	}
}

func (c *codec) encodeDocument(w bson.ValueWriter, v reflect.Value) error {
	document, err := w.WriteDocument()
	if err != nil {
		return err
	}
	for _, f := range c.fields {
		if err := f.encodeDocumentField(document, v.Field(f.index)); err != nil {
			return err
		}
	}
	return document.WriteDocumentEnd()
}

func (f field) encodeDocumentField(document bson.DocumentWriter, value reflect.Value) error {
	if f.omit && emptyValue(value) {
		return nil
	}
	if f.name == "_id" && nilPointer(value) {
		return ErrValue
	}
	element, err := document.WriteDocumentElement(f.name)
	if err != nil {
		return err
	}
	return f.codec.encode(element, value)
}

func emptyValue(v reflect.Value) bool {
	if v.Kind() == reflect.Slice || v.Kind() == reflect.String {
		return v.Len() == 0
	}
	return v.IsZero()
}

func nilPointer(v reflect.Value) bool {
	return v.Kind() == reflect.Pointer && v.IsNil()
}

func (c *codec) decodeDocument(r bson.ValueReader, v reflect.Value) error {
	document, err := r.ReadDocument()
	if err != nil {
		return ErrValue
	}
	seen := make(map[string]bool)
	c.initSliceFields(v)
	for {
		key, element, err := document.ReadElement()
		if errors.Is(err, bson.ErrEOD) {
			return c.checkDocumentIdentity(seen)
		}
		if err != nil {
			return err
		}
		if seen[key] {
			return ErrValue
		}
		seen[key] = true
		if err := c.decodeDocumentElement(key, element, v); err != nil {
			return err
		}
	}
}

func (c *codec) initSliceFields(v reflect.Value) {
	for _, f := range c.fields {
		if f.codec.typeOf.Kind() == reflect.Slice {
			v.Field(f.index).Set(reflect.MakeSlice(f.codec.typeOf, 0, 0))
		}
	}
}

func (c *codec) decodeDocumentElement(key string, element bson.ValueReader, v reflect.Value) error {
	for _, f := range c.fields {
		if f.name == key {
			return f.decodeDocumentField(element, v)
		}
	}
	return element.Skip()
}

func (f field) decodeDocumentField(element bson.ValueReader, v reflect.Value) error {
	if f.name == "_id" && element.Type() == bson.TypeNull {
		return ErrValue
	}
	return f.codec.decode(element, v.Field(f.index))
}

func (c *codec) checkDocumentIdentity(seen map[string]bool) error {
	for _, f := range c.fields {
		if f.name == "_id" && !seen["_id"] {
			return ErrValue
		}
	}
	return nil
}

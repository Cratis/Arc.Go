// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"bytes"
	"context"
	"reflect"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func (r *Renderer[T]) materialize(ctx context.Context, raw []bson.Raw) ([]T, error) {
	if r.collection.options.Ownership == ChronicleOwned {
		return r.releaseSnapshot(ctx, raw)
	}
	data := make([]T, len(raw))
	for i := range raw {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		decoder := bson.NewDecoder(bson.NewDocumentReader(bytes.NewReader(raw[i])))
		decoder.SetRegistry(r.collection.registry)
		if err := decoder.Decode(&data[i]); err != nil {
			return nil, &operationError{"decode", err}
		}
	}
	return data, nil
}

func (r *Renderer[T]) releaseSnapshot(ctx context.Context, raw []bson.Raw) ([]T, error) {
	identities, err := snapshotIdentities(raw)
	if err != nil {
		return nil, err
	}
	data, err := r.options.Release(ctx, raw)
	if err != nil {
		return nil, &operationError{"release", err}
	}
	if len(data) != len(raw) {
		return nil, ErrValue
	}
	if err := r.validateReleasedIdentities(ctx, identities, data); err != nil {
		return nil, err
	}
	if data == nil {
		data = []T{}
	}
	return data, nil
}

func snapshotIdentities(raw []bson.Raw) ([]bson.RawValue, error) {
	identities := make([]bson.RawValue, len(raw))
	for i := range raw {
		identity, err := rawIdentity(raw[i])
		if err != nil {
			return nil, err
		}
		identities[i] = identity
	}
	return identities, nil
}

func (r *Renderer[T]) validateReleasedIdentities(ctx context.Context, identities []bson.RawValue, data []T) error {
	decodedIdentities := make([]any, 0, len(identities))
	for i := range identities {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Only after release, decode the identity with the declared codec.
		// Protected fields never go through ordinary sink materialization.
		id := reflect.New(r.collection.id.codec.typeOf).Elem()
		if err := identities[i].UnmarshalWithRegistry(r.collection.identities, id.Addr().Interface()); err != nil {
			return ErrValue
		}
		// Distinct BSON IDs can coerce to the same typed identity (for
		// example int32(1)/"1" or binary/string UUIDs). Correspondence is
		// then ambiguous even if each released position appears equal.
		identity := id.Interface()
		if slices.ContainsFunc(decodedIdentities, func(prior any) bool { return reflect.DeepEqual(prior, identity) }) {
			return ErrValue
		}
		decodedIdentities = append(decodedIdentities, identity)
		if !reflect.DeepEqual(identity, reflect.ValueOf(data[i]).Field(r.collection.id.index).Interface()) {
			return ErrValue
		}
	}
	return nil
}

func rawIdentity(raw bson.Raw) (bson.RawValue, error) {
	elements, err := raw.Elements()
	if err != nil {
		return bson.RawValue{}, ErrValue
	}
	var identity bson.RawValue
	for _, element := range elements {
		if element.Key() != "_id" {
			continue
		}
		if identity.Type != 0 {
			return bson.RawValue{}, ErrValue
		}
		identity = element.Value()
	}
	if identity.Type == 0 || identity.Type == bson.TypeNull {
		return bson.RawValue{}, ErrValue
	}
	identity.Value = bytes.Clone(identity.Value)
	return identity, nil
}

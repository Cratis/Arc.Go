// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"bytes"
	"context"
	"encoding"
	"reflect"
	"strconv"

	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// The physical names Chronicle gives a rehearsal's read models and the instances it removed.
const (
	// LayerSeparator separates a collection from the rehearsal it belongs to: Chronicle keeps a
	// rehearsal's documents of a collection in {collection}~{rehearsal} beside production's.
	LayerSeparator = "~"
	// TombstonesCollection is the collection Chronicle keeps the instances a rehearsal removed
	// in, in the rehearsal's own event store database.
	TombstonesCollection = "branch-tombstones"
	// DefaultNamespace is the Chronicle namespace of the default tenant.
	DefaultNamespace = "Default"
	// overlayLayerField marks each document with its layer, the rehearsal's being nearest.
	overlayLayerField = "__cratisOverlayLayer"
	// overlayDocumentField holds the nearest document of an identifier while grouping.
	overlayDocumentField = "__cratisOverlayDocument"
	// maxRemovedKeys bounds the instances a rehearsal may have removed from one collection.
	maxRemovedKeys = 100_000
)

// RehearsalCollectionName returns the name Chronicle gives a rehearsal's documents of a
// collection: {collection}~{lowercased rehearsal}.
func RehearsalCollectionName(collection string, rehearsal rehearsals.Name) string {
	return collection + LayerSeparator + rehearsal.PhysicalName()
}

// TombstoneDatabaseName returns the event store database Chronicle keeps a rehearsal's
// tombstones in: {event store}+es+{namespace}~{lowercased rehearsal}, where the event store is
// the collection's base database and the namespace is Default for the default tenant and the
// tenant otherwise.
func TombstoneDatabaseName(base string, tenant tenancy.ID, rehearsal rehearsals.Name) (string, error) {
	namespace := DefaultNamespace
	if !tenant.IsDefault() {
		namespace = tenant.String()
	}
	name := base + "+es+" + namespace + LayerSeparator + rehearsal.PhysicalName()
	if !validDatabase(base) || rehearsal.IsProduction() || !validDatabase(name) {
		return "", ErrConfiguration
	}
	return name, nil
}

// overlayStages reads a collection through a rehearsal: production's documents, less those the
// rehearsal removed, unioned with the rehearsal's own, of which the rehearsal's shadows
// production's for the same _id. The query's filter, sort and window follow, so a document the
// rehearsal changed is filtered on what the rehearsal has, and counts see the overlaid collection.
func overlayStages(rehearsalCollection string, removed bson.A) mongo.Pipeline {
	stages := mongo.Pipeline{}
	if len(removed) > 0 {
		stages = append(stages, bson.D{{Key: "$match", Value: bson.D{{Key: "_id", Value: bson.D{{Key: "$nin", Value: removed}}}}}})
	}
	return append(stages,
		bson.D{{Key: "$set", Value: bson.D{{Key: overlayLayerField, Value: int32(1)}}}},
		bson.D{{Key: "$unionWith", Value: bson.D{
			{Key: "coll", Value: rehearsalCollection},
			{Key: "pipeline", Value: bson.A{bson.D{{Key: "$set", Value: bson.D{{Key: overlayLayerField, Value: int32(0)}}}}}},
		}}},
		bson.D{{Key: "$sort", Value: bson.D{{Key: "_id", Value: int32(1)}, {Key: overlayLayerField, Value: int32(1)}}}},
		bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$_id"}, {Key: overlayDocumentField, Value: bson.D{{Key: "$first", Value: "$$ROOT"}}}}}},
		bson.D{{Key: "$replaceWith", Value: "$" + overlayDocumentField}},
		bson.D{{Key: "$unset", Value: overlayLayerField}},
	)
}

// removedIDs turns the canonical keys Chronicle records for removed instances into the _id
// values documents store. Each key is kept as text, which covers string identifiers and
// composite keys, and, when it parses into the type of the identifier, also as that value
// encoded with the collection's codecs.
func (c *Collection[T]) removedIDs(keys []string) bson.A {
	ids := bson.A{}
	seen := map[string]bool{}
	add := func(value bson.RawValue) {
		key := string(rune(value.Type)) + string(value.Value)
		if !seen[key] {
			seen[key] = true
			ids = append(ids, value)
		}
	}
	for _, key := range keys {
		if kind, text, err := bson.MarshalValue(key); err == nil {
			add(bson.RawValue{Type: kind, Value: text})
		}
		if value, ok := c.identifierFor(key); ok {
			add(value)
		}
	}
	return ids
}

// identifierFor parses a canonical key into the type of the identifier and encodes it.
func (c *Collection[T]) identifierFor(key string) (bson.RawValue, bool) {
	typ := c.id.codec.typeOf
	value := reflect.New(typ)
	switch typ.Kind() {
	case reflect.String:
		value.Elem().SetString(key)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		parsed, err := strconv.ParseInt(key, 10, typ.Bits())
		if err != nil {
			return bson.RawValue{}, false
		}
		value.Elem().SetInt(parsed)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		parsed, err := strconv.ParseUint(key, 10, typ.Bits())
		if err != nil {
			return bson.RawValue{}, false
		}
		value.Elem().SetUint(parsed)
	case reflect.Float32, reflect.Float64:
		parsed, err := strconv.ParseFloat(key, typ.Bits())
		if err != nil {
			return bson.RawValue{}, false
		}
		value.Elem().SetFloat(parsed)
	default:
		text, ok := value.Interface().(encoding.TextUnmarshaler)
		if !ok || text.UnmarshalText([]byte(key)) != nil {
			return bson.RawValue{}, false
		}
	}
	var buffer bytes.Buffer
	encoder := bson.NewEncoder(bson.NewDocumentWriter(&buffer))
	encoder.SetRegistry(c.registry)
	if err := encoder.Encode(bson.D{{Key: "_id", Value: value.Elem().Interface()}}); err != nil {
		return bson.RawValue{}, false
	}
	id, err := bson.Raw(buffer.Bytes()).LookupErr("_id")
	if err != nil {
		return bson.RawValue{}, false
	}
	id.Value = bytes.Clone(id.Value)
	return id, true
}

// removedKeys reads the canonical keys of the instances a rehearsal removed from the collection.
func (c *Collection[T]) removedKeys(ctx context.Context, tenant tenancy.ID, rehearsal rehearsals.Name) ([]string, error) {
	database, err := TombstoneDatabaseName(c.options.Database, tenant, rehearsal)
	if err != nil {
		return nil, err
	}
	tombstones := c.client.Database(database, options.Database().SetReadPreference(readpref.Primary()).SetReadConcern(readconcern.Majority())).Collection(TombstonesCollection)
	filter := bson.D{{Key: "suffix", Value: rehearsal.PhysicalName()}, {Key: "container", Value: c.options.Name}}
	cursor, err := tombstones.Find(ctx, filter, options.Find().SetProjection(bson.D{{Key: "key", Value: 1}, {Key: "_id", Value: 0}}).SetBatchSize(512))
	if err != nil {
		return nil, &operationError{"read tombstones", err}
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()
	keys := []string{}
	for cursor.Next(ctx) {
		if key, ok := cursor.Current.Lookup("key").StringValueOK(); ok {
			if len(keys) >= maxRemovedKeys {
				return nil, ErrLimit
			}
			keys = append(keys, key)
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, &operationError{"read tombstones", err}
	}
	return keys, nil
}

// forRehearsal opens the collection as a rehearsal sees it, reading what the rehearsal removed.
func (c *Collection[T]) forRehearsal(ctx context.Context, tenant tenancy.ID, rehearsal rehearsals.Name) (snapshotCollection, error) {
	production, err := c.forTenant(tenant)
	if err != nil {
		return nil, err
	}
	layer := RehearsalCollectionName(c.options.Name, rehearsal)
	database, _ := DatabaseName(c.options.Database, tenant)
	if !validCollection(database, layer) {
		return nil, ErrConfiguration
	}
	keys, err := c.removedKeys(ctx, tenant, rehearsal)
	if err != nil {
		return nil, err
	}
	return overlayCollection{collection: production, stages: overlayStages(layer, c.removedIDs(keys))}, nil
}

// overlayCollection counts and finds through a rehearsal's overlay with aggregations.
type overlayCollection struct {
	collection *mongo.Collection
	stages     mongo.Pipeline
}

func (o overlayCollection) pipeline(filter bson.Raw, more ...bson.D) mongo.Pipeline {
	pipeline := append(mongo.Pipeline{}, o.stages...)
	pipeline = append(pipeline, bson.D{{Key: "$match", Value: filter}})
	return append(pipeline, more...)
}

func (o overlayCollection) aggregate(ctx context.Context, pipeline mongo.Pipeline) (*mongo.Cursor, error) {
	return o.collection.Aggregate(ctx, pipeline, options.Aggregate().SetCollation(&options.Collation{Locale: "simple"}).SetAllowDiskUse(true).SetBatchSize(64))
}

func (o overlayCollection) count(ctx context.Context, filter bson.Raw) (int64, error) {
	cursor, err := o.aggregate(ctx, o.pipeline(filter, bson.D{{Key: "$count", Value: "n"}}))
	if err != nil {
		return 0, err
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()
	if !cursor.Next(ctx) {
		return 0, cursor.Err()
	}
	value := cursor.Current.Lookup("n")
	if count, ok := value.AsInt64OK(); ok {
		return count, nil
	}
	return 0, ErrValue
}

func (o overlayCollection) find(ctx context.Context, filter bson.Raw, w snapshotWindow) (snapshotCursor, error) {
	window := []bson.D{{{Key: "$sort", Value: w.sort}}}
	if w.skip > 0 {
		window = append(window, bson.D{{Key: "$skip", Value: w.skip}})
	}
	window = append(window, bson.D{{Key: "$limit", Value: w.limit}})
	cursor, err := o.aggregate(ctx, o.pipeline(filter, window...))
	if cursor == nil {
		return nil, err
	}
	return driverCursor{cursor}, err
}

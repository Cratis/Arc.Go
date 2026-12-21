// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/base32"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// The physical names Chronicle gives a rehearsal's or branch's read models and the instances it
// removed.
const (
	// LayerSeparator separates a collection from the rehearsal or branch it belongs to: Chronicle
	// keeps a rehearsal's documents of a collection in {collection}~{rehearsal} beside
	// production's, a branch of production's in {collection}~{branch} and a branch of a
	// rehearsal's in {collection}~{rehearsal}~{branch}.
	LayerSeparator = "~"
	// TombstonesCollection is the collection Chronicle keeps the instances a rehearsal removed
	// in, in the rehearsal's own event store database. A branch keeps them in
	// {TombstonesCollection}~{branch}, in the event store database of its origin.
	TombstonesCollection = "branch-tombstones"
	// DefaultNamespace is the Chronicle namespace of the default tenant.
	DefaultNamespace = "Default"
	// LastHandledEventSequenceNumberField is where Chronicle keeps the sequence number of the last
	// event that changed a document. A branch of production reads only production's documents
	// last changed at or before its fork point.
	LastHandledEventSequenceNumberField = "__lastHandledEventSequenceNumber"
	// BranchSuffixLength is the number of characters in a branch's suffix.
	BranchSuffixLength = 10
	// overlayLayerField marks each document with its layer, the nearest being 0.
	overlayLayerField = "__cratisOverlayLayer"
	// overlayDocumentField holds the nearest document of an identifier while grouping.
	overlayDocumentField = "__cratisOverlayDocument"
	// maxRemovedKeys bounds the instances a layer may have removed from one collection.
	maxRemovedKeys = 100_000
)

// overlayLayer is a rehearsal, a branch of production or a branch of a rehearsal, by the
// physical names Chronicle gives them.
type overlayLayer struct{ rehearsal, branch string }

// suffix is what Chronicle appends to a collection for the layer, and records its tombstones by.
func (l overlayLayer) suffix() string {
	switch {
	case l.rehearsal == "":
		return l.branch
	case l.branch == "":
		return l.rehearsal
	default:
		return l.rehearsal + LayerSeparator + l.branch
	}
}

// ReadModelOverlay is what a query reads read models through: the read models of a rehearsal or
// branch on top of production's, as Arc .NET's ReadModelOverlay. The zero value reads production.
//
// An instance a layer has is read from it; one it removed is hidden from the layers below, and
// the rest is read from the layer below. A branch of production reads production as it was at its
// fork point; a branch of a rehearsal reads the rehearsal as it is now.
type ReadModelOverlay struct {
	layers    []overlayLayer // nearest first
	forkPoint *uint64
}

// RehearsalOverlay returns the overlay of a rehearsal, read on top of production. A query in a
// rehearsal reads through it without entering it.
func RehearsalOverlay(rehearsal rehearsals.Name) ReadModelOverlay {
	if rehearsal.IsProduction() {
		return ReadModelOverlay{}
	}
	return ReadModelOverlay{layers: []overlayLayer{{rehearsal: rehearsal.PhysicalName()}}}
}

// BranchOverlay returns the overlay of a branch, read on top of its origin: the branch's
// identifier, the rehearsal it was started from (empty for production) and, for a branch of
// production, the sequence number production is read at (nil reads production as it is now). A
// branch of a rehearsal reads the rehearsal live, so its fork point is ignored. The Chronicle
// integration's branch handle returns exactly these from its ReadModelOverlay method:
//
//	ctx = mongodb.WithOverlay(ctx, mongodb.BranchOverlay(branch.ReadModelOverlay()))
func BranchOverlay(branchID string, rehearsal rehearsals.Name, forkPoint *uint64) ReadModelOverlay {
	branch := BranchSuffix(branchID)
	if rehearsal.IsProduction() {
		overlay := ReadModelOverlay{layers: []overlayLayer{{branch: branch}}}
		if forkPoint != nil {
			point := *forkPoint
			overlay.forkPoint = &point
		}
		return overlay
	}
	physical := rehearsal.PhysicalName()
	return ReadModelOverlay{layers: []overlayLayer{{rehearsal: physical, branch: branch}, {rehearsal: physical}}}
}

// BranchSuffix returns the suffix Chronicle derives from a branch's identifier: the first ten
// characters of the lowercase base32 of its SHA-256.
func BranchSuffix(branchID string) string {
	hash := sha256.Sum256([]byte(branchID))
	return strings.ToLower(base32.StdEncoding.EncodeToString(hash[:]))[:BranchSuffixLength]
}

// IsProduction reports whether the overlay reads production only.
func (o ReadModelOverlay) IsProduction() bool { return len(o.layers) == 0 }

// Suffixes returns the suffixes of the layers' collections, nearest first.
func (o ReadModelOverlay) Suffixes() []string {
	suffixes := make([]string, 0, len(o.layers))
	for _, layer := range o.layers {
		suffixes = append(suffixes, layer.suffix())
	}
	return suffixes
}

// ForkPoint returns the sequence number production is read at, for a branch of production.
func (o ReadModelOverlay) ForkPoint() (uint64, bool) {
	if o.forkPoint == nil {
		return 0, false
	}
	return *o.forkPoint, true
}

// overlayKey carries the overlay work entered.
type overlayKey struct{}

// WithOverlay returns ctx whose queries and observations read through an overlay, such as a
// branch's, until the application stops using ctx. It takes precedence over the rehearsal the
// work runs in.
func WithOverlay(ctx context.Context, overlay ReadModelOverlay) context.Context {
	return context.WithValue(ctx, overlayKey{}, overlay)
}

// OverlayFrom returns the overlay the queries of the work in ctx read through: the one entered
// with WithOverlay, otherwise that of the rehearsal the work runs in, otherwise production.
func OverlayFrom(ctx context.Context) ReadModelOverlay {
	if ctx == nil {
		return ReadModelOverlay{}
	}
	if overlay, ok := ctx.Value(overlayKey{}).(ReadModelOverlay); ok {
		return overlay
	}
	return RehearsalOverlay(rehearsals.FromContext(ctx).Name())
}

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
	if rehearsal.IsProduction() {
		return "", ErrConfiguration
	}
	database, _, err := tombstoneLocation(base, tenant, overlayLayer{rehearsal: rehearsal.PhysicalName()})
	return database, err
}

// tombstoneLocation returns where Chronicle keeps the instances a layer removed: in the event
// store database of the layer's rehearsal, {event store}+es+{namespace}~{rehearsal}, or of
// production, {event store}+es+{namespace}, for a branch of production; in TombstonesCollection,
// or {TombstonesCollection}~{branch} for a branch.
func tombstoneLocation(base string, tenant tenancy.ID, layer overlayLayer) (string, string, error) {
	namespace := DefaultNamespace
	if !tenant.IsDefault() {
		namespace = tenant.String()
	}
	database := base + "+es+" + namespace
	if layer.rehearsal != "" {
		database += LayerSeparator + layer.rehearsal
	}
	collection := TombstonesCollection
	if layer.branch != "" {
		collection += LayerSeparator + layer.branch
	}
	if !validDatabase(base) {
		return "", "", ErrConfiguration
	}
	if !validDatabase(database) || !validCollection(database, collection) {
		return "", "", ErrConfiguration
	}
	return database, collection, nil
}

// overlayStages reads a collection through an overlay: production's documents, less those any
// layer removed and, for a branch of production, those changed after its fork point, unioned
// with each layer's own documents, less those a nearer layer removed. The nearest layer's
// document shadows the others for the same _id. The query's filter, sort and window follow, so a
// document a layer changed is filtered on what the layer has, and counts see the overlaid
// collection. removed holds the identifiers each layer removed, nearest first.
func overlayStages(collection string, overlay ReadModelOverlay, removed []bson.A) mongo.Pipeline {
	layers := len(overlay.layers)
	stages := without(removed)
	if forkPoint, ok := overlay.ForkPoint(); ok {
		stages = append(stages, bson.D{{Key: "$match", Value: bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: LastHandledEventSequenceNumberField, Value: bson.D{{Key: "$exists", Value: false}}}},
			bson.D{{Key: LastHandledEventSequenceNumberField, Value: bson.D{{Key: "$lte", Value: int64(min(forkPoint, math.MaxInt64))}}}},
		}}}}})
	}
	stages = append(stages, bson.D{{Key: "$set", Value: bson.D{{Key: overlayLayerField, Value: int32(layers)}}}})
	for layer := range layers {
		pipeline := bson.A{}
		for _, stage := range without(removed[:min(layer, len(removed))]) {
			pipeline = append(pipeline, stage)
		}
		pipeline = append(pipeline, bson.D{{Key: "$set", Value: bson.D{{Key: overlayLayerField, Value: int32(layer)}}}})
		stages = append(stages, bson.D{{Key: "$unionWith", Value: bson.D{
			{Key: "coll", Value: collection + LayerSeparator + overlay.layers[layer].suffix()},
			{Key: "pipeline", Value: pipeline},
		}}})
	}
	return append(stages,
		bson.D{{Key: "$sort", Value: bson.D{{Key: "_id", Value: int32(1)}, {Key: overlayLayerField, Value: int32(1)}}}},
		bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$_id"}, {Key: overlayDocumentField, Value: bson.D{{Key: "$first", Value: "$$ROOT"}}}}}},
		bson.D{{Key: "$replaceWith", Value: "$" + overlayDocumentField}},
		bson.D{{Key: "$unset", Value: overlayLayerField}},
	)
}

// without matches the documents whose _id none of the layers removed.
func without(removed []bson.A) mongo.Pipeline {
	all := bson.A{}
	for _, ids := range removed {
		all = append(all, ids...)
	}
	if len(all) == 0 {
		return mongo.Pipeline{}
	}
	return mongo.Pipeline{bson.D{{Key: "$match", Value: bson.D{{Key: "_id", Value: bson.D{{Key: "$nin", Value: all}}}}}}}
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
	value := reflect.New(c.id.codec.typeOf)
	if !setIdentifierFromKey(value.Elem(), key) {
		return bson.RawValue{}, false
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

func setIdentifierFromKey(value reflect.Value, key string) bool {
	typ := value.Type()
	switch typ.Kind() {
	case reflect.String:
		value.SetString(key)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		parsed, err := strconv.ParseInt(key, 10, typ.Bits())
		if err != nil {
			return false
		}
		value.SetInt(parsed)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		parsed, err := strconv.ParseUint(key, 10, typ.Bits())
		if err != nil {
			return false
		}
		value.SetUint(parsed)
	case reflect.Float32, reflect.Float64:
		parsed, err := strconv.ParseFloat(key, typ.Bits())
		if err != nil {
			return false
		}
		value.SetFloat(parsed)
	default:
		return unmarshalIdentifierText(value.Addr().Interface(), key)
	}
	return true
}

func unmarshalIdentifierText(pointer any, key string) bool {
	text, ok := pointer.(encoding.TextUnmarshaler)
	return ok && text.UnmarshalText([]byte(key)) == nil
}

// removedKeys reads the canonical keys of the instances a layer removed from the collection.
func (c *Collection[T]) removedKeys(ctx context.Context, tenant tenancy.ID, layer overlayLayer) ([]string, error) {
	database, collection, err := tombstoneLocation(c.options.Database, tenant, layer)
	if err != nil {
		return nil, err
	}
	tombstones := c.client.Database(database, options.Database().SetReadPreference(readpref.Primary()).SetReadConcern(readconcern.Majority())).Collection(collection)
	filter := bson.D{{Key: "suffix", Value: layer.suffix()}, {Key: "container", Value: c.options.Name}}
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

// forOverlay opens the collection as an overlay sees it, reading what each layer removed.
func (c *Collection[T]) forOverlay(ctx context.Context, tenant tenancy.ID, overlay ReadModelOverlay) (snapshotCollection, error) {
	production, err := c.forTenant(tenant)
	if err != nil {
		return nil, err
	}
	database, _ := DatabaseName(c.options.Database, tenant)
	removed := make([]bson.A, 0, len(overlay.layers))
	for _, layer := range overlay.layers {
		if !validCollection(database, c.options.Name+LayerSeparator+layer.suffix()) {
			return nil, ErrConfiguration
		}
		keys, err := c.removedKeys(ctx, tenant, layer)
		if err != nil {
			return nil, err
		}
		removed = append(removed, c.removedIDs(keys))
	}
	return overlayCollection{collection: production, stages: overlayStages(c.options.Name, overlay, removed)}, nil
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

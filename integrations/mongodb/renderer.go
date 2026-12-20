// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"context"
	"errors"
	"math"
	"runtime/debug"
	"time"

	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/tenancy"
	"github.com/cratis/arc.go/validation"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Find is a trusted application-authored BSON selection, not request-supplied
// MongoDB syntax. Execute freezes Filter once; nil means an empty selection
// predicate. Do not mutate its graph concurrently with Execute. For Chronicle
// sinks, only approved cleartext fields may be filtered or sorted.
type Find[T any] struct {
	// Filter uses storage BSON names, including any declared overrides.
	Filter bson.D
}

// RendererOptions configures authorization, publication and retention bounds.
// Callbacks are synchronous, must honor cancellation and may run concurrently.
// The integration cannot stop a callback that ignores its context.
type RendererOptions[T any] struct {
	// RowFilter is mandatory and evaluated once after Arc admission. A nil
	// returned filter denies execution; explicit bson.D{} permits all rows.
	// The frozen predicate is ANDed with Filter, never overwritten by it.
	RowFilter func(context.Context, queries.QueryContext) (bson.D, error)
	// Release is mandatory for ChronicleOwned and rejected for ApplicationOwned.
	// It receives complete copied BSON, including ciphertext and lineage, before
	// typed decoding. The caller owns mapping and actual Chronicle release.
	// Return exactly the same row count/order/identities; failure publishes
	// neither data nor total. The callback must not mutate or retain its input.
	Release func(context.Context, []bson.Raw) ([]T, error)
	// MaxItems bounds retained documents; zero means 1000. Positive overrides
	// must be below MaxInt32, leaving space for an overflow-detection row.
	MaxItems int
	// MaxBSONBytes bounds retained raw BSON; zero means 16 MiB.
	MaxBSONBytes int64
	// Timeout bounds the whole operation; zero means ten seconds. Cursor Close
	// has a separate detached five-second budget. Negative options are invalid.
	Timeout time.Duration
}

// Renderer implements Arc's exact Find[T] -> []T snapshot boundary. Construct it
// with NewRenderer; zero is invalid. It borrows its immutable collection/client
// and is concurrently callable when application callbacks are. Count and find
// use primary/majority reads and simple collation, but are NOT one atomic
// snapshot. Driver read retry settings remain application-owned.
type Renderer[T any] struct {
	collection *Collection[T]
	options    RendererOptions[T]
	open       func(tenancy.ID) (snapshotCollection, error)
	// overlay opens the collection as a rehearsal or branch sees it.
	overlay func(context.Context, tenancy.ID, ReadModelOverlay) (snapshotCollection, error)
}

// NewRenderer validates/copies options without I/O, goroutines, callbacks or
// client ownership transfer. It does not retain an operation scope or context.
func NewRenderer[T any](collection *Collection[T], config RendererOptions[T]) (*Renderer[T], error) {
	if !validRendererCollection(collection) || !config.valid() {
		return nil, ErrConfiguration
	}
	if collection.options.Ownership == ChronicleOwned && config.Release == nil {
		return nil, ErrReleaseRequired
	}
	if collection.options.Ownership == ApplicationOwned && config.Release != nil {
		return nil, ErrConfiguration
	}
	config.setDefaults()
	return &Renderer[T]{collection: collection, options: config, open: func(tenant tenancy.ID) (snapshotCollection, error) {
		c, err := collection.forTenant(tenant)
		if err != nil {
			return nil, err
		}
		return driverCollection{c}, nil
	}, overlay: collection.forOverlay}, nil
}

func validRendererCollection[T any](collection *Collection[T]) bool {
	return collection != nil && collection.client != nil && collection.registry != nil
}

func (config RendererOptions[T]) valid() bool {
	return config.RowFilter != nil && config.MaxItems >= 0 && config.MaxItems < math.MaxInt32 &&
		config.MaxBSONBytes >= 0 && config.Timeout >= 0
}

func (config *RendererOptions[T]) setDefaults() {
	if config.MaxItems == 0 {
		config.MaxItems = 1000
	}
	if config.MaxBSONBytes == 0 {
		config.MaxBSONBytes = 16 << 20
	}
	if config.Timeout == 0 {
		config.Timeout = 10 * time.Second
	}
}

// Execute counts authorized rows, sorts/windows on the server, copies bounded
// cursor documents, then decodes or releases them. No partial page or total
// escapes on any failure, panic, cancellation or cursor cleanup error. Limits
// reject rather than silently truncate. Arc performs interception afterwards.
//
// In a rehearsal, the rows are read through its overlay: production's documents,
// less those the rehearsal removed (its tombstones), with the rehearsal's own
// documents ({collection}~{rehearsal}) shadowing production's. Filters, sorting,
// paging and the total apply to the overlaid collection.
func (r *Renderer[T]) Execute(ctx context.Context, query Find[T], c queries.QueryContext) (result queries.RendererResult[[]T], err error) {
	if ctx == nil || !r.configured() {
		return result, ErrConfiguration
	}
	ctx, cancel := context.WithTimeout(ctx, r.options.Timeout)
	defer cancel()
	var cursor snapshotCursor
	defer finishSnapshot(ctx, &cursor, &result, &err)

	selection, err := r.prepareSnapshot(ctx, query.Filter, c)
	if err != nil {
		return result, err
	}
	collection, err := r.openSnapshot(ctx, c)
	if err != nil {
		return result, err
	}
	total, err := r.countSnapshot(ctx, collection, selection)
	if err != nil {
		return result, err
	}
	window := selection.window(r.options.MaxItems)
	cursor, err = findSnapshotCursor(ctx, collection, selection.filter, window)
	if err != nil {
		return result, err
	}
	raw, err := r.copySnapshot(ctx, cursor, window.limit)
	if err != nil {
		return result, err
	}
	data, err := r.materialize(ctx, raw)
	if err != nil {
		return result, err
	}
	return queries.RendererResult[[]T]{Data: data, TotalItems: total}, nil
}

func (r *Renderer[T]) configured() bool {
	return r != nil && r.collection != nil && r.open != nil
}

func finishSnapshot[T any](ctx context.Context, cursor *snapshotCursor, result *queries.RendererResult[[]T], err *error) {
	if value := recover(); value != nil {
		*err = &execution.PanicError{Value: value, Stack: debug.Stack()}
	}
	if *cursor != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		*err = errors.Join(*err, closeCursor(cleanup, *cursor))
		stop()
	}
	*err = errors.Join(*err, ctx.Err())
	if *err != nil {
		*result = queries.RendererResult[[]T]{}
	}
}

// Consuming interfaces stay private: applications configure the official client,
// not a provider-specific driver mock or alternate public database API.
type snapshotCollection interface {
	count(context.Context, bson.Raw) (int64, error)
	find(context.Context, bson.Raw, snapshotWindow) (snapshotCursor, error)
}
type snapshotWindow struct {
	sort        bson.D
	skip, limit int64
}
type snapshotCursor interface {
	next(context.Context) bool
	current() bson.Raw
	err() error
	close(context.Context) error
}
type driverCollection struct{ collection *mongo.Collection }

func (d driverCollection) count(ctx context.Context, filter bson.Raw) (int64, error) {
	return d.collection.CountDocuments(ctx, filter, options.Count().SetCollation(&options.Collation{Locale: "simple"}))
}
func (d driverCollection) find(ctx context.Context, filter bson.Raw, w snapshotWindow) (snapshotCursor, error) {
	cursor, err := d.collection.Find(ctx, filter, options.Find().SetCollation(&options.Collation{Locale: "simple"}).SetSort(w.sort).SetSkip(w.skip).SetLimit(w.limit).SetBatchSize(64))
	if cursor == nil {
		return nil, err
	}
	return driverCursor{cursor}, err
}

type driverCursor struct{ cursor *mongo.Cursor }

func (d driverCursor) next(ctx context.Context) bool   { return d.cursor.Next(ctx) }
func (d driverCursor) current() bson.Raw               { return d.cursor.Current }
func (d driverCursor) err() error                      { return d.cursor.Err() }
func (d driverCursor) close(ctx context.Context) error { return d.cursor.Close(ctx) }
func closeCursor(ctx context.Context, cursor snapshotCursor) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = &execution.PanicError{Value: value, Stack: debug.Stack()}
		}
	}()
	if err := cursor.close(ctx); err != nil {
		return &operationError{"close cursor", err}
	}
	return ctx.Err()
}

type pagingFailure struct{ findings []validation.Result }

func (*pagingFailure) Error() string                            { return "invalid query parameters" }
func (e *pagingFailure) ValidationResults() []validation.Result { return e.findings }

// Local causes remain inspectable; provider-generated text never embeds values.
type operationError struct {
	operation string
	cause     error
}

func (e *operationError) Error() string { return "MongoDB " + e.operation + " failed" }
func (e *operationError) Unwrap() error { return e.cause }

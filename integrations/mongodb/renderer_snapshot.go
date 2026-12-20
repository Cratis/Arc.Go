// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"bytes"
	"context"
	"math"

	"github.com/cratis/arc.go/queries"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type snapshotSelection struct {
	filter bson.Raw
	sort   bson.D
	paging queries.Paging
}

func (r *Renderer[T]) prepareSnapshot(ctx context.Context, filter bson.D, c queries.QueryContext) (snapshotSelection, error) {
	if err := ctx.Err(); err != nil {
		return snapshotSelection{}, err
	}
	p := c.Parameters()
	if err := r.validateSnapshotPaging(p.Paging); err != nil {
		return snapshotSelection{}, err
	}
	sort, err := r.sort(p.Sorting)
	if err != nil {
		return snapshotSelection{}, err
	}
	frozen, err := r.authorizedFilter(ctx, filter, c)
	if err != nil {
		return snapshotSelection{}, err
	}
	return snapshotSelection{filter: frozen, sort: sort, paging: p.Paging}, ctx.Err()
}

func (r *Renderer[T]) validateSnapshotPaging(p queries.Paging) error {
	if findings := p.Validate(); len(findings) != 0 {
		return &pagingFailure{findings}
	}
	if p.IsPaged && int64(p.Size) > int64(r.options.MaxItems) {
		return ErrLimit
	}
	return nil
}

func (r *Renderer[T]) authorizedFilter(ctx context.Context, filter bson.D, c queries.QueryContext) (bson.Raw, error) {
	row, err := r.options.RowFilter(ctx, c)
	if err != nil {
		return nil, &operationError{"row authorization", err}
	}
	if row == nil {
		return nil, ErrConfiguration
	}
	return freezeFilter(r.collection.registry, bson.D{{Key: "$and", Value: bson.A{row, nonnilFilter(filter)}}})
}

func nonnilFilter(filter bson.D) bson.D {
	if filter == nil {
		return bson.D{}
	}
	return filter
}

func (r *Renderer[T]) sort(s queries.Sorting) (bson.D, error) {
	idOrder := bson.E{Key: "_id", Value: int32(1)}
	if s.Field == "" || s.Direction == queries.Unspecified {
		return bson.D{idOrder}, nil
	}
	name, ok := r.collection.sortNames[s.Field]
	if !ok || !validSnapshotSortDirection(s.Direction) {
		return nil, &queries.SortingError{Field: "sortby"}
	}
	direction := int32(1)
	if s.Direction == queries.Descending {
		direction = -1
	}
	result := bson.D{{Key: name, Value: direction}}
	if name == "_id" {
		return result, nil
	}
	return append(result, idOrder), nil
}

func validSnapshotSortDirection(direction queries.SortDirection) bool {
	return direction == queries.Ascending || direction == queries.Descending
}

func (r *Renderer[T]) openSnapshot(ctx context.Context, c queries.QueryContext) (snapshotCollection, error) {
	if overlay := OverlayFrom(ctx); !overlay.IsProduction() {
		return r.overlay(ctx, c.Tenant(), overlay)
	}
	return r.open(c.Tenant())
}

func (r *Renderer[T]) countSnapshot(ctx context.Context, collection snapshotCollection, selection snapshotSelection) (int64, error) {
	total, err := collection.count(ctx, selection.filter)
	if err != nil {
		return 0, &operationError{"count", err}
	}
	if total < 0 {
		return 0, ErrValue
	}
	if snapshotTotalExceedsLimit(selection.paging, total, r.options.MaxItems) {
		return 0, ErrLimit
	}
	return total, ctx.Err()
}

func snapshotTotalExceedsLimit(p queries.Paging, total int64, maxItems int) bool {
	if !p.IsPaged {
		return total > int64(maxItems)
	}
	if total == 0 {
		return false
	}
	// Arc's totalPages converts to int32. Check both the integer ceiling and
	// Arc's double-precision ceiling before that conversion.
	return (total-1)/int64(p.Size)+1 > math.MaxInt32 || math.Ceil(float64(total)/float64(p.Size)) > math.MaxInt32
}

func (s snapshotSelection) window(maxItems int) snapshotWindow {
	if s.paging.IsPaged {
		return snapshotWindow{sort: s.sort, skip: int64(s.paging.Skip()), limit: int64(s.paging.Size)}
	}
	return snapshotWindow{sort: s.sort, limit: int64(maxItems) + 1}
}

func findSnapshotCursor(ctx context.Context, collection snapshotCollection, filter bson.Raw, window snapshotWindow) (snapshotCursor, error) {
	cursor, err := collection.find(ctx, filter, window)
	if err != nil {
		return cursor, &operationError{"find", err}
	}
	if cursor == nil {
		return nil, ErrValue
	}
	return cursor, nil
}

func (r *Renderer[T]) copySnapshot(ctx context.Context, cursor snapshotCursor, limit int64) ([]bson.Raw, error) {
	raw := make([]bson.Raw, 0)
	var retained int64
	for cursor.next(ctx) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		document := cursor.current()
		if r.exceedsSnapshotRetention(len(raw), limit, len(document), retained) {
			return nil, ErrLimit
		}
		copy := bson.Raw(bytes.Clone(document))
		if copy.Validate() != nil {
			return nil, ErrValue
		}
		raw = append(raw, copy)
		retained += int64(len(copy))
	}
	if err := cursor.err(); err != nil {
		return nil, &operationError{"cursor iteration", err}
	}
	return raw, ctx.Err()
}

func (r *Renderer[T]) exceedsSnapshotRetention(items int, limit int64, size int, retained int64) bool {
	return items >= r.options.MaxItems || int64(items) >= limit || int64(size) > r.options.MaxBSONBytes-retained
}

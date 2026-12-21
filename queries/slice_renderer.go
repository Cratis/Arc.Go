// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"reflect"
	"slices"
	"sort"
	"unicode"

	"github.com/cratis/arc.go/internal/modelshape"
)

// SortColumn defines one allowed wire field and a three-way item comparison.
// Compare must not mutate items and must be concurrently callable.
type SortColumn[T any] struct {
	Field   SortField
	Compare func(T, T) int
}

// SliceRenderer opt-in copies membership, counts, stable-sorts, then windows.
// It does not deep-clone models. Plain query slices remain unpaged without it.
type SliceRenderer[T any] struct{ columns []SortColumn[T] }

// NewSliceRenderer rejects duplicate/unknown columns and nil comparisons.
func NewSliceRenderer[T any](columns ...SortColumn[T]) (*SliceRenderer[T], error) {
	t := reflect.TypeFor[T]()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.Name() == "" {
		return nil, ErrInvalidRegistration
	}
	fields, err := modelshape.Fields(t)
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, field := range fields {
		allowed[field.Name] = true
	}
	if err := validateSortColumns(columns, allowed); err != nil {
		return nil, err
	}
	return &SliceRenderer[T]{columns: slices.Clone(columns)}, nil
}

func validateSortColumns[T any](columns []SortColumn[T], allowed map[string]bool) error {
	seen := map[SortField]bool{}
	aliases := map[string]bool{}
	for _, column := range columns {
		if column.Compare == nil || !allowed[string(column.Field)] {
			return ErrInvalidRegistration
		}
		alias := pascal(string(column.Field))
		if seen[column.Field] || aliases[alias] {
			return ErrInvalidRegistration
		}
		seen[column.Field] = true
		aliases[alias] = true
	}
	return nil
}

func pascal(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}

// Execute applies only explicitly registered sort columns. An active unknown field
// produces safe validation. Page count is computed before the window.
func (r *SliceRenderer[T]) Execute(ctx context.Context, items []T, c QueryContext) (RendererResult[[]T], error) {
	if ctx == nil || r == nil {
		return RendererResult[[]T]{}, ErrInvalidRegistration
	}
	if err := ctx.Err(); err != nil {
		return RendererResult[[]T]{}, err
	}
	data := slices.Clone(items)
	total := int64(len(data))
	parameters := c.Parameters()
	if err := r.sortItems(data, parameters.Sorting); err != nil {
		return RendererResult[[]T]{}, err
	}
	data, err := pageSlice(data, parameters.Paging)
	if err != nil {
		return RendererResult[[]T]{}, err
	}
	if err := ctx.Err(); err != nil {
		return RendererResult[[]T]{}, err
	}
	return RendererResult[[]T]{Data: data, TotalItems: total}, nil
}

func (r *SliceRenderer[T]) sortItems(data []T, sorting Sorting) error {
	if sorting.Field == "" || sorting.Direction == Unspecified {
		return nil
	}
	compare := r.columnComparison(sorting.Field)
	if compare == nil || !isSliceSortDirection(sorting.Direction) {
		return &SortingError{Field: "sortby"}
	}
	sort.SliceStable(data, func(i, j int) bool {
		order := compare(data[i], data[j])
		if sorting.Direction == Descending {
			return order > 0
		}
		return order < 0
	})
	return nil
}

func isSliceSortDirection(direction SortDirection) bool {
	return direction == Ascending || direction == Descending
}

func (r *SliceRenderer[T]) columnComparison(field SortField) func(T, T) int {
	for _, column := range r.columns {
		if column.Field == field || pascal(string(column.Field)) == string(field) {
			return column.Compare
		}
	}
	return nil
}

func pageSlice[T any](data []T, paging Paging) ([]T, error) {
	if !paging.IsPaged {
		return data, nil
	}
	if findings := paging.Validate(); len(findings) > 0 {
		return nil, &parameterFailure{findings}
	}
	start := min(int64(paging.Skip()), int64(len(data)))
	end := min(start+int64(paging.Size), int64(len(data)))
	return data[int(start):int(end)], nil
}

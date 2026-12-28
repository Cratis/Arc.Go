// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"context"
	"errors"
	"testing"

	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/tenancy"
	"github.com/cratis/fundamentals.go/concepts"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type releasedUUIDRow struct {
	ID   concepts.UUID `json:"id" bson:"_id"`
	Name string        `json:"name" bson:"Name"`
}

type releasedClockRow struct {
	ID   concepts.TimeOnly `json:"id" bson:"_id"`
	Name string            `json:"name" bson:"Name"`
}

func collisionRelease[T any](t *testing.T, documents []bson.Raw, reversed []T) {
	t.Helper()
	binding, err := NewCollection[T](&mongo.Client{}, CollectionOptions{Database: "Library", Name: "Rows", Ownership: ChronicleOwned})
	if err != nil {
		t.Fatal(err)
	}
	released := false
	renderer, err := NewRenderer(binding, RendererOptions[T]{RowFilter: func(context.Context, queries.QueryContext) (bson.D, error) { return bson.D{}, nil }, Release: func(context.Context, []bson.Raw) ([]T, error) {
		released = true
		return reversed, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	cursor := &recordingCursor{documents: documents}
	renderer.open = func(tenancy.ID) (snapshotCollection, error) {
		return &recordingCollection{total: 2, cursor: cursor}, nil
	}
	result, err := renderer.Execute(t.Context(), Find[T]{}, queries.QueryContext{})
	switch {
	case !released, !errors.Is(err, ErrValue), result.Data != nil, result.TotalItems != 0, cursor.closes != 1:
		t.Fatalf("ambiguous release: %v, %v, released %v, closes %d", result, err, released, cursor.closes)
	}
}

func TestReleaseRejectsDistinctBSONIDsCoercingToSameTypedIdentity(t *testing.T) {
	t.Run("integer and string", func(t *testing.T) {
		documents := []bson.Raw{
			rawDocument(t, bson.D{{Key: "_id", Value: int32(1)}, {Key: "Name", Value: bson.Binary{Subtype: 6, Data: []byte{1}}}}),
			rawDocument(t, bson.D{{Key: "_id", Value: "1"}, {Key: "Name", Value: bson.Binary{Subtype: 6, Data: []byte{2}}}}),
		}
		collisionRelease(t, documents, []author{{ID: 1, Name: "released second"}, {ID: 1, Name: "released first"}})
	})
	t.Run("UUID binary and string", func(t *testing.T) {
		id, err := concepts.ParseUUID("00112233-4455-6677-8899-aabbccddeeff")
		if err != nil {
			t.Fatal(err)
		}
		documents := []bson.Raw{
			rawDocument(t, bson.D{{Key: "_id", Value: bson.Binary{Subtype: 4, Data: []byte{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}}}, {Key: "Name", Value: bson.Binary{Subtype: 6, Data: []byte{1}}}}),
			rawDocument(t, bson.D{{Key: "_id", Value: "00112233-4455-6677-8899-aabbccddeeff"}, {Key: "Name", Value: bson.Binary{Subtype: 6, Data: []byte{2}}}}),
		}
		collisionRelease(t, documents, []releasedUUIDRow{{ID: id, Name: "released second"}, {ID: id, Name: "released first"}})
	})
}

func TestReleaseReadsATimeOnlyIdentityOnlyFromADate(t *testing.T) {
	id, err := concepts.ParseTimeOnly("23:59:59.1230000")
	if err != nil {
		t.Fatal(err)
	}
	binding, err := NewCollection[releasedClockRow](&mongo.Client{}, CollectionOptions{Database: "Library", Name: "Rows", Ownership: ChronicleOwned})
	if err != nil {
		t.Fatal(err)
	}
	released := []releasedClockRow{{ID: id, Name: "released"}}
	renderer, err := NewRenderer(binding, RendererOptions[releasedClockRow]{
		RowFilter: func(context.Context, queries.QueryContext) (bson.D, error) { return bson.D{}, nil },
		Release:   func(context.Context, []bson.Raw) ([]releasedClockRow, error) { return released, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		id   any
		want error
	}{{"date", bson.DateTime(86399123), nil}, {"text", "23:59:59.1230000", ErrValue}} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderer.materialize(t.Context(), []bson.Raw{rawDocument(t, bson.D{{Key: "_id", Value: tc.id}, {Key: "Name", Value: "x"}})})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

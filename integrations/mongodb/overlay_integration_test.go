//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb_test

import (
	"context"
	"slices"
	"testing"

	"github.com/cratis/arc.go/integrations/mongodb"
	"github.com/cratis/arc.go/integrations/mongodb/examples/snapshot"
	"github.com/cratis/arc.go/rehearsals"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestLiveRehearsalReadsProductionThroughItsOverlay lays out what Chronicle writes for the
// rehearsal Staging: its documents in Overlaid~staging beside production's Overlaid, and the
// instance it removed in branch-tombstones of its own event store database.
func TestLiveRehearsalReadsProductionThroughItsOverlay(t *testing.T) {
	f := liveProvider(t)
	insertRows(t, f.collection(t, f.a, "Overlaid"), authorRows(1, 5))
	insertRows(t, f.collection(t, f.a, mongodb.RehearsalCollectionName("Overlaid", "Staging")), []any{
		bson.D{{Key: "_id", Value: int32(2)}, {Key: "Name", Value: "renamed"}, {Key: "Active", Value: true}, {Key: "OwnerID", Value: "reader"}},
		bson.D{{Key: "_id", Value: int32(3)}, {Key: "Name", Value: "deactivated"}, {Key: "Active", Value: false}, {Key: "OwnerID", Value: "reader"}},
		bson.D{{Key: "_id", Value: int32(50)}, {Key: "Name", Value: "added"}, {Key: "Active", Value: true}, {Key: "OwnerID", Value: "reader"}},
	})
	tombstones, err := mongodb.TombstoneDatabaseName(f.base, f.a, "Staging")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Database(tombstones).Collection(mongodb.TombstonesCollection).InsertMany(t.Context(), []any{
		bson.D{{Key: "_id", Value: bson.D{{Key: "suffix", Value: "staging"}, {Key: "container", Value: "Overlaid"}, {Key: "key", Value: "4"}}}, {Key: "suffix", Value: "staging"}, {Key: "container", Value: "Overlaid"}, {Key: "key", Value: "4"}},
		bson.D{{Key: "_id", Value: bson.D{{Key: "suffix", Value: "staging"}, {Key: "container", Value: "Other"}, {Key: "key", Value: "1"}}}, {Key: "suffix", Value: "staging"}, {Key: "container", Value: "Other"}, {Key: "key", Value: "1"}},
	}); err != nil {
		t.Fatal(err)
	}
	app := registeredProvider[snapshot.Author](t, f, "Overlaid", mongodb.ApplicationOwned, mongodb.RendererOptions[snapshot.Author]{RowFilter: ownerFilter}, activeFilter(), nil, nil)

	read := func(ctx context.Context, page, size int32) ([]string, int) {
		t.Helper()
		result, err := typedSnapshotIn[snapshot.Author](t, ctx, app, f.a, paged(page, size))
		if err != nil {
			t.Fatal(err)
		}
		data, ok := result.Data()
		if !result.IsSuccess() || !ok {
			t.Fatal(result.Details())
		}
		values := []string{}
		for _, row := range data {
			values = append(values, row.Name)
		}
		return values, int(result.Details().Paging.TotalItems)
	}
	if _, total := read(t.Context(), 0, 50); total != 5 {
		t.Fatal("production", total)
	}
	staging := rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
	// Production 1..5: 2 renamed, 3 deactivated (filtered out on what the rehearsal has), 4 removed, 50 added.
	if rows, total := read(staging, 0, 50); total != 4 || !slices.Equal(sorted(rows), []string{"added", "renamed", "same", "same"}) {
		t.Fatal(rows, total)
	}
	if rows, total := read(staging, 0, 1); len(rows) != 1 || rows[0] != "added" || total != 4 {
		t.Fatal("sorting and paging apply to the overlaid collection", rows, total)
	}
	if _, total := read(rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Trial"}}), 0, 50); total != 5 {
		t.Fatal("a rehearsal without documents reads production", total)
	}
}

func sorted(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return values
}

//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/integrations/mongodb"
	"github.com/cratis/arc.go/integrations/mongodb/examples/snapshot"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/rehearsals"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestLiveRehearsalReadsProductionThroughItsOverlay lays out what Chronicle writes for the
// rehearsal Staging: its documents in Overlaid~staging beside production's Overlaid, and the
// instance it removed in branch-tombstones of its own event store database.
func TestLiveRehearsalReadsProductionThroughItsOverlay(t *testing.T) {
	f := liveProvider(t)
	populateRehearsalOverlay(t, f)
	app := registeredProvider[snapshot.Author](t, f, "Overlaid", mongodb.ApplicationOwned, mongodb.RendererOptions[snapshot.Author]{RowFilter: ownerFilter}, activeFilter(), nil, nil)

	read := readOverlayLivePage(t, f, app, false)
	if _, total := read(t.Context(), 0, 50); total != 5 {
		t.Fatal("production", total)
	}
	staging := rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
	// Production 1..5: 2 renamed, 3 deactivated (filtered out on what the rehearsal has), 4 removed, 50 added.
	if rows, total := read(staging, 0, 50); total != 4 || !slices.Equal(sorted(rows), []string{"added", "renamed", "same", "same"}) {
		t.Fatal(rows, total)
	}
	rows, total := read(staging, 0, 1)
	switch {
	case len(rows) != 1, rows[0] != "added", total != 4:
		t.Fatal("sorting and paging apply to the overlaid collection", rows, total)
	}
	if _, total := read(rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Trial"}}), 0, 50); total != 5 {
		t.Fatal("a rehearsal without documents reads production", total)
	}
}

func populateRehearsalOverlay(t *testing.T, f *providerFixture) {
	t.Helper()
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
}

func readOverlayLivePage(t *testing.T, f *providerFixture, app *arc.Application, sortNames bool) func(context.Context, int32, int32) ([]string, int) {
	t.Helper()
	return func(ctx context.Context, page, size int32) ([]string, int) {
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
		if sortNames {
			values = sorted(values)
		}
		return values, int(result.Details().Paging.TotalItems)
	}
}

// overlaidNames reads the names the Overlaid-style snapshot query returns in ctx, and the total.
func overlaidNames(t *testing.T, f *providerFixture, app *arc.Application) func(context.Context) ([]string, int) {
	t.Helper()
	read := readOverlayLivePage(t, f, app, true)
	return func(ctx context.Context) ([]string, int) {
		t.Helper()
		return read(ctx, 0, 50)
	}
}

// tombstone is a document as Chronicle records a removed instance.
func tombstone(suffix, container, key string) bson.D {
	return bson.D{{Key: "_id", Value: bson.D{{Key: "suffix", Value: suffix}, {Key: "container", Value: container}, {Key: "key", Value: key}}}, {Key: "suffix", Value: suffix}, {Key: "container", Value: container}, {Key: "key", Value: key}}
}

// handled is a sequence number as Chronicle's MongoDB sink keeps it, a Decimal128.
func handled(t *testing.T, sequenceNumber string) bson.Decimal128 {
	t.Helper()
	value, err := bson.ParseDecimal128(sequenceNumber)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func authorRow(id int32, name string, more ...bson.E) bson.D {
	return append(bson.D{{Key: "_id", Value: id}, {Key: "Name", Value: name}, {Key: "Active", Value: true}, {Key: "OwnerID", Value: "reader"}}, more...)
}

// TestLiveBranchOfProductionReadsProductionAtItsForkPoint lays out what Chronicle writes for a
// branch of production forked at 5 (observed against cratis/chronicle:19.243.0-development): the
// branch's documents in Branched~{branch}, the old version of a document production changed after
// the fork copied there, and what the branch removed in branch-tombstones~{branch} of
// production's event store database, keyed by the branch's suffix and production's collection.
func TestLiveBranchOfProductionReadsProductionAtItsForkPoint(t *testing.T) {
	f := liveProvider(t)
	branch := mongodb.BranchSuffix("simulation-1")
	populateProductionForkOverlay(t, f, branch)
	app := registeredProvider[snapshot.Author](t, f, "Branched", mongodb.ApplicationOwned, mongodb.RendererOptions[snapshot.Author]{RowFilter: ownerFilter}, activeFilter(), nil, nil)
	read := overlaidNames(t, f, app)

	if rows, total := read(t.Context()); total != 6 || !slices.Contains(rows, "changed after the fork") {
		t.Fatal("production", rows, total)
	}
	forkPoint := uint64(5)
	inBranch := mongodb.WithOverlay(t.Context(), mongodb.BranchOverlay("simulation-1", "", &forkPoint))
	if rows, total := read(inBranch); total != 5 || !slices.Equal(rows, []string{"added", "before the fork", "same", "same", "same"}) {
		t.Fatal("the branch reads production as it was at the fork point, less what it removed", rows, total)
	}
	if rows, total := read(mongodb.WithOverlay(t.Context(), mongodb.BranchOverlay("simulation-2", "", &forkPoint))); total != 4 || slices.Contains(rows, "changed after the fork") {
		t.Fatal("another branch has nothing of its own", rows, total)
	}
}

func populateProductionForkOverlay(t *testing.T, f *providerFixture, branch string) {
	t.Helper()
	insertRows(t, f.collection(t, f.a, "Branched"), []any{
		authorRow(1, "same", bson.E{Key: mongodb.LastHandledEventSequenceNumberField, Value: handled(t, "0")}),
		authorRow(2, "changed after the fork", bson.E{Key: mongodb.LastHandledEventSequenceNumberField, Value: handled(t, "9")}),
		authorRow(3, "removed in the branch", bson.E{Key: mongodb.LastHandledEventSequenceNumberField, Value: handled(t, "2")}),
		authorRow(4, "same", bson.E{Key: mongodb.LastHandledEventSequenceNumberField, Value: handled(t, "5")}),
		authorRow(5, "same"),
		authorRow(7, "created after the fork", bson.E{Key: mongodb.LastHandledEventSequenceNumberField, Value: handled(t, "10")}),
	})
	insertRows(t, f.collection(t, f.a, "Branched"+mongodb.LayerSeparator+branch), []any{
		authorRow(2, "before the fork", bson.E{Key: mongodb.LastHandledEventSequenceNumberField, Value: handled(t, "1")}),
		authorRow(50, "added", bson.E{Key: mongodb.LastHandledEventSequenceNumberField, Value: handled(t, "6")}),
	})
	namespace := mongodb.DefaultNamespace
	if !f.a.IsDefault() {
		namespace = f.a.String()
	}
	if _, err := f.client.Database(f.base+"+es+"+namespace).Collection(mongodb.TombstonesCollection+mongodb.LayerSeparator+branch).InsertMany(t.Context(), []any{
		tombstone(branch, "Branched", "3"),
		// Chronicle also records removals under the branch's own collection; they never hide production's.
		tombstone(branch, "Branched"+mongodb.LayerSeparator+branch, "1"),
	}); err != nil {
		t.Fatal(err)
	}
}

// TestLiveBranchOfARehearsalReadsTheRehearsalLive lays out what Chronicle writes for a branch of
// the rehearsal Staging: the branch's documents in Rehearsed~staging~{branch} and what it removed
// in branch-tombstones~{branch} of the rehearsal's event store database, keyed by
// staging~{branch}, beside the rehearsal's own documents and tombstones.
func TestLiveBranchOfARehearsalReadsTheRehearsalLive(t *testing.T) {
	f := liveProvider(t)
	branch := mongodb.BranchSuffix("trial-1")
	changedLater := bson.E{Key: mongodb.LastHandledEventSequenceNumberField, Value: handled(t, "9")}
	insertRows(t, f.collection(t, f.a, "Rehearsed"), []any{
		authorRow(1, "same", changedLater), authorRow(2, "same", changedLater), authorRow(3, "same", changedLater), authorRow(4, "same", changedLater),
	})
	insertRows(t, f.collection(t, f.a, mongodb.RehearsalCollectionName("Rehearsed", "Staging")), []any{
		authorRow(2, "rehearsed"), authorRow(60, "added in the rehearsal"),
	})
	insertRows(t, f.collection(t, f.a, "Rehearsed~staging~"+branch), []any{
		authorRow(1, "branched"), authorRow(70, "added in the branch"),
	})
	tombstones, err := mongodb.TombstoneDatabaseName(f.base, f.a, "Staging")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Database(tombstones).Collection(mongodb.TombstonesCollection).InsertMany(t.Context(), []any{tombstone("staging", "Rehearsed", "4")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Database(tombstones).Collection(mongodb.TombstonesCollection+mongodb.LayerSeparator+branch).InsertMany(t.Context(), []any{
		tombstone("staging~"+branch, "Rehearsed", "3"), tombstone("staging~"+branch, "Rehearsed", "60"),
	}); err != nil {
		t.Fatal(err)
	}
	app := registeredProvider[snapshot.Author](t, f, "Rehearsed", mongodb.ApplicationOwned, mongodb.RendererOptions[snapshot.Author]{RowFilter: ownerFilter}, activeFilter(), nil, nil)
	read := overlaidNames(t, f, app)

	staging := rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
	if rows, total := read(staging); total != 4 || !slices.Equal(rows, []string{"added in the rehearsal", "rehearsed", "same", "same"}) {
		t.Fatal("the rehearsal", rows, total)
	}
	// A branch of a rehearsal has no fork point: production is read as it is now.
	forkPoint := uint64(0)
	inBranch := mongodb.WithOverlay(staging, mongodb.BranchOverlay("trial-1", "Staging", &forkPoint))
	if rows, total := read(inBranch); total != 3 || !slices.Equal(rows, []string{"added in the branch", "branched", "rehearsed"}) {
		t.Fatal("the branch reads the rehearsal live, less what either removed", rows, total)
	}
}

// TestLiveObservationThroughAnOverlayFollowsItsTombstones records a removal only as a tombstone,
// as Chronicle does for an instance the overlay never had, and expects the open observation to
// read the overlay again at once.
func TestLiveObservationThroughAnOverlayFollowsItsTombstones(t *testing.T) {
	f := liveProvider(t)
	const name = "ObservedOverlay"
	insertRows(t, f.collection(t, f.a, name), authorRows(1, 3))
	w := liveWatcher(t, f, mongodb.WatcherOptions{})
	p := liveObservationPipeline[providerTask](t, f, w, name, mongodb.ApplicationOwned, newLiveAuthority(), nil, nil)
	tombstones, err := mongodb.TombstoneDatabaseName(f.base, f.a, "Staging")
	if err != nil {
		t.Fatal(err)
	}
	branch := mongodb.BranchSuffix("trial-1")
	staging := rehearsals.WithContext(liveContext(t, f.a, "reader"), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
	for _, c := range []struct {
		name       string
		ctx        context.Context
		collection string
		suffix     string
		key        string
	}{
		{"rehearsal", staging, mongodb.TombstonesCollection, "staging", "1"},
		{"branch of a rehearsal", mongodb.WithOverlay(staging, mongodb.BranchOverlay("trial-1", "Staging", nil)), mongodb.TombstonesCollection + mongodb.LayerSeparator + branch, "staging~" + branch, "2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			params := paged(0, 10)
			d := runLiveObservation[providerTask](t, c.ctx, p, params, queries.Full)
			before := compareLiveUnary[providerTask](t, c.ctx, p, params, liveReceive(t, d.results))
			if _, err := f.client.Database(tombstones).Collection(c.collection).InsertOne(t.Context(), tombstone(c.suffix, name, c.key)); err != nil {
				t.Fatal(err)
			}
			d.acknowledge(t, nil)
			after := compareLiveUnary[providerTask](t, c.ctx, p, params, liveReceive(t, d.results))
			if len(after) != len(before)-1 || slices.ContainsFunc(after, func(row providerTask) bool { return fmt.Sprint(row.ID) == c.key }) {
				t.Fatal("the removal reaches the observation", before, after)
			}
		})
	}
}

func sorted(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return values
}

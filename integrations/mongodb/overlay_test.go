// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/cratis/arc.go/concepts"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestRehearsalNamesFollowChronicle(t *testing.T) {
	if got := RehearsalCollectionName("Authors", "Staging"); got != "Authors~staging" {
		t.Fatal(got)
	}
	acme, err := tenancy.ParseID("acme")
	if err != nil {
		t.Fatal(err)
	}
	for tenant, want := range map[tenancy.ID]string{{}: "Library+es+Default~staging", acme: "Library+es+acme~staging"} {
		if got, err := TombstoneDatabaseName("Library", tenant, "Staging"); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if _, err := TombstoneDatabaseName("Library", acme, ""); !errors.Is(err, ErrConfiguration) {
		t.Fatal("production has no tombstones", err)
	}
	// Chronicle's own vectors.
	if BranchSuffix("a") != "zklycewkdo" || BranchSuffix("simulation-1") != "hrjj3msa7y" {
		t.Fatal(BranchSuffix("a"), BranchSuffix("simulation-1"))
	}
	for layer, want := range map[overlayLayer][2]string{
		{rehearsal: "staging"}:                       {"Library+es+acme~staging", "branch-tombstones"},
		{branch: "zklycewkdo"}:                       {"Library+es+acme", "branch-tombstones~zklycewkdo"},
		{rehearsal: "staging", branch: "zklycewkdo"}: {"Library+es+acme~staging", "branch-tombstones~zklycewkdo"},
	} {
		if database, collection, err := tombstoneLocation("Library", acme, layer); err != nil || database != want[0] || collection != want[1] {
			t.Fatal("Chronicle keeps a layer's tombstones with its event store data", layer, database, collection, err)
		}
	}
}

func TestOverlaysReadABranchOverItsOrigin(t *testing.T) {
	forkPoint := uint64(7)
	for _, c := range []struct {
		name     string
		overlay  ReadModelOverlay
		suffixes []string
		forked   bool
	}{
		{"production", ReadModelOverlay{}, []string{}, false},
		{"rehearsal", RehearsalOverlay("Staging"), []string{"staging"}, false},
		{"branch of production", BranchOverlay("a", "", &forkPoint), []string{"zklycewkdo"}, true},
		{"branch of production without a fork point", BranchOverlay("a", "", nil), []string{"zklycewkdo"}, false},
		{"branch of a rehearsal", BranchOverlay("a", "Staging", &forkPoint), []string{"staging~zklycewkdo", "staging"}, false},
	} {
		point, forked := c.overlay.ForkPoint()
		if !slices.Equal(c.overlay.Suffixes(), c.suffixes) || forked != c.forked || forked && point != forkPoint || c.overlay.IsProduction() != (len(c.suffixes) == 0) {
			t.Fatal(c.name, c.overlay.Suffixes(), point, forked)
		}
	}

	staging := rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
	if got := OverlayFrom(staging).Suffixes(); !slices.Equal(got, []string{"staging"}) {
		t.Fatal("work in a rehearsal reads through it", got)
	}
	if got := OverlayFrom(WithOverlay(staging, BranchOverlay("a", "Staging", nil))).Suffixes(); !slices.Equal(got, []string{"staging~zklycewkdo", "staging"}) {
		t.Fatal("an entered overlay takes precedence", got)
	}
	if !OverlayFrom(t.Context()).IsProduction() {
		t.Fatal("production reads production")
	}

	// A branch of a rehearsal: production less what either layer removed, the rehearsal less what
	// the branch removed, then the branch.
	stages := overlayStages("Authors", BranchOverlay("a", "Staging", nil), []bson.A{{"branch"}, {"rehearsal"}})
	if len(stages) != 8 || fmt.Sprint(stages[0]) != `{"$match":{"_id":{"$nin":["branch","rehearsal"]}}}` ||
		fmt.Sprint(stages[1]) != `{"$set":{"__cratisOverlayLayer":{"$numberInt":"2"}}}` ||
		fmt.Sprint(stages[2]) != `{"$unionWith":{"coll":"Authors~staging~zklycewkdo","pipeline":[{"$set":{"__cratisOverlayLayer":{"$numberInt":"0"}}}]}}` ||
		fmt.Sprint(stages[3]) != `{"$unionWith":{"coll":"Authors~staging","pipeline":[{"$match":{"_id":{"$nin":["branch"]}}},{"$set":{"__cratisOverlayLayer":{"$numberInt":"1"}}}]}}` {
		t.Fatal(stages)
	}
	// A branch of production reads production's documents last changed at or before the fork point.
	stages = overlayStages("Authors", BranchOverlay("a", "", &forkPoint), []bson.A{{}})
	if fmt.Sprint(stages[0]) != `{"$match":{"$or":[{"__lastHandledEventSequenceNumber":{"$exists":false}},{"__lastHandledEventSequenceNumber":{"$lte":{"$numberLong":"7"}}}]}}` ||
		fmt.Sprint(stages[2]) != `{"$unionWith":{"coll":"Authors~zklycewkdo","pipeline":[{"$set":{"__cratisOverlayLayer":{"$numberInt":"0"}}}]}}` {
		t.Fatal(stages)
	}
}

type keyed struct {
	ID   concepts.UUID `json:"id" bson:"_id"`
	Name string        `json:"name" bson:"Name"`
}

func TestRemovedKeysMatchTheIdentifiersDocumentsStore(t *testing.T) {
	numbered, err := NewCollection[author](&mongo.Client{}, CollectionOptions{Database: "Library", Name: "Authors", Ownership: ApplicationOwned, SortFields: []queries.SortField{"id"}})
	if err != nil {
		t.Fatal(err)
	}
	ids := numbered.removedIDs([]string{"4", "four", "4"})
	if len(ids) != 3 || ids[0].(bson.RawValue).StringValue() != "4" || ids[1].(bson.RawValue).Int32() != 4 || ids[2].(bson.RawValue).StringValue() != "four" {
		t.Fatal("a key is kept as text and as the identifier it parses into", ids)
	}
	guids, err := NewCollection[keyed](&mongo.Client{}, CollectionOptions{Database: "Library", Name: "Keyed", Ownership: ApplicationOwned, SortFields: []queries.SortField{"id"}})
	if err != nil {
		t.Fatal(err)
	}
	const key = "00112233-4455-6677-8899-aabbccddeeff"
	ids = guids.removedIDs([]string{key})
	if len(ids) != 2 || ids[1].(bson.RawValue).Type != bson.TypeBinary {
		t.Fatal("a UUID key matches the binary identifier the codecs store", ids)
	}
	stages := overlayStages("Authors", RehearsalOverlay("Staging"), []bson.A{ids})
	if len(stages) != 7 || stages[0][0].Key != "$match" || stages[2][0].Key != "$unionWith" {
		t.Fatal(stages)
	}
	if stages = overlayStages("Authors", RehearsalOverlay("Staging"), []bson.A{{}}); stages[0][0].Key != "$set" {
		t.Fatal("nothing removed needs no match", stages)
	}
}

func TestAnObservationInARehearsalFollowsItsOwnDocuments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cursor, tombstones := newWatchTestCursor(), newWatchTestCursor()
		w, authors := testWatcher(t, WatcherOptions{}, cursor)
		w.open = func(_ context.Context, database string) (snapshotCursor, error) {
			if database == "Library" {
				return cursor, nil
			}
			return tombstones, nil
		}
		source := testObserve(t, w, authors)
		staging, err := source.Open(rehearsals.WithContext(context.Background(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}}))
		if err != nil {
			t.Fatal(err)
		}
		production := testWatchOpen(t, source)
		testWatchNext(t, staging)
		testWatchNext(t, production)
		cursor.events <- changeEvent(t, "update", "Library", "Authors~staging")
		cursor.events <- changeEvent(t, "update", "Library", "Authors~trial")
		synctest.Wait()
		w.mu.Lock()
		if len(staging.(*findStream[author]).sub.markers) != 1 || len(production.(*findStream[author]).sub.markers) != 0 {
			w.mu.Unlock()
			t.Fatal("only the rehearsal's own documents change what it reads")
		}
		w.mu.Unlock()
		testWatchClose(t, staging)
		testWatchClose(t, production)
		testWatchClose(t, w)
	})
}

func TestAnOverlayObservationFoldsChangesWhileOpeningIntoItsInitialUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const buffer = 2
		cursor, tombstones := newWatchTestCursor(), newWatchTestCursor()
		w, authors := testWatcher(t, WatcherOptions{Buffer: buffer}, cursor)
		defer testWatchClose(t, w)
		entered, release := make(chan struct{}), make(chan struct{})
		w.open = func(_ context.Context, database string) (snapshotCursor, error) {
			if database == "Library" {
				return cursor, nil
			}
			close(entered)
			<-release
			return tombstones, nil
		}
		source := testObserve(t, w, authors)
		production := testWatchOpen(t, source)
		defer testWatchClose(t, production)
		testWatchNext(t, production)

		staging := rehearsals.WithContext(context.Background(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
		type openedStream struct {
			stream observable.Stream[Find[author]]
			err    error
		}
		opened := make(chan openedStream, 1)
		go func() { stream, err := source.Open(staging); opened <- openedStream{stream, err} }()
		<-entered
		for range buffer + 1 {
			cursor.events <- changeEvent(t, "update", "Library", "Authors~staging")
		}
		synctest.Wait()
		if len(opened) != 0 {
			t.Error("Open returned before the tombstone reader was established")
		}
		w.mu.Lock()
		var startupFailure error
		for sub := range w.subscribers {
			if sub.failure != nil {
				startupFailure = sub.failure
				break
			}
		}
		w.mu.Unlock()
		if startupFailure != nil {
			t.Errorf("startup changes failed a subscriber: %v", startupFailure)
		}

		close(release)
		result := <-opened
		if result.stream != nil {
			defer testWatchClose(t, result.stream)
		}
		if result.err != nil {
			t.Fatalf("Open failed after startup changes: %v", result.err)
		}
		w.mu.Lock()
		markers := len(result.stream.(*findStream[author]).sub.markers)
		w.mu.Unlock()
		if markers != 1 {
			t.Fatalf("wanted one initial marker after startup changes, got %d", markers)
		}
		testWatchNext(t, result.stream)

		for range buffer + 1 {
			cursor.events <- changeEvent(t, "update", "Library", "Authors~staging")
		}
		synctest.Wait()
		if _, err := result.stream.Next(context.Background()); !errors.Is(err, observable.ErrOverflow) {
			t.Fatalf("live changes did not overflow the staging subscriber: %v", err)
		}
		w.mu.Lock()
		productionFailure := production.(*findStream[author]).sub.failure
		w.mu.Unlock()
		if productionFailure != nil {
			t.Fatalf("staging overflow affected the production subscriber: %v", productionFailure)
		}
	})
}

func TestAnObservationThroughAnOverlayFollowsItsTombstones(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		readModels, rehearsalTombstones, productionTombstones := newWatchTestCursor(), newWatchTestCursor(), newWatchTestCursor()
		w, authors := testWatcher(t, WatcherOptions{}, readModels)
		var mu sync.Mutex
		var opened []string
		w.open = func(_ context.Context, database string) (snapshotCursor, error) {
			mu.Lock()
			defer mu.Unlock()
			opened = append(opened, database)
			return map[string]*watchTestCursor{"Library": readModels, "Library+es+Default~staging": rehearsalTombstones, "Library+es+Default": productionTombstones}[database], nil
		}
		source := testObserve(t, w, authors)
		staging := rehearsals.WithContext(context.Background(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
		inBranch, err := source.Open(WithOverlay(staging, BranchOverlay("a", "Staging", nil)))
		if err != nil {
			t.Fatal(err)
		}
		inRehearsal, err := source.Open(staging)
		if err != nil {
			t.Fatal(err)
		}
		testWatchNext(t, inBranch)
		testWatchNext(t, inRehearsal)
		mu.Lock()
		seen := slices.Sorted(slices.Values(opened))
		mu.Unlock()
		if !slices.Equal(seen, []string{"Library", "Library+es+Default~staging"}) {
			t.Fatal("one shared reader per database", seen)
		}
		markers := func() (int, int) {
			synctest.Wait()
			w.mu.Lock()
			defer w.mu.Unlock()
			return len(inBranch.(*findStream[author]).sub.markers), len(inRehearsal.(*findStream[author]).sub.markers)
		}
		rehearsalTombstones.events <- changeEvent(t, "insert", "Library+es+Default~staging", "branch-tombstones~zklycewkdo")
		if branch, rehearsal := markers(); branch != 1 || rehearsal != 0 {
			t.Fatal("a removal recorded only as the branch's tombstone reaches its observation", branch, rehearsal)
		}
		rehearsalTombstones.events <- changeEvent(t, "insert", "Library+es+Default~staging", "branch-tombstones")
		if branch, rehearsal := markers(); branch != 2 || rehearsal != 1 {
			t.Fatal("the rehearsal's tombstones reach both", branch, rehearsal)
		}
		readModels.events <- changeEvent(t, "update", "Library", "Authors~staging~zklycewkdo")
		rehearsalTombstones.events <- changeEvent(t, "insert", "Library+es+Default~staging", "event-log")
		if branch, rehearsal := markers(); branch != 3 || rehearsal != 1 {
			t.Fatal("only the branch's documents and tombstones", branch, rehearsal)
		}
		rehearsalTombstones.events <- changeEvent(t, "dropDatabase", "Library+es+Default~staging", "")
		synctest.Wait()
		if _, err := inBranch.Next(context.Background()); !errors.Is(err, ErrResnapshotRequired) {
			t.Fatal("losing the tombstones' reader requires a new snapshot", err)
		}
		testWatchClose(t, inBranch)
		testWatchClose(t, inRehearsal)
		testWatchClose(t, w)
		if len(w.databases) != 2 || len(w.subscribers) != 0 {
			t.Fatal("closing releases every reader's subscribers", w.databases, w.subscribers)
		}
	})
}

func TestAnOverlaysReadersCountAgainstTheDatabaseLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, authors := testWatcher(t, WatcherOptions{MaxDatabases: 1}, newWatchTestCursor())
		source := testObserve(t, w, authors)
		staging := rehearsals.WithContext(context.Background(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
		if _, err := source.Open(staging); !errors.Is(err, ErrLimit) {
			t.Fatal(err)
		}
		if len(w.databases) != 0 || len(w.subscribers) != 0 {
			t.Fatal("a refused observation leaves no reader behind", w.databases)
		}
		production := testWatchOpen(t, source)
		testWatchNext(t, production)
		testWatchClose(t, production)
		testWatchClose(t, w)
	})
}

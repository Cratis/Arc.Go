// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/cratis/arc.go/concepts"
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
	stages := overlayStages("Authors~staging", ids)
	if len(stages) != 7 || stages[0][0].Key != "$match" || stages[2][0].Key != "$unionWith" {
		t.Fatal(stages)
	}
	if stages = overlayStages("Authors~staging", bson.A{}); stages[0][0].Key != "$set" {
		t.Fatal("nothing removed needs no match", stages)
	}
}

func TestAnObservationInARehearsalFollowsItsOwnDocuments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cursor := newWatchTestCursor()
		w, authors := testWatcher(t, WatcherOptions{}, cursor)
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

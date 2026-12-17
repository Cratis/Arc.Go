// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package app writes to collections.
package app

import (
	"models"

	"github.com/cratis/chronicle.go"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Invoice is registered in this package.
type Invoice struct{ ID string } // want Invoice:"chronicleReadModel"

// Reducer reduces invoices.
type Reducer struct{}

// Configured is named by the -models flag.
type Configured struct{ ID string }

func register(registry *chronicle.Registry) {
	model, _ := chronicle.RegisterReadModel[Invoice](registry)
	_ = chronicle.RegisterReducer[Reducer](registry, model, nil)
}

func writes(collection *mongo.Collection, database *mongo.Database) {
	_, _ = collection.InsertOne(nil, models.Order{})                    // want `ARCCHR0041: InsertOne writes to read model Order`
	_, _ = collection.InsertOne(nil, &models.Order{})                   // want `ARCCHR0041: InsertOne writes to read model Order`
	_, _ = collection.InsertMany(nil, nil)                              // typed by its argument only
	_, _ = collection.ReplaceOne(nil, nil, Invoice{})                   // want `ARCCHR0041: ReplaceOne writes to read model Invoice`
	_, _ = collection.InsertOne(nil, Configured{})                      // want `ARCCHR0041: InsertOne writes to read model Configured`
	_, _ = database.Collection("people").DeleteMany(nil, nil)           // want `ARCCHR0041: DeleteMany writes to read model people`
	_, _ = database.Collection("people").InsertOne(nil, models.Plain{}) // want `ARCCHR0041: InsertOne writes to read model people`
}

func allowed(collection *mongo.Collection, database *mongo.Database) {
	_, _ = collection.InsertOne(nil, models.Plain{})
	_, _ = collection.DeleteMany(nil, nil)
	_, _ = collection.Find(nil, models.Order{})
	_, _ = database.Collection("other").DeleteMany(nil, nil)
}

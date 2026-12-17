// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package mongo is the part of the driver the analyzer recognizes.
package mongo

// Database is a database.
type Database struct{}

// Collection returns a collection.
func (d *Database) Collection(name string) *Collection { return &Collection{} }

// Collection is a driver collection.
type Collection struct{}

// InsertOne inserts a document.
func (c *Collection) InsertOne(ctx any, document any) (int, error) { return 0, nil }

// InsertMany inserts documents.
func (c *Collection) InsertMany(ctx any, documents []any) (int, error) { return 0, nil }

// ReplaceOne replaces a document.
func (c *Collection) ReplaceOne(ctx any, filter any, replacement any) (int, error) { return 0, nil }

// DeleteMany deletes documents.
func (c *Collection) DeleteMany(ctx any, filter any) (int, error) { return 0, nil }

// Find reads documents.
func (c *Collection) Find(ctx any, filter any) (int, error) { return 0, nil }

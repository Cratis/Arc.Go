// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package models declares and registers read models.
package models

import "github.com/cratis/chronicle.go"

// Order is a read model that its package registers.
type Order struct{ ID string } // want Order:"chronicleReadModel"

// Plain is not a read model.
type Plain struct{ ID string }

// Register registers the read models.
func Register(registry *chronicle.Registry) {
	_, _ = chronicle.RegisterReadModel[Order](registry)
}

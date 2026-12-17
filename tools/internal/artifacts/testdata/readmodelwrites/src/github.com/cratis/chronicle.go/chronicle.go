// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package chronicle is the registration surface the analyzer recognizes.
package chronicle

// Registry holds registrations.
type Registry struct{}

// Model is a registered read model.
type Model[T any] struct{}

// RegisterReadModel registers a read model.
func RegisterReadModel[T any](registry *Registry) (Model[T], error) { return Model[T]{}, nil }

// RegisterReducer registers a reducer of a read model.
func RegisterReducer[R, M any](registry *Registry, model Model[M], factory any) error { return nil }

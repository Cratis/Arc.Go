// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/cratis/arc.go/execution"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

var (
	// ErrDuplicate identifies multiple graph validators for one exact type.
	ErrDuplicate = errors.New("duplicate graph validator")
	// ErrFrozen identifies changes after a successful registry Build.
	ErrFrozen = errors.New("validation registry frozen")
	// ErrInvalidRegistration identifies invalid validator model/factory metadata.
	ErrInvalidRegistration = errors.New("invalid validation registration")
	// ErrGraphDepth identifies a graph exceeding the framework traversal budget.
	ErrGraphDepth = errors.New("validation graph depth exceeded")
)

// ModelValidator is the optional model-bound Validate convention. Go method sets
// apply exactly: value input never synthesizes a pointer receiver.
type ModelValidator interface {
	Validate(context.Context) ([]Result, error)
}

// Factory creates a borrowed validator during validation, never during Build.
// The non-closing scope expires on return from this node's validation callback.
type Factory[T any] func(context.Context, *execution.Scope) (T, error)

// Registry is a single-owner builder. Zero is usable. One validator (ordinary or
// concept) is allowed per exact type. Build freezes only after successful checks.
type Registry struct {
	entries map[reflect.Type]graphRegistration
	order   []reflect.Type
	frozen  bool
}

type graphRegistration struct {
	keys    []di.Key
	concept bool
	invoke  func(context.Context, *execution.Scope, any) ([]Result, error)
}

// Register borrows a shared, concurrently callable validator for exact T.
func Register[T any](r *Registry, validator Validator[T]) error {
	return register(r, validator, Factory[Validator[T]](nil), false, nil)
}

// RegisterConcept registers T as an opaque concept leaf. Findings attach to the
// owning member, not to a concept's private representation.
func RegisterConcept[T any](r *Registry, validator Validator[T]) error {
	return register(r, validator, Factory[Validator[T]](nil), true, nil)
}

// RegisterScoped registers a lazy validator factory. Optional exact dependency
// keys are copied and checked by pipeline Build without activating the factory.
// Omit keys for manually wired factories; invalid keys fail registration.
func RegisterScoped[T any](r *Registry, factory Factory[Validator[T]], keys ...di.Key) error {
	if factory == nil {
		return ErrInvalidRegistration
	}
	return register(r, nil, factory, false, keys)
}

// RegisterScopedConcept registers a lazy concept validator factory with the
// same optional dependency manifest contract as RegisterScoped.
func RegisterScopedConcept[T any](r *Registry, factory Factory[Validator[T]], keys ...di.Key) error {
	if factory == nil {
		return ErrInvalidRegistration
	}
	return register(r, nil, factory, true, keys)
}

func register[T any](r *Registry, validator Validator[T], factory Factory[Validator[T]], concept bool, keys []di.Key) error {
	if r == nil {
		return ErrInvalidRegistration
	}
	if factory == nil && isNil(validator) {
		return ErrInvalidRegistration
	}
	if r.frozen {
		return ErrFrozen
	}
	t, err := validatorModelType[T](keys)
	if err != nil {
		return err
	}
	if _, exists := r.entries[t]; exists {
		return fmt.Errorf("%w: %s", ErrDuplicate, t)
	}
	if r.entries == nil {
		r.entries = make(map[reflect.Type]graphRegistration)
	}
	r.entries[t] = graphRegistration{
		keys:    append([]di.Key(nil), keys...),
		concept: concept,
		invoke:  validatorInvoker(validator, factory),
	}
	r.order = append(r.order, t)
	return nil
}

func validatorModelType[T any](keys []di.Key) (reflect.Type, error) {
	for _, key := range keys {
		if key.Type() == nil {
			return nil, ErrInvalidRegistration
		}
	}
	t := reflect.TypeFor[T]()
	switch t.Kind() {
	case reflect.Interface, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return nil, fmt.Errorf("%w: unsupported model %s", ErrInvalidRegistration, t)
	}
	return t, nil
}

func validatorInvoker[T any](validator Validator[T], factory Factory[Validator[T]]) func(context.Context, *execution.Scope, any) ([]Result, error) {
	return func(ctx context.Context, scope *execution.Scope, value any) (results []Result, err error) {
		if factory == nil {
			return Invoke(ctx, validator, value.(T))
		}
		err = scope.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
			instance, factoryErr := factory(ctx, view)
			if check := view.CheckContext(ctx); check != nil {
				return errors.Join(factoryErr, check)
			}
			if factoryErr != nil {
				return factoryErr
			}
			if isNil(instance) {
				return ErrInvalidValidator
			}
			results, factoryErr = Invoke(ctx, instance, value.(T))
			return factoryErr
		})
		return results, err
	}
}

// Build validates statically visible tag shapes without constructing validators
// or invoking rules. Interface-held runtime shapes are checked during Validate.
func (r *Registry) Build() (*Graph, error) {
	if r == nil {
		return nil, ErrInvalidRegistration
	}
	if r.frozen {
		return nil, ErrFrozen
	}
	graph := &Graph{entries: make(map[reflect.Type]graphRegistration), order: append([]reflect.Type(nil), r.order...)}
	for _, t := range r.order {
		graph.entries[t] = r.entries[t]
	}
	for _, t := range r.order {
		if err := graph.CheckType(t); err != nil {
			return nil, err
		}
	}
	r.frozen = true
	return graph, nil
}

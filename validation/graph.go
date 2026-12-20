// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/internal/localization"
	"github.com/cratis/arc.go/internal/modelshape"
	fconcepts "github.com/cratis/fundamentals.go/concepts"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

// Graph holds immutable registrations and is concurrent-safe when its validators
// are. Zero (and nil) enables model methods and tags without registered rules.
// Maps are opaque: register an explicit validator to inspect their entries.
type Graph struct {
	entries map[reflect.Type]graphRegistration
	order   []reflect.Type
}

// CheckDependencies validates every registered scoped validator's declared keys
// against a borrowed catalog, without resolving dependencies or running rules.
// All registrations are checked because runtime interfaces may expose any model.
// Nil/zero graphs and graphs without keys need no catalog. A missing or typed-nil
// catalog fails when keys exist. Hidden closure dependencies cannot be checked.
func (g *Graph) CheckDependencies(catalog di.Catalog) error {
	if g == nil {
		return nil
	}
	for _, typ := range g.order {
		for _, key := range g.entries[typ].keys {
			if isNil(catalog) || !catalog.Contains(key) {
				return fmt.Errorf("%w: %s requires %s", ErrInvalidRegistration, typ, key)
			}
		}
	}
	return nil
}

type visit struct {
	typ     reflect.Type
	pointer uintptr
}
type walker struct {
	graph   *Graph
	ctx     context.Context
	scope   *execution.Scope
	visited map[visit]bool
	results []Result
	errors  []error
}

// Validate runs each nonnull node's exact registry validator, then its model
// method, before descending readable fields/collection elements. Pointer identity
// stops cycles/shared instances; equal distinct instances still run. Collections
// keep the owning path without indices. Concept registrations are opaque leaves.
// Root required tags run separately after the graph. Results/error semantics
// match Invoke: Failure findings remain on the returned error, not duplicated in
// results. Factory failures are infrastructure errors, never validator failures.
// Scope is optional for direct validators; scoped factories require a valid scope.
func (g *Graph) Validate(ctx context.Context, scope *execution.Scope, model any) (results []Result, err error) {
	if ctx == nil {
		return nil, ErrInvalidValidator
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g == nil {
		g = &Graph{}
	}
	run := func(ctx context.Context, view *execution.Scope) error {
		w := walker{graph: g, ctx: ctx, scope: view, visited: make(map[visit]bool)}
		if walkErr := w.walk(reflect.ValueOf(model), "", false, 0); walkErr != nil {
			return errors.Join(append(w.errors, walkErr)...)
		}
		tags, tagErr := validateTags(model, localization.DescriptorsEnabled(ctx))
		results = append(w.results, tags...)
		return errors.Join(append(w.errors, tagErr)...)
	}
	if scope != nil {
		err = scope.Use(ctx, run)
	} else {
		err = run(ctx, nil)
	}
	if graphContextError(err) {
		return nil, err
	}
	return results, err
}

func (w *walker) walk(v reflect.Value, path string, skipConcept bool, depth int) error {
	if err := w.check(); err != nil {
		return err
	}
	switch v.Kind() {
	case reflect.Invalid:
		return nil
	case reflect.Interface:
		return w.walkInterface(v, path, skipConcept, depth)
	}
	if isNil(v.Interface()) || w.seenPointer(v) {
		return nil
	}
	if depth >= modelshape.MaxDepth {
		return ErrGraphDepth
	}
	return w.walkNode(v, path, skipConcept, depth)
}

func (w *walker) walkInterface(v reflect.Value, path string, skipConcept bool, depth int) error {
	if v.IsNil() {
		return nil
	}
	return w.walk(v.Elem(), path, skipConcept, depth)
}

func (w *walker) seenPointer(v reflect.Value) bool {
	if v.Kind() != reflect.Pointer {
		return false
	}
	key := visit{v.Type(), v.Pointer()}
	if w.visited[key] {
		return true
	}
	w.visited[key] = true
	return false
}

func (w *walker) walkNode(v reflect.Value, path string, skipConcept bool, depth int) error {
	concept, err := w.graph.isConcept(v.Type())
	if err != nil {
		return err
	}
	if !concept || !skipConcept {
		if err := w.validateRegistered(v, path, concept); err != nil {
			return err
		}
	}
	if err := w.validateModel(v, path, concept); err != nil {
		return err
	}
	if concept {
		return nil
	}
	return w.walkChildren(v, path, depth+1)
}

func (w *walker) validateRegistered(v reflect.Value, path string, concept bool) error {
	registration, registered := w.graph.entries[v.Type()]
	if !registered {
		return nil
	}
	results, err := registration.invoke(w.ctx, w.scope, v.Interface())
	return w.collect(results, err, path, concept)
}

func (w *walker) validateModel(v reflect.Value, path string, concept bool) error {
	model, ok := v.Interface().(ModelValidator)
	if !ok {
		return nil
	}
	results, err := Invoke(w.ctx, ValidatorFunc[ModelValidator](func(ctx context.Context, m ModelValidator) ([]Result, error) { return m.Validate(ctx) }), model)
	return w.collect(results, err, path, concept)
}

func (w *walker) walkChildren(v reflect.Value, path string, depth int) error {
	// Dereference the representation without re-running value methods/validators:
	// pointer and value registrations are distinct runtime nodes, not fallbacks.
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
		if v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
			return w.walk(v, path, false, depth)
		}
	}
	switch v.Kind() {
	case reflect.Struct:
		return w.walkStruct(v, path, depth)
	case reflect.Array, reflect.Slice:
		return w.walkElements(v, path, depth)
	default:
		return nil
	}
}

func (w *walker) walkStruct(v reflect.Value, path string, depth int) error {
	return forEachGraphField(v.Type(), func(field modelshape.Field) error {
		return w.walkField(v, field, path, depth)
	})
}

func (w *walker) walkField(v reflect.Value, field modelshape.Field, path string, depth int) error {
	tags, err := ParseTags(field.Tag.Get("validate"))
	if err != nil {
		return err
	}
	child := modelshape.Value(v, field.Index)
	if child.IsValid() && !child.CanInterface() {
		return nil
	}
	return w.walk(child, member(path, field.Name), tags.SkipConcept, depth)
}

func (w *walker) walkElements(v reflect.Value, path string, depth int) error {
	for i := 0; i < v.Len(); i++ {
		if err := w.walk(v.Index(i), path, false, depth); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) check() error {
	if w.scope != nil {
		return w.scope.CheckContext(w.ctx)
	}
	return w.ctx.Err()
}

// CheckType validates statically visible graph/tag shapes without invoking
// validators. Pipeline Build can use it for input types without registry rules.
// Interface-held runtime types remain subject to validation-time checks.
func (g *Graph) CheckType(t reflect.Type) error {
	if t == nil {
		return ErrInvalidRegistration
	}
	if g == nil {
		g = &Graph{}
	}
	return g.checkShape(t, make(map[reflect.Type]bool), 0)
}

func (g *Graph) isConcept(t reflect.Type) (bool, error) {
	if entry, ok := g.entries[t]; ok && entry.concept {
		return true, nil
	}
	_, recognized, err := fconcepts.Underlying(t)
	return recognized, err
}

func (g *Graph) checkShape(t reflect.Type, visited map[reflect.Type]bool, depth int) error {
	if visited[t] {
		return nil
	}
	if depth >= modelshape.MaxDepth {
		return ErrGraphDepth
	}
	visited[t] = true
	if concept, err := g.isConcept(t); err != nil || concept {
		return err
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Array, reflect.Slice:
		return g.checkShape(t.Elem(), visited, depth+1)
	case reflect.Struct:
		return g.checkStructShape(t, visited, depth+1)
	default:
		return nil
	}
}

func (g *Graph) checkStructShape(t reflect.Type, visited map[reflect.Type]bool, depth int) error {
	return forEachGraphField(t, func(field modelshape.Field) error {
		if _, err := ParseTags(field.Tag.Get("validate")); err != nil {
			return err
		}
		return g.checkShape(field.Type, visited, depth)
	})
}

func forEachGraphField(t reflect.Type, walkField func(modelshape.Field) error) error {
	fields, err := modelshape.Children(t)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRegistration, err)
	}
	for _, field := range fields {
		if err := walkField(field); err != nil {
			return err
		}
	}
	return nil
}

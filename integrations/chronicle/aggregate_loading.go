// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle

import (
	"context"
	"reflect"

	"github.com/cratis/arc.go/commands"
)

type aggregateKey struct {
	typ         reflect.Type
	source      EventSourceID
	coordinates Coordinates
	route       Route
}

type aggregateLookup struct {
	integration *Integration
	invocation  *commands.Invocation
	tx          *transaction
	frame       *commandFrame
}

func (f *AggregateFactory[A]) resolve(ctx context.Context, lookup aggregateLookup) (A, error) {
	var zero A
	frame := lookup.frame
	if frame.source == "" || isNil(lookup.integration.options.History) {
		return zero, ErrInvalid
	}
	key := aggregateKey{typ: reflect.TypeFor[A](), source: frame.source, coordinates: frame.coordinates, route: f.definition.route}
	state, found, err := f.findOrReserveState(lookup, key)
	if err != nil {
		return zero, err
	}
	if !found {
		state, err = f.loadState(ctx, lookup, key)
		if err != nil {
			return zero, err
		}
	}
	return f.bindRoot(ctx, lookup, state, found)
}

// findOrReserveState leaves a nil state in the cache until history has been loaded and enrolled.
func (f *AggregateFactory[A]) findOrReserveState(lookup aggregateLookup, key aggregateKey) (*aggregateState, bool, error) {
	tx := lookup.tx
	tx.mu.Lock()
	if !lookup.matchesTransactionLocked() {
		tx.mu.Unlock()
		return nil, false, ErrMismatch
	}
	existing, found := tx.aggregates[key]
	if !found {
		tx.aggregates[key] = (*aggregateState)(nil)
	}
	tx.mu.Unlock()
	if !found {
		return nil, false, nil
	}
	state := existing.(*aggregateState)
	if state == nil {
		return nil, false, ErrConcurrent
	}
	if state.factory != f {
		return nil, false, commands.ErrDuplicate
	}
	return state, true, nil
}

func (lookup aggregateLookup) matchesTransactionLocked() bool {
	tx, frame := lookup.tx, lookup.frame
	if tx.closed {
		return false
	}
	if !tx.bound {
		return true
	}
	return tx.coordinates == frame.coordinates && tx.actor == frame.actor
}

func (f *AggregateFactory[A]) loadState(ctx context.Context, lookup aggregateLookup, key aggregateKey) (*aggregateState, error) {
	integration, tx, frame := lookup.integration, lookup.tx, lookup.frame
	state := &aggregateState{busy: true, factory: f}
	history, err := integration.options.History.ReadHistory(frame.context(ctx), HistoryRequest{Coordinates: frame.coordinates, Filter: Filter{Source: frame.source, Route: f.definition.route}})
	if err != nil {
		tx.poison(err)
		return nil, err
	}
	if history.Scope.Label != string(frame.source) || history.Scope.Filter.Source != frame.source {
		tx.poison(ErrMismatch)
		return nil, ErrMismatch
	}
	state.isNew = len(history.Events) == 0
	state.scope = history.Scope
	aggregate := f.construct(&AggregateRoot{state: state}) // deliberately no mutation capability during folding
	if isNil(aggregate) {
		tx.poison(ErrInvalid)
		return nil, ErrInvalid
	}
	if err := f.foldHistory(integration, aggregate, history.Events); err != nil {
		tx.poison(err)
		return nil, err
	}
	state.value = aggregate
	if err := integration.stage(ctx, lookup.invocation, Batch{Scopes: []LabeledScope{history.Scope}}); err != nil {
		return nil, err
	}
	state.busy = false
	tx.mu.Lock()
	tx.aggregates[key] = state
	tx.mu.Unlock()
	return state, nil
}

func (f *AggregateFactory[A]) foldHistory(integration *Integration, aggregate A, events []RecordedEvent) error {
	for index, event := range events {
		descriptor, registered := integration.descriptor(event.Event)
		if !registered || descriptor.Identity != event.Type {
			return ErrUnsupported
		}
		if index > 0 && event.Position <= events[index-1].Position {
			return ErrUnsupported
		}
		handler, ok := f.definition.handlers[reflect.TypeOf(event.Event)]
		if !ok {
			return ErrUnsupported
		}
		if err := handler(aggregate, event.Event); err != nil {
			return err
		}
	}
	return nil
}

func (f *AggregateFactory[A]) bindRoot(ctx context.Context, lookup aggregateLookup, state *aggregateState, reused bool) (A, error) {
	var zero A
	if err := state.enter(); err != nil {
		return zero, err
	}
	aggregate := state.value.(A)
	root := &AggregateRoot{integration: lookup.integration, invocation: lookup.invocation, transaction: lookup.tx, state: state, source: lookup.frame.source, route: f.definition.route}
	root.apply = func(event any) error {
		typ := reflect.TypeOf(event)
		if typ != nil && typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		handler, found := f.definition.handlers[typ]
		if !found {
			return ErrUnsupported
		}
		return handler(aggregate, event)
	}
	reflect.ValueOf(aggregate).Elem().Field(f.rootField).Set(reflect.ValueOf(root))
	state.leave()
	if !reused && f.definition.activate != nil {
		if err := f.definition.activate(ctx, aggregate); err != nil {
			lookup.tx.poison(err)
			return zero, err
		}
	}
	return aggregate, nil
}

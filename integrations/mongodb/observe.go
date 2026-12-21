// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package mongodb

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/tenancy"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type findSource[T any] struct {
	watcher    *Watcher
	collection *Collection[T]
	filter     bson.Raw // private immutable instruction, never model rows
}

// Observe freezes a trusted selection using the collection's registry without
// I/O or goroutines. Pair it with the existing renderer for the same binding via
// RegisterObservable[M,A,Find[M]]. Open resolves tenant/query metadata and owns
// one subscriber; the watcher owns the shared database reader. Each Next returns
// a fresh detached Find instruction, initially only after cursor establishment,
// then on namespace invalidation. Rendering and authorization remain Arc-owned.
// This Source has no Current value: plain non-wait snapshots remain pending.
// Streams retain only Open's Done channel and copied deadline, not its values.
// Cancellation first observed at/after that deadline is DeadlineExceeded;
// otherwise it is Canceled. Historical cancellation errors/causes are not retained.
// Next's supplied context still propagates its actual Err. Close releases the
// subscription cancellation state after joining active Next work.
func Observe[T any](watcher *Watcher, collection *Collection[T], selection Find[T]) (observable.Source[Find[T]], error) {
	unusableWatcher := watcher == nil || watcher.client == nil || watcher.lifetime == nil
	if unusableWatcher || !sharesClient(collection, watcher) {
		return nil, ErrConfiguration
	}
	filter, err := freezeFilterBounded(collection.registry, selection.Filter, watcher.options.MaxFilterBytes)
	if err != nil {
		return nil, err
	}
	return &findSource[T]{watcher, collection, filter}, nil
}

// sharesClient reports whether the collection has a registry and uses the watcher's client.
func sharesClient[T any](collection *Collection[T], watcher *Watcher) bool {
	return collection != nil && collection.registry != nil && collection.client == watcher.client
}

// observed returns the collections, per database, whose changes change what a query in ctx
// reads: the collection itself and, through an overlay, each layer's documents in the same
// database and the instances each layer removed, which Chronicle keeps in an event store
// database, as Arc .NET's ObservedCollections.
func (source *findSource[T]) observed(ctx context.Context, tenant tenancy.ID, database string) (map[string]map[string]bool, error) {
	name := source.collection.options.Name
	observed := map[string]map[string]bool{database: {name: true}}
	for _, layer := range OverlayFrom(ctx).layers {
		layered := name + LayerSeparator + layer.suffix()
		if !validCollection(database, layered) {
			return nil, ErrConfiguration
		}
		observed[database][layered] = true
		tombstones, collection, err := tombstoneLocation(source.collection.options.Database, tenant, layer)
		if err != nil {
			return nil, err
		}
		if observed[tombstones] == nil {
			observed[tombstones] = map[string]bool{}
		}
		observed[tombstones][collection] = true
	}
	return observed, nil
}

type findStream[T any] struct {
	source *findSource[T]
	sub    *watchSubscriber
	// Protected by watcher.mu. No parent context, method, callback or wrapper
	// may retain performer values. subscriptionErr is only a standard sentinel.
	subscriptionDone        <-chan struct{}
	subscriptionDeadline    time.Time
	subscriptionHasDeadline bool
	subscriptionErr         error
}

// subscriptionError requires watcher.mu and fixes classification on first
// observation. A Done channel cannot reveal an earlier cancellation's cause.
func (s *findStream[T]) subscriptionError() error {
	if s.subscriptionErr == nil {
		select {
		case <-s.subscriptionDone:
			s.subscriptionErr = context.Canceled
			if s.subscriptionHasDeadline && !time.Now().Before(s.subscriptionDeadline) {
				s.subscriptionErr = context.DeadlineExceeded
			}
		default:
		}
	}
	return s.subscriptionErr
}

func (source *findSource[T]) Open(ctx context.Context) (observable.Stream[Find[T]], error) {
	if ctx == nil {
		return nil, ErrConfiguration
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key, observed, err := source.resolve(ctx)
	if err != nil {
		return nil, err
	}
	w := source.watcher
	w.mu.Lock()
	sub, started, err := w.registerLocked(key, observed)
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}
	// Registration precedes both startup and initial handoff. A concurrent Close
	// can cancel this work before it starts, but still retains its done handle.
	for _, d := range started {
		go w.readDatabase(d)
	}
	stream := &findStream[T]{source: source, sub: sub, subscriptionDone: ctx.Done()}
	if deadline, ok := ctx.Deadline(); ok {
		stream.subscriptionDeadline = deadline.UTC()
		stream.subscriptionHasDeadline = true
	}
	return stream, stream.awaitOpen(ctx)
}

// resolve returns the query key of ctx's tenant and query, and the collections it observes.
func (source *findSource[T]) resolve(ctx context.Context) (queryKey, map[string]map[string]bool, error) {
	tenant, name := (tenancy.ID{}), ""
	if query, ok := queries.ContextFrom(ctx); ok {
		tenant, name = query.Tenant(), string(query.Name())
	}
	database, err := DatabaseName(source.collection.options.Database, tenant)
	if err != nil || !validCollection(database, source.collection.options.Name) {
		return queryKey{}, nil, ErrConfiguration
	}
	key := queryKey{database, source.collection.options.Name, name}
	observed, err := source.observed(ctx, tenant, database)
	if err != nil {
		return queryKey{}, nil, err
	}
	return key, observed, nil
}

// registerLocked requires w.mu. It admits a subscriber for key, subscribes it to the readers of
// every observed database and returns the readers this call created, which the caller starts.
func (w *Watcher) registerLocked(key queryKey, observed map[string]map[string]bool) (*watchSubscriber, []*databaseWatch, error) {
	if err := w.admitLocked(key); err != nil {
		return nil, nil, err
	}
	watches, started, err := w.watchesLocked(observedDatabases(key.database, observed))
	if err != nil {
		return nil, nil, err
	}
	sub := &watchSubscriber{watches: watches, key: key, observed: observed, markers: make(chan struct{}, w.options.Buffer), terminal: make(chan struct{}), opening: true}
	w.subscribers[sub] = struct{}{}
	for _, d := range watches {
		d.subs[sub] = struct{}{}
	}
	if sub.live() {
		w.enqueue(sub)
	}
	return sub, started, nil
}

// admitLocked requires w.mu.
func (w *Watcher) admitLocked(key queryKey) error {
	if w.closing || w.lifetime.Err() != nil {
		return observable.ErrClosed
	}
	if len(w.subscribers) >= w.options.MaxSubscribers {
		return ErrLimit
	}
	if w.subscribersOfLocked(key) >= w.options.MaxSubscribersPerQuery {
		return ErrLimit
	}
	return nil
}

// subscribersOfLocked requires w.mu.
func (w *Watcher) subscribersOfLocked(key queryKey) int {
	count := 0
	for s := range w.subscribers {
		if s.key == key {
			count++
		}
	}
	return count
}

// observedDatabases lists the read-model database first, then those of the overlay's tombstones.
func observedDatabases(database string, observed map[string]map[string]bool) []string {
	names := []string{database}
	for _, name := range slices.Sorted(maps.Keys(observed)) {
		if name != database {
			names = append(names, name)
		}
	}
	return names
}

// watchesLocked requires w.mu. It returns the reader of each database and those it created.
func (w *Watcher) watchesLocked(names []string) (watches, started []*databaseWatch, err error) {
	for _, name := range names {
		d, start, err := w.databaseFor(name)
		if err != nil {
			// Nothing has started or subscribed to the readers this call created.
			for _, d := range started {
				delete(w.databases, d.name)
				d.cancel()
			}
			return nil, nil, err
		}
		watches = append(watches, d)
		if start {
			started = append(started, d)
		}
	}
	return watches, started, nil
}

// awaitOpen waits for every reader the subscriber watches to establish its cursor, and stops the
// subscriber when Open's context ends first or a reader failed.
func (s *findStream[T]) awaitOpen(ctx context.Context) error {
	w, sub := s.source.watcher, s.sub
	for _, d := range sub.watches {
		select {
		case <-d.ready:
		case <-ctx.Done():
			w.mu.Lock()
			w.stopSubscriber(sub, s.subscriptionError())
			w.mu.Unlock()
			return ctx.Err()
		}
	}
	w.mu.Lock()
	sub.opening = false
	err := errors.Join(sub.failure, ctx.Err())
	if err != nil {
		w.stopSubscriber(sub, errors.Join(sub.failure, s.subscriptionError()))
	}
	w.mu.Unlock()
	return err
}

func (s *findStream[T]) Next(ctx context.Context) (Find[T], error) {
	var zero Find[T]
	if ctx == nil {
		return zero, ErrConfiguration
	}
	w, sub := s.source.watcher, s.sub
	w.mu.Lock()
	if sub.closing || sub.removed {
		w.mu.Unlock()
		return zero, observable.ErrClosed
	}
	if sub.active != nil {
		w.mu.Unlock()
		return zero, observable.ErrConcurrentNext
	}
	sub.active = make(chan struct{})
	subscriptionDone := s.subscriptionDone
	subscriptionErr := s.subscriptionError()
	w.mu.Unlock()
	defer s.endNext()
	err := errors.Join(ctx.Err(), subscriptionErr)
	if err != nil {
		return zero, err
	}
	if proceed, err := s.awaitMarker(ctx, subscriptionDone); !proceed {
		return zero, err
	}
	filter, err := decodeFilter(s.source.filter)
	if err != nil {
		return zero, err
	}
	return Find[T]{Filter: filter}, nil
}

// endNext releases the active Next and wakes a Close joining it.
func (s *findStream[T]) endNext() {
	w, sub := s.source.watcher, s.sub
	w.mu.Lock()
	close(sub.active)
	sub.active = nil
	w.mu.Unlock()
}

// awaitMarker waits for an invalidation marker or the terminal signal and reports whether Next
// produces a value. It does not when Next's or Open's context ends first or the subscriber failed.
func (s *findStream[T]) awaitMarker(ctx context.Context, subscriptionDone <-chan struct{}) (bool, error) {
	w, sub := s.source.watcher, s.sub
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-subscriptionDone:
		w.mu.Lock()
		err := s.subscriptionError()
		w.mu.Unlock()
		return false, err
	case <-sub.terminal:
	case <-sub.markers:
	}
	w.mu.Lock()
	err := sub.failure
	w.mu.Unlock()
	return err == nil, err
}

func (s *findStream[T]) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrConfiguration
	}
	w, sub := s.source.watcher, s.sub
	w.mu.Lock()
	sub.closing = true
	w.stopSubscriber(sub, observable.ErrClosed)
	active := sub.active
	w.mu.Unlock()
	if active != nil {
		if err := waitWatch(ctx, active); err != nil {
			return err
		}
	}
	w.mu.Lock()
	w.removeSubscriberLocked(sub)
	s.subscriptionDone = nil
	s.subscriptionDeadline = time.Time{}
	s.subscriptionHasDeadline = false
	s.subscriptionErr = nil
	w.mu.Unlock()
	// A subscriber owns no cursor/reader and must not stop the shared owner.
	return nil
}

// removeSubscriberLocked requires w.mu and removes the subscriber once.
func (w *Watcher) removeSubscriberLocked(sub *watchSubscriber) {
	if sub.removed {
		return
	}
	delete(w.subscribers, sub)
	for _, d := range sub.watches {
		delete(d.subs, sub)
	}
	sub.removed = true
}

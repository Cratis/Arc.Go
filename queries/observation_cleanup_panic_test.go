// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
)

func TestFailedChannelStartupRetainsCleanupPanicUntilProducerJoins(t *testing.T) {
	for _, rawStream := range []bool{false, true} {
		t.Run(map[bool]string{false: "channel factory", true: "custom stream boundary"}[rawStream], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				failure := errors.New("partial channel startup failed")
				started, release, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
				go func() {
					defer close(joined)
					close(started)
					<-release
				}()
				<-started
				calls := 0
				cleanup := newPanicCleanup(joined, &calls)
				source := panicCleanupSource(rawStream, cleanup, failure)
				holder := &plainResources{}
				p := observationPipeline(t, observableRegistry(t, source), queries.PipelineOptions{CleanupTimeout: time.Second, MaxObservations: 1, OpenResources: func(context.Context) (execution.Resources, error) { return holder, nil }})
				o, _, err := p.Open(context.Background(), "Item.Observe", queries.Request{})
				var diagnostic *execution.PanicError
				assertCleanupPanicStartup(t, cleanupPanicStartup{o, err, calls, holder.closes}, failure, &diagnostic)
				if _, _, err := p.Open(context.Background(), "Item.Observe", queries.Request{}); !errors.Is(err, queries.ErrObservationCapacity) {
					t.Fatal("unknown join released capacity", err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := p.CloseObservations(ctx); !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &diagnostic) {
					t.Fatal("incomplete continuation lost panic", err)
				}
				if holder.closes != 0 {
					t.Fatal("resources disposed beneath producer")
				}
				close(release)
				<-joined
				assertCleanupPanicJoined(t, p, &diagnostic)
				if holder.closes != 1 || calls != 3 {
					t.Fatalf("cleanup/resource calls %d/%d", calls, holder.closes)
				}
			})
		})
	}
}

func newPanicCleanup(joined <-chan struct{}, calls *int) func(context.Context) error {
	return func(ctx context.Context) error {
		(*calls)++
		if *calls == 1 {
			panic("cleanup interrupted before join")
		}
		select {
		case <-joined:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func panicCleanupSource(rawStream bool, cleanup func(context.Context) error, failure error) observable.Source[Item] {
	source := observable.FromChannelFactory(func(context.Context) (<-chan Item, func(context.Context) error, error) {
		return make(chan Item), cleanup, failure
	})
	if rawStream {
		source = sourceFunc[Item](func(context.Context) (observable.Stream[Item], error) {
			return streamFuncs[Item]{next: func(context.Context) (Item, error) { return Item{}, io.EOF }, close: cleanup}, failure
		})
	}
	return source
}

type cleanupPanicStartup struct {
	observation   *queries.Observation
	err           error
	calls, closes int
}

func assertCleanupPanicStartup(t *testing.T, startup cleanupPanicStartup, failure error, diagnostic **execution.PanicError) {
	t.Helper()
	switch {
	case startup.observation != nil, !errors.Is(startup.err, failure), !errors.Is(startup.err, observable.ErrJoinPending),
		!errors.As(startup.err, diagnostic), startup.calls != 1, startup.closes != 0:
		t.Fatalf("failed startup = %v, %v; cleanup/resource calls %d/%d", startup.observation, startup.err, startup.calls, startup.closes)
	}
}

func assertCleanupPanicJoined(t *testing.T, p queries.ObservablePipeline, diagnostic **execution.PanicError) {
	t.Helper()
	err := p.CloseObservations(context.Background())
	switch {
	case !errors.As(err, diagnostic), errors.Is(err, observable.ErrJoinPending), errors.Is(err, context.DeadlineExceeded):
		t.Fatal("joined cleanup lost panic or retained waiting", err)
	}
	if err := p.CloseObservations(context.Background()); err != nil {
		t.Fatal("joined observation not forgotten", err)
	}
}

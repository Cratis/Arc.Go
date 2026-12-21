// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package observable_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cratis/arc.go/observable"
)

func mustState[T any](t *testing.T, value T, options observable.SubjectOptions[T]) *observable.State[T] {
	t.Helper()
	s, err := observable.NewState(value, options)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func mustOpen[T any](t *testing.T, source observable.Source[T]) observable.Stream[T] {
	t.Helper()
	s, err := source.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s
}
func next[T any](t *testing.T, s observable.Stream[T], want T) {
	t.Helper()
	got, err := s.Next(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Next = %v, %v; want %v", got, err, want)
	}
}

func TestPendingCurrentNilAndZero(t *testing.T) {
	state, err := observable.NewPendingState[*int](observable.SubjectOptions[*int]{})
	if err != nil {
		t.Fatal(err)
	}
	if _, present, err := state.Current(t.Context()); present || err != nil {
		t.Fatalf("pending = %v, %v", present, err)
	}
	s := mustOpen(t, state)
	requireObservableNoError(t, state.Publish(t.Context(), nil))
	next(t, s, (*int)(nil))
	switch value, present, err := state.Current(t.Context()); {
	case value != nil,
		!present,
		err != nil:
		t.Fatalf("current nil = %v, %v, %v", value, present, err)
	}
	zero := mustState(t, 0, observable.SubjectOptions[int]{})
	next(t, mustOpen(t, zero), 0)
}

func TestCompleteRetainsCurrentAndDrainsQueue(t *testing.T) {
	state := mustState(t, 1, observable.SubjectOptions[int]{})
	s := mustOpen(t, state)
	requireObservableNoError(t, state.Publish(t.Context(), 2))
	requireObservableNoError(t, state.Complete())
	requireObservableNoError(t, state.Complete())
	next(t, s, 1)
	next(t, s, 2)
	assertObservableNextError(t, s, io.EOF)
	switch value, present, err := state.Current(t.Context()); {
	case value != 2,
		!present,
		err != nil:
		t.Fatalf("completed current = %v, %v, %v", value, present, err)
	}
	late := mustOpen(t, state)
	next(t, late, 2)
	assertObservableNextError(t, late, io.EOF)
	requireObservableError(t, state.Publish(t.Context(), 3), observable.ErrClosed)
}

func TestFailureNeverPresentsStaleSuccess(t *testing.T) {
	state := mustState(t, 1, observable.SubjectOptions[int]{})
	s := mustOpen(t, state)
	failure := errors.New("source failure")
	requireObservableNoError(t, state.Fail(failure))
	if _, _, err := state.Current(t.Context()); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	assertObservableNextError(t, s, failure)
	if _, err := state.Open(t.Context()); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	requireObservableError(t, state.Publish(t.Context(), 2), observable.ErrClosed)
}

func TestOverflowIsIsolatedAndReportedAsPartial(t *testing.T) {
	subject, err := observable.NewSubject[int](observable.SubjectOptions[int]{Buffer: 1})
	if err != nil {
		t.Fatal(err)
	}
	slow, fast := mustOpen(t, subject), mustOpen(t, subject)
	requireObservableNoError(t, subject.Publish(t.Context(), 1))
	next(t, fast, 1)
	var report *observable.PublishError
	switch err := subject.Publish(t.Context(), 2); {
	case !errors.As(err, &report),
		report.Delivered != 1,
		report.Overflowed != 1,
		!errors.Is(err, observable.ErrOverflow):
		t.Fatalf("partial = %#v, %v", report, err)
	}
	assertObservableNextError(t, slow, observable.ErrOverflow)
	next(t, fast, 2)
	requireObservableNoError(t, subject.Publish(t.Context(), 3))
	next(t, fast, 3)
}

func TestCloseOnlyDetachesOneSubscriber(t *testing.T) {
	state := mustState(t, 1, observable.SubjectOptions[int]{})
	first, second := mustOpen(t, state), mustOpen(t, state)
	requireObservableNoError(t, first.Close(t.Context()))
	requireObservableNoError(t, first.Close(t.Context()))
	assertObservableNextError(t, first, observable.ErrClosed)
	next(t, second, 1)
	requireObservableNoError(t, state.Publish(t.Context(), 2))
	next(t, second, 2)
}

func TestCloneIsolationAndNoPartialPublicationOnCloneFailure(t *testing.T) {
	failure := errors.New("clone failure")
	state := mustState(t, []int{1}, observable.SubjectOptions[[]int]{Clone: func(value []int) ([]int, error) {
		if len(value) > 0 && value[0] < 0 {
			return nil, failure
		}
		return slices.Clone(value), nil
	}})
	first, second := mustOpen(t, state), mustOpen(t, state)
	got, err := first.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got[0] = 99
	next(t, second, []int{1})
	current, _, err := state.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	current[0] = 88
	requireObservableError(t, state.Publish(t.Context(), []int{-1}), failure)
	current, present, err := state.Current(t.Context())
	switch {
	case !reflect.DeepEqual(current, []int{1}),
		!present,
		err != nil:
		t.Fatalf("current changed: %v, %v, %v", current, present, err)
	}
}

func TestBlockedNextCancellationAndConcurrentNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, err := observable.NewPendingState[int](observable.SubjectOptions[int]{})
		if err != nil {
			t.Fatal(err)
		}
		s := mustOpen(t, state)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := s.Next(ctx); done <- err }()
		synctest.Wait()
		assertObservableNextError(t, s, observable.ErrConcurrentNext)
		cancel()
		requireObservableError(t, <-done, context.Canceled)
		go func() { _, err := s.Next(t.Context()); done <- err }()
		synctest.Wait()
		requireObservableNoError(t, s.Close(t.Context()))
		requireObservableError(t, <-done, observable.ErrClosed)
	})
}

func TestOpenCancellationDoesNotFailSharedSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, err := observable.NewPendingState[int](observable.SubjectOptions[int]{})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		s, err := state.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := s.Next(t.Context()); done <- err }()
		synctest.Wait()
		cancel()
		requireObservableError(t, <-done, context.Canceled)
		requireObservableNoError(t, s.Close(t.Context()))
		requireObservableNoError(t, state.Publish(t.Context(), 7))
		next(t, mustOpen(t, state), 7)
	})
}

func TestPublishCancellationWhileCloneInProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		subject, err := observable.NewSubject[int](observable.SubjectOptions[int]{Clone: func(value int) (int, error) {
			close(entered)
			<-release
			return value, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- subject.Publish(t.Context(), 1) }()
		<-entered
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		requireObservableError(t, subject.Publish(ctx, 2), context.Canceled)
		close(release)
		requireObservableNoError(t, <-done)
	})
}

func TestConcurrentPublishersShareSubscriberOrdering(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		subject, err := observable.NewSubject[int](observable.SubjectOptions[int]{Buffer: 32})
		if err != nil {
			t.Fatal(err)
		}
		first, second := mustOpen(t, subject), mustOpen(t, subject)
		var workers sync.WaitGroup
		for value := range 32 {
			workers.Go(func() {
				reportConcurrentObservableError(t, subject.Publish(t.Context(), value))
			})
		}
		workers.Wait()
		assertConcurrentSubscriberOrdering(t, first, second)
	})
}

func TestAtomicReplayAndPublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := mustState(t, 0, observable.SubjectOptions[int]{})
		var stream observable.Stream[int]
		var workers sync.WaitGroup
		workers.Go(func() {
			var err error
			stream, err = state.Open(t.Context())
			reportConcurrentObservableError(t, err)
		})
		workers.Go(func() {
			reportConcurrentObservableError(t, state.Publish(t.Context(), 1))
		})
		workers.Wait()
		requireObservableNoError(t, state.Complete())
		values := readAtomicReplay(t, stream)
		if !reflect.DeepEqual(values, []int{1}) && !reflect.DeepEqual(values, []int{0, 1}) {
			t.Fatalf("non-atomic replay: %v", values)
		}
		requireObservableNoError(t, stream.Close(t.Context()))
	})
}

func TestProducerIsLazyAndCloseJoinsBlockedEmit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, stopped := false, false
		source := observable.FromProducer(func(ctx context.Context, emit func(int) error) error {
			started = true
			defer func() { stopped = true }()
			return emit(0)
		})
		if started {
			t.Fatal("producer activated during construction")
		}
		s := mustOpen(t, source)
		synctest.Wait()
		if !started {
			t.Fatal("producer not activated")
		}
		requireObservableNoError(t, s.Close(t.Context()))
		if !stopped {
			t.Fatal("Close did not join producer")
		}
	})
}

func TestProducerCloseDuringStartupCanContinueJoining(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		s := observable.FromProducer(func(context.Context, func(int) error) error { <-release; return nil })
		stream, err := s.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := stream.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unjoined Close = %v", err)
		}
		close(release)
		requireObservableNoError(t, stream.Close(t.Context()))
		assertObservableNextError(t, stream, observable.ErrClosed)
	})
}

func TestIteratorStopsEarlyAndJoinsCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cleaned := false
		source := observable.FromIterator(func(context.Context) iter.Seq2[int, error] {
			return func(yield func(int, error) bool) {
				defer func() { cleaned = true }()
				for value := range 10 {
					if !yield(value, nil) {
						return
					}
				}
			}
		})
		s := mustOpen(t, source)
		next(t, s, 0)
		requireObservableNoError(t, s.Close(t.Context()))
		if !cleaned {
			t.Fatal("iterator cleanup not joined")
		}
	})
}

func TestProducerCompletionAndFailureRemainDistinct(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("producer failed")
		for _, terminal := range []error{nil, failure} {
			stream, err := observable.FromProducer(func(context.Context, func(int) error) error { return terminal }).Open(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			want := terminal
			if want == nil {
				want = io.EOF
			}
			if _, err := stream.Next(t.Context()); !errors.Is(err, want) {
				t.Fatalf("terminal = %v, want %v", err, want)
			}
			requireObservableError(t, stream.Close(t.Context()), terminal)
		}
	})
}

func TestChannelFactoryCleanupIsOwnedAndBorrowedChannelIsNotClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		values := make(chan int, 1)
		values <- 5
		cleanupCalls := 0
		source := observable.FromChannelFactory(func(context.Context) (<-chan int, func(context.Context) error, error) {
			return values, func(context.Context) error { cleanupCalls++; return nil }, nil
		})
		s := mustOpen(t, source)
		next(t, s, 5)
		requireObservableNoError(t, s.Close(t.Context()))
		requireObservableNoError(t, s.Close(t.Context()))
		if cleanupCalls != 1 {
			t.Fatalf("cleanup calls = %d", cleanupCalls)
		}
		values <- 6 // panics if the framework closed the borrowed channel
	})
}

func TestInvalidConstructionAndContexts(t *testing.T) {
	if _, err := observable.NewSubject[int](observable.SubjectOptions[int]{Buffer: -1}); !errors.Is(err, observable.ErrInvalidOptions) {
		t.Fatal(err)
	}
	state := mustState(t, 1, observable.SubjectOptions[int]{})
	//nolint:staticcheck // Verify the explicit nil-context rejection contract.
	if _, err := state.Open(nil); !errors.Is(err, observable.ErrInvalidOptions) {
		t.Fatal(err)
	}
	//nolint:staticcheck // Verify the explicit nil-context rejection contract.
	requireObservableError(t, state.Publish(nil, 2), observable.ErrInvalidOptions)
	requireObservableError(t, state.Fail(nil), observable.ErrInvalidOptions)
}

func assertConcurrentSubscriberOrdering(t *testing.T, first, second observable.Stream[int]) {
	t.Helper()
	seen := make(map[int]bool)
	for range 32 {
		a := readObservableNext(t, first)
		b := readObservableNext(t, second)
		if a != b || seen[a] {
			t.Fatalf("inconsistent/duplicate ordering: %d, %d", a, b)
		}
		seen[a] = true
	}
}

func readAtomicReplay(t *testing.T, stream observable.Stream[int]) []int {
	t.Helper()
	var values []int
	for {
		value, err := stream.Next(t.Context())
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	return values
}

func reportConcurrentObservableError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}

func requireObservableNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireObservableError(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatal(err)
	}
}

func assertObservableNextError[T any](t *testing.T, stream observable.Stream[T], want error) {
	t.Helper()
	_, err := stream.Next(t.Context())
	requireObservableError(t, err, want)
}

func readObservableNext[T any](t *testing.T, stream observable.Stream[T]) T {
	t.Helper()
	value, err := stream.Next(t.Context())
	requireObservableNoError(t, err)
	return value
}

func ExampleState() {
	ctx := context.Background()
	state, err := observable.NewState([]string{}, observable.SubjectOptions[[]string]{Clone: func(value []string) ([]string, error) { return slices.Clone(value), nil }})
	if err != nil {
		panic(err)
	}
	stream, err := state.Open(ctx)
	if err != nil {
		panic(err)
	}
	initial, err := stream.Next(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(len(initial))
	if err := state.Publish(ctx, []string{"Ada"}); err != nil {
		panic(err)
	}
	current, err := stream.Next(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(current)
	if err := stream.Close(ctx); err != nil {
		panic(err)
	}
	// Output:
	// 0
	// [Ada]
}

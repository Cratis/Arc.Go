// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package execution_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cratis/arc.go/execution"
)

type diagnosticJoinHolder struct {
	closes int
	joins  int
	join   func() error
}

func (h *diagnosticJoinHolder) Close(context.Context) error { h.closes++; return nil }
func (h *diagnosticJoinHolder) Join(context.Context) error {
	h.joins++
	if h.joins == 1 {
		return h.join()
	}
	return nil
}

type typedJoinFailure struct{ cause error }

func (e *typedJoinFailure) Error() string { return "typed join failure" }
func (e *typedJoinFailure) Unwrap() error { return e.cause }

type priorJoinDiagnosticCase struct {
	name  string
	first func() error
	want  error
	panic bool
}

func TestResourceJoinRetainsPriorDiagnosticsWithoutWaitErrors(t *testing.T) {
	failure := errors.New("cleanup domain failure")
	typed := &typedJoinFailure{cause: errors.Join(failure, context.DeadlineExceeded)}
	for _, tc := range []priorJoinDiagnosticCase{
		{name: "plain timeout", first: func() error { return context.DeadlineExceeded }},
		{name: "mixed failure", first: func() error { return errors.Join(failure, context.DeadlineExceeded) }, want: failure},
		{name: "typed mixed failure", first: func() error { return typed }, want: typed},
		{name: "panic", first: func() error { panic("join diagnostic") }, panic: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &diagnosticJoinHolder{join: tc.first}
			scope, err := execution.OpenScope(context.Background(), func(context.Context) (execution.Resources, error) { return h, nil })
			if err != nil {
				t.Fatal(err)
			}
			requirePendingResourceJoin(t, scope)
			for range 2 {
				err = scope.Close(context.Background())
				assertRetainedJoinDiagnostic(t, err, tc)
				if tc.want == typed {
					assertTypedJoinFailure(t, err, typed, failure)
				}
			}
			if h.closes != 1 || h.joins != 2 {
				t.Fatalf("closes/joins = %d/%d", h.closes, h.joins)
			}
		})
	}
}

func TestReturnedResourceJoinPanicDiagnosticCertifiesCompletion(t *testing.T) {
	failure := &execution.PanicError{Value: "joined producer panic"}
	h := &diagnosticJoinHolder{join: func() error { return failure }}
	scope, err := execution.OpenScope(context.Background(), func(context.Context) (execution.Resources, error) { return h, nil })
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err = scope.Close(context.Background())
		assertCompletedJoinPanic(t, err, failure)
	}
	if h.closes != 1 || h.joins != 1 {
		t.Fatalf("closes/joins = %d/%d", h.closes, h.joins)
	}
}

type joinHolder struct {
	closes  atomic.Int32
	joins   atomic.Int32
	ready   chan struct{}
	failure error
}

func (h *joinHolder) Close(context.Context) error { h.closes.Add(1); return h.failure }
func (h *joinHolder) Join(ctx context.Context) error {
	h.joins.Add(1)
	select {
	case <-h.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestResourceJoinResumesWithoutRepeatingDisposal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &joinHolder{ready: make(chan struct{})}
		scope, err := execution.OpenScope(context.Background(), func(context.Context) (execution.Resources, error) { return h, nil })
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := scope.Close(ctx); !errors.Is(err, execution.ErrScopeJoinPending) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if err := scope.CheckContext(context.Background()); !errors.Is(err, execution.ErrScopeClosed) {
			t.Fatal("admission reopened", err)
		}
		close(h.ready)
		assertResourceJoinResumed(t, scope)
		if h.closes.Load() != 1 || h.joins.Load() != 2 {
			t.Fatalf("closes/joins = %d/%d", h.closes.Load(), h.joins.Load())
		}
	})
}

func TestCompletedResourceFailuresAreNeverRetried(t *testing.T) {
	for _, failure := range []error{errors.New("nonretryable disposal failure"), context.DeadlineExceeded} {
		h := &holder{close: func(context.Context) error { return failure }}
		scope, err := execution.OpenScope(context.Background(), openHolder(h))
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			err := scope.Close(context.Background())
			if !errors.Is(err, failure) || errors.Is(err, execution.ErrScopeJoinPending) {
				t.Fatal(err)
			}
		}
		if h.closes.Load() != 1 {
			t.Fatal("repeated nonretryable cleanup", h.closes.Load())
		}
	}
}

func TestResourceJoinPreservesInitiationFailureAlongsideTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("disposal side effect failed")
		h := &joinHolder{ready: make(chan struct{}), failure: errors.Join(failure, context.DeadlineExceeded)}
		scope, err := execution.OpenScope(context.Background(), func(context.Context) (execution.Resources, error) { return h, nil })
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := scope.Close(ctx); !errors.Is(err, failure) || !errors.Is(err, execution.ErrScopeJoinPending) {
			t.Fatal(err)
		}
		close(h.ready)
		for range 2 {
			err := scope.Close(context.Background())
			assertDisposalFailureWithoutWaitError(t, err, failure)
		}
		if h.closes.Load() != 1 || h.joins.Load() != 2 {
			t.Fatal("repeated disposal")
		}
	})
}

func requirePendingResourceJoin(t *testing.T, scope *execution.Scope) {
	t.Helper()
	first := scope.Close(context.Background())
	var pending *execution.PendingScopeError
	switch {
	case !errors.Is(first, execution.ErrScopeJoinPending), !errors.As(first, &pending), pending.Scope() != scope:
		t.Fatal("missing pending owner", first)
	}
}

func assertRetainedJoinDiagnostic(t *testing.T, err error, tc priorJoinDiagnosticCase) {
	t.Helper()
	switch {
	case (!tc.panic && !errors.Is(err, tc.want)), errors.Is(err, context.DeadlineExceeded), errors.Is(err, execution.ErrScopeJoinPending):
		t.Fatal("lost failure or retained provisional wait", err)
	}
	var diagnostic *execution.PanicError
	if errors.As(err, &diagnostic) != tc.panic {
		t.Fatal("panic diagnostic lost", err)
	}
}

func assertTypedJoinFailure(t *testing.T, err error, typed *typedJoinFailure, failure error) {
	t.Helper()
	var got *typedJoinFailure
	switch {
	case !errors.As(err, &got), got != typed, !errors.Is(err, failure):
		t.Fatal("typed mixed failure lost", err)
	}
}

func assertCompletedJoinPanic(t *testing.T, err error, failure *execution.PanicError) {
	t.Helper()
	var diagnostic *execution.PanicError
	switch {
	case !errors.Is(err, failure), !errors.As(err, &diagnostic), diagnostic != failure, errors.Is(err, execution.ErrScopeJoinPending):
		t.Fatal("returned diagnostic mistaken for unknown completion", err)
	}
}

func assertResourceJoinResumed(t *testing.T, scope *execution.Scope) {
	t.Helper()
	if err := scope.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := scope.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func assertDisposalFailureWithoutWaitError(t *testing.T, err, failure error) {
	t.Helper()
	switch {
	case !errors.Is(err, failure), errors.Is(err, context.DeadlineExceeded), errors.Is(err, execution.ErrScopeJoinPending):
		t.Fatal(err)
	}
}

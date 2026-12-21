// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package streaming_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cratis/arc.go/internal/streaming"
)

func TestWriterCopiesFramesAndAcknowledgesOnlyAfterWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		global := newTestStreamBudget(t, 16)
		started := make(chan []byte, 1)
		release := make(chan struct{})
		w := newTestStreamWriter(t, t.Context(), streaming.WriterOptions{Application: global}, func(_ context.Context, frame []byte) error {
			started <- slices.Clone(frame)
			<-release
			return nil
		})
		frame := []byte("immutable")
		delivered := make(chan error, 1)
		go func() { delivered <- w.Deliver(t.Context(), frame, nil) }()
		synctest.Wait()
		assertWriterQueuedReservation(t, w, global)
		frame[0] = 'x'
		run := make(chan error, 1)
		go func() { run <- w.Run() }()
		if got := <-started; string(got) != "immutable" {
			t.Fatal(string(got))
		}
		synctest.Wait()
		assertWriterAcknowledgementPending(t, delivered, global)
		close(release)
		assertWriterAcknowledgedAndReleased(t, delivered, w, global)
		if err := w.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-run; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestWriterLegacyFenceWaitsForInflightPredecessorAndDropsObsoleteQueuedJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owners, err := streaming.NewSubscriptions(t.Context(), streaming.SubscriptionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		old, _, err := owners.Subscribe("q", nil)
		if err != nil {
			t.Fatal(err)
		}
		started := make(chan string, 4)
		release := make(chan struct{})
		w := newTestStreamWriter(t, t.Context(), streaming.WriterOptions{Owners: owners}, func(_ context.Context, frame []byte) error {
			started <- string(frame)
			if string(frame) == "old" {
				<-release
			}
			return nil
		})
		run := make(chan error, 1)
		go func() { run <- w.Run() }()
		oldDelivery := make(chan error, 1)
		go func() { oldDelivery <- w.Deliver(old.Context(), []byte("old"), old) }()
		if got := <-started; got != "old" {
			t.Fatal(got)
		}
		obsoleteDelivery := make(chan error, 1)
		go func() { obsoleteDelivery <- w.Deliver(t.Context(), []byte("obsolete queued"), old) }()
		synctest.Wait()
		next, replaced, err := owners.Subscribe("q", nil)
		switch {
		case err != nil, replaced != old:
			t.Fatal(err)
		}
		fenced := make(chan error, 1)
		go func() { fenced <- w.Fence(next.Context()) }()
		synctest.Wait()
		assertWriterFencePending(t, fenced)
		if err := w.Deliver(t.Context(), []byte("late old"), old); !errors.Is(err, streaming.ErrObsolete) {
			t.Fatal(err)
		}
		close(release)
		assertWriterFenceDeliveries(t, fenced, oldDelivery, obsoleteDelivery)
		assertWriterTerminalSuccessor(t, w, next, started)
		if err := w.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		<-run
		owners.Joined(old)
		owners.Joined(next)
	})
}

func TestWriterCloseTimeoutRetainsInflightBytesUntilActualJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		global := newTestStreamBudget(t, 10)
		started := make(chan struct{})
		release := make(chan struct{})
		w := newTestStreamWriter(t, t.Context(), streaming.WriterOptions{Application: global}, func(context.Context, []byte) error { close(started); <-release; return nil })
		run := make(chan error, 1)
		go func() { run <- w.Run() }()
		delivered := make(chan error, 1)
		go func() { delivered <- w.Deliver(t.Context(), []byte("retained"), nil) }()
		<-started
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		assertWriterCloseStillPending(t, ctx, w, global)
		close(release)
		if err := w.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if global.Used() != 0 {
			t.Fatal(global.Used())
		}
		if err := <-delivered; err == nil {
			t.Fatal("canceled delivery succeeded")
		}
		<-run
	})
}

func TestWriterQueueAndByteOverloadCloseRatherThanDrop(t *testing.T) {
	type writerOverloadCase struct {
		name    string
		options streaming.WriterOptions
		want    error
	}
	for _, tc := range []writerOverloadCase{
		{"jobs", streaming.WriterOptions{MaxJobs: 1}, streaming.ErrWriterCapacity},
		{"connection bytes", streaming.WriterOptions{MaxQueuedBytes: 3}, streaming.ErrByteCapacity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newTestStreamWriter(t, t.Context(), tc.options, func(context.Context, []byte) error { t.Error("unstarted writer invoked"); return nil })
				first := make(chan error, 1)
				go func() { first <- w.Deliver(t.Context(), []byte("abc"), nil) }()
				synctest.Wait()
				if err := w.Deliver(t.Context(), []byte("d"), nil); !errors.Is(err, tc.want) {
					t.Fatal(err)
				}
				if err := <-first; err == nil {
					t.Fatal("dropped queued frame reported success")
				}
				if err := w.Close(t.Context()); !errors.Is(err, tc.want) {
					t.Fatal(err)
				}
				if w.RetainedBytes() != 0 {
					t.Fatal(w.RetainedBytes())
				}
			})
		})
	}
}

func TestWriterGlobalBudgetFailureLeavesOtherConnectionReservationsIntact(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		global := newTestStreamBudget(t, 3)
		w1 := newTestStreamWriter(t, t.Context(), streaming.WriterOptions{Application: global}, func(context.Context, []byte) error { return nil })
		w2 := newTestStreamWriter(t, t.Context(), streaming.WriterOptions{Application: global}, func(context.Context, []byte) error { return nil })
		first := make(chan error, 1)
		go func() { first <- w1.Deliver(t.Context(), []byte("abc"), nil) }()
		synctest.Wait()
		if err := w2.Deliver(t.Context(), []byte("d"), nil); !errors.Is(err, streaming.ErrByteCapacity) {
			t.Fatal(err)
		}
		if global.Used() != 3 || w2.RetainedBytes() != 0 {
			t.Fatal(global.Used(), w2.RetainedBytes())
		}
		if err := w1.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-first; err == nil {
			t.Fatal("close acknowledged queued write")
		}
		if global.Used() != 0 {
			t.Fatal(global.Used())
		}
	})
}

func TestWriterFrameOversizeDoesNotCloseConnectionAndFailureJoinsQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("transport failed")
		w := newTestStreamWriter(t, t.Context(), streaming.WriterOptions{MaxFrameBytes: 3}, func(context.Context, []byte) error { return failure })
		if err := w.Deliver(t.Context(), []byte("oversize"), nil); !errors.Is(err, streaming.ErrFrameCapacity) {
			t.Fatal(err)
		}
		first, second := make(chan error, 1), make(chan error, 1)
		go func() { first <- w.Deliver(t.Context(), []byte("abc"), nil) }()
		synctest.Wait()
		go func() { second <- w.Deliver(t.Context(), []byte("def"), nil) }()
		synctest.Wait()
		if err := w.Run(); !errors.Is(err, failure) {
			t.Fatal(err)
		}
		if err := <-first; !errors.Is(err, failure) {
			t.Fatal(err)
		}
		if err := <-second; err == nil {
			t.Fatal("failure acknowledged unwritten queue")
		}
		if w.RetainedBytes() != 0 {
			t.Fatal(w.RetainedBytes())
		}
		if err := w.Close(t.Context()); !errors.Is(err, failure) {
			t.Fatal(err)
		}
	})
}

func TestWriterKeepaliveUsesSoleLoopAndPanicDoesNotLeakReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pinged := make(chan struct{}, 1)
		w := newTestStreamWriter(t, t.Context(), streaming.WriterOptions{KeepAliveInterval: time.Second, KeepAlive: func(context.Context) error { pinged <- struct{}{}; return nil }}, func(context.Context, []byte) error { panic("transport panic") })
		run := make(chan error, 1)
		go func() { run <- w.Run() }()
		<-pinged
		if err := w.Deliver(t.Context(), []byte("test"), nil); err == nil {
			t.Fatal("panic acknowledged")
		}
		if err := <-run; err == nil {
			t.Fatal("panic swallowed")
		}
		if w.RetainedBytes() != 0 {
			t.Fatal("panic leaked reservation")
		}
	})
}

func TestByteReservationIdempotentAndOverflowSafe(t *testing.T) {
	budget := newTestStreamBudget(t, 10)
	reservation, err := budget.Acquire(9)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := budget.Acquire(9223372036854775807); !errors.Is(err, streaming.ErrByteCapacity) {
		t.Fatal(err)
	}
	reservation.Release()
	reservation.Release()
	if budget.Used() != 0 {
		t.Fatal(budget.Used())
	}
}

func assertWriterQueuedReservation(t *testing.T, w *streaming.Writer, global *streaming.Budget) {
	t.Helper()
	if w.RetainedBytes() != 9 || global.Used() != 9 {
		t.Fatal(w.RetainedBytes(), global.Used())
	}
}

func assertWriterAcknowledgementPending(t *testing.T, delivered <-chan error, global *streaming.Budget) {
	t.Helper()
	select {
	case err := <-delivered:
		t.Fatal("queue admission acknowledged as write", err)
	default:
	}
	if global.Used() != 9 {
		t.Fatal("in-flight bytes released early")
	}
}

func assertWriterAcknowledgedAndReleased(t *testing.T, delivered <-chan error, w *streaming.Writer, global *streaming.Budget) {
	t.Helper()
	if err := <-delivered; err != nil {
		t.Fatal(err)
	}
	if global.Used() != 0 || w.RetainedBytes() != 0 {
		t.Fatal("reservations retained after acknowledgement")
	}
}

func assertWriterFenceDeliveries(t *testing.T, fenced, oldDelivery, obsoleteDelivery <-chan error) {
	t.Helper()
	if err := <-fenced; err != nil {
		t.Fatal(err)
	}
	if err := <-oldDelivery; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := <-obsoleteDelivery; !errors.Is(err, streaming.ErrObsolete) {
		t.Fatal(err)
	}
}

func assertWriterTerminalSuccessor(t *testing.T, w *streaming.Writer, next *streaming.Operation, started <-chan string) {
	t.Helper()
	if err := w.DeliverTerminal(next.Context(), []byte("terminal successor"), next); err != nil {
		t.Fatal(err)
	}
	if got := <-started; got != "terminal successor" {
		t.Fatal(got)
	}
	if err := w.Deliver(t.Context(), []byte("behind terminal"), next); !errors.Is(err, streaming.ErrObsolete) {
		t.Fatal(err)
	}
}

func assertWriterCloseStillPending(t *testing.T, ctx context.Context, w *streaming.Writer, global *streaming.Budget) {
	t.Helper()
	if err := w.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if global.Used() != 8 || w.RetainedBytes() != 8 {
		t.Fatal("cancellation released unjoined bytes", global.Used())
	}
	select {
	case <-w.Done():
		t.Fatal("cancel claimed callback joined")
	default:
	}
}

func newTestStreamWriter(t *testing.T, ctx context.Context, options streaming.WriterOptions, write streaming.WriteFrame) *streaming.Writer {
	t.Helper()
	w, err := streaming.NewWriter(ctx, options, write)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func newTestStreamBudget(t *testing.T, limit int64) *streaming.Budget {
	t.Helper()
	budget, err := streaming.NewBudget(limit)
	if err != nil {
		t.Fatal(err)
	}
	return budget
}

func assertWriterFencePending(t *testing.T, fenced <-chan error) {
	t.Helper()
	select {
	case err := <-fenced:
		t.Fatal("fence passed an in-flight predecessor", err)
	default:
	}
}

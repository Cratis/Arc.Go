// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package observable

import (
	"context"
	"errors"
	"io"

	"github.com/cratis/arc.go/execution"
	boundary "github.com/cratis/arc.go/internal/pipeline"
)

// ChannelFactory opens a borrowed channel and returns a cleanup callback that
// must cancel and join its producer. The callback must support serialized
// continuation after a context error, ErrJoinPending or panic, without repeating
// disposal or side effects: initiate them at most once inside the callback.
// Any other returned outcome certifies producer completion, including failure.
// Panics leave completion unknown; Close retains PanicError diagnostics and
// ErrJoinPending until a later attempt certifies completion. A nonnil callback
// transfers ownership even
// when startup fails or returns an invalid channel: Open returns a nonnil stream
// alongside the error, and the caller must Close it with a separate cleanup budget.
// Arc never closes the borrowed channel. Closing the channel means normal
// completion; producer failures should use FromProducer.
type ChannelFactory[T any] func(context.Context) (<-chan T, func(context.Context) error, error)

type channelSource[T any] struct{ factory ChannelFactory[T] }
type channelStream[T any] struct {
	ctx      context.Context
	cancel   context.CancelFunc
	values   <-chan T
	cleanup  func(context.Context) error
	gate     chan struct{}
	closed   bool // guarded by gate
	closeErr error
	consumer consumer
}

// FromChannelFactory constructs a lazy source with explicit producer cleanup.
func FromChannelFactory[T any](factory ChannelFactory[T]) Source[T] {
	return channelSource[T]{factory: factory}
}
func (p channelSource[T]) Open(ctx context.Context) (Stream[T], error) {
	if ctx == nil || p.factory == nil {
		return nil, ErrInvalidOptions
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	work, cancel := context.WithCancel(ctx)
	values, cleanup, err := p.factory(work)
	err = errors.Join(err, work.Err())
	if cleanup == nil {
		cancel()
		if err != nil {
			return nil, err
		}
		return nil, ErrInvalidOptions
	}
	stream := &channelStream[T]{ctx: work, cancel: cancel, values: values, cleanup: cleanup, gate: make(chan struct{}, 1)}
	if values == nil {
		err = errors.Join(err, ErrInvalidOptions)
	}
	if err != nil {
		cancel() // Stop startup work, but retain its handle until cleanup joins.
	}
	return stream, err
}
func (s *channelStream[T]) Next(ctx context.Context) (T, error) {
	if ctx == nil {
		var zero T
		return zero, ErrInvalidOptions
	}
	return consumeNext(ctx, &s.consumer, s.next)
}

func (s *channelStream[T]) next(ctx context.Context) (T, error) {
	var zero T
	if err := s.ctx.Err(); err != nil {
		return zero, err
	}
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-s.ctx.Done():
		return zero, s.ctx.Err()
	case value, ok := <-s.values:
		if !ok {
			return zero, io.EOF
		}
		return value, nil
	}
}
func (s *channelStream[T]) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalidOptions
	}
	active := s.consumer.stop()
	s.cancel()
	if err := acquire(ctx, s.gate); err != nil {
		return err
	}
	defer func() { <-s.gate }()
	if err, pending := s.finishCleanup(ctx); pending {
		return err
	}
	return errors.Join(s.closeErr, join(ctx, active))
}

// finishCleanup runs with the gate held and reports whether cleanup is still pending.
func (s *channelStream[T]) finishCleanup(ctx context.Context) (error, bool) {
	if s.closed {
		return nil, false
	}
	returned := false
	err := boundary.Call(ctx, func(ctx context.Context) error {
		err := s.cleanup(ctx)
		returned = true
		return err
	})
	if !returned {
		// A recovered panic is not evidence that the producer joined. Keep
		// its diagnostic, but not this attempt's provisional wait errors.
		var diagnostic *execution.PanicError
		if errors.As(err, &diagnostic) {
			s.closeErr = errors.Join(s.closeErr, diagnostic)
		}
		return errors.Join(ErrJoinPending, s.closeErr, err), true
	}
	if cleanupPending(err) {
		return errors.Join(ErrJoinPending, s.closeErr, err), true
	}
	s.closeErr = errors.Join(s.closeErr, err)
	s.closed = true
	return nil, false
}

func cleanupPending(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrJoinPending)
}

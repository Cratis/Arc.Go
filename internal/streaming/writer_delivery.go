// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package streaming

import (
	"context"
	"slices"
)

type deliveryKind uint8

const (
	frameDelivery deliveryKind = iota
	terminalDelivery
	fenceDelivery
)

func (w *Writer) deliver(ctx context.Context, frame []byte, owner *Operation, kind deliveryKind) error {
	if ctx == nil {
		return ErrControl
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !w.owns(owner) {
		return ErrObsolete
	}
	if int64(len(frame)) > w.options.MaxFrameBytes {
		return ErrFrameCapacity
	}
	job := &outboundJob{ctx: ctx, owner: owner, terminal: kind == terminalDelivery, fence: kind == fenceDelivery, ack: make(chan error, 1)}
	return w.deliverJob(job, frame)
}

func (w *Writer) deliverJob(job *outboundJob, frame []byte) error {
	w.mu.Lock()
	if w.closing || w.ctx.Err() != nil {
		w.mu.Unlock()
		return ErrWriterClosed
	}
	if w.outstanding >= w.options.MaxJobs {
		w.mu.Unlock()
		w.stop(ErrWriterCapacity)
		return ErrWriterCapacity
	}
	var err error
	job.local, err = w.budget.Acquire(int64(len(frame)))
	if err == nil && w.options.Application != nil {
		job.global, err = w.options.Application.Acquire(int64(len(frame)))
	}
	if err != nil {
		job.local.Release()
		w.mu.Unlock()
		w.stop(err)
		return err
	}
	// Copy only after both byte budgets and job admission have succeeded.
	job.frame = slices.Clone(frame)
	w.jobs = append(w.jobs, job)
	w.outstanding++
	w.mu.Unlock()
	w.notifyWork()
	return w.awaitDelivery(job)
}

func (w *Writer) notifyWork() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Writer) awaitDelivery(job *outboundJob) error {
	// Successful terminal retirement itself cancels the owner. Its waiter must
	// observe the actual acknowledgement, not mistake that cancellation for a
	// failed terminal write. Pre-write cancellation is still rejected in Run.
	var canceled <-chan struct{}
	if !job.terminal {
		canceled = job.ctx.Done()
	}
	select {
	case err := <-job.ack:
		return err
	case <-canceled:
		return job.ctx.Err()
	case <-w.ctx.Done():
		// Cancellation cannot assert write success. Run still owns reservations
		// until the actual callback has joined, even when callers stop waiting.
		select {
		case err := <-job.ack:
			return err
		default:
			return ErrWriterClosed
		}
	}
}

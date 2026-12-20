// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands

import (
	"context"
	"errors"
	"time"

	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/serialization"
)

type operationJournal struct {
	planned           []operationCall
	outcomes          []OperationOutcome
	original          Result[NoResponse]
	cause             error
	source            OperationFailureSource
	failedIndex       int
	failed, recovered bool
	summary           RecoverySummary
}

func (f *frame) captureOperationFailure() {
	journal := f.operations
	if journal == nil || journal.failed {
		return
	}
	if f.result.IsSuccess() {
		return
	}
	journal.failed = true
	journal.original = NewResult(f.result.Details(), serialization.Optional[NoResponse]{})
	journal.cause, journal.source = f.err, f.operationPhase
	if f.operationFailedByCancellation() {
		journal.source = FailureCancellation
	}
}

func (f *frame) operationFailedByCancellation() bool {
	if f.operationPhase == FailureScopeCompletion && f.ctx.Err() == nil {
		return false
	}
	return errors.Is(f.err, context.Canceled) || errors.Is(f.err, context.DeadlineExceeded)
}

func (f *frame) recoverOperations() {
	journal := f.operations
	if journal == nil || journal.recovered {
		return
	}
	journal.recovered = true // Disposal/join resumption never reenters recovery.
	f.captureOperationFailure()
	requires := journal.failed && len(journal.outcomes) != 0
	report := f.completionReport()
	var status RecoveryStatus
	switch {
	case !requires:
		status = RecoveryNotNeeded
	case report.Disposition == NoPersistedWork, report.Disposition == NotCommitted:
		cleanup, cancel, err := f.operationCleanupContext()
		if cancel != nil {
			defer cancel()
		}
		status = f.compensateOperations(cleanup, err, report)
	default:
		status = journal.suppressCompensation(report.Disposition)
	}
	journal.summarizeRecovery(status, requires)
	// Release borrowed declarations/dependencies after joined recovery. Backend
	// snapshots contain only types, counts and error observations.
	journal.planned = nil
}

func (f *frame) operationCleanupContext() (context.Context, context.CancelFunc, error) {
	timeout := f.pipeline.options.Operations.CompensationTimeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	// Preserve principal/tenant PRESENCE and receipt/correlation metadata,
	// but acquire a fresh budget after ordinary and terminal completion.
	return boundary.CleanupContext(f.ctx, timeout)
}

func (journal *operationJournal) suppressCompensation(disposition CommitDisposition) RecoveryStatus {
	for index := range journal.outcomes {
		journal.outcomes[index].Compensation = CompensationSuppressed
	}
	if disposition == Committed {
		return RecoverySuppressed
	}
	return RecoveryIndeterminate
}

func (f *frame) compensateOperations(cleanup context.Context, cleanupErr error, report CompletionReport) RecoveryStatus {
	journal := f.operations
	for index := len(journal.outcomes) - 1; index >= 0; index-- {
		f.compensateOperation(cleanup, cleanupErr, &journal.outcomes[index], report)
	}
	return journal.compensationStatus()
}

func (f *frame) compensateOperation(cleanup context.Context, cleanupErr error, outcome *OperationOutcome, report CompletionReport) {
	journal := f.operations
	call := journal.planned[outcome.InvocationIndex]
	if call.compensate == nil {
		outcome.Compensation = CompensationNotAvailable
		return
	}
	if cleanupErr != nil || cleanup.Err() != nil {
		outcome.Compensation = CompensationBudgetExpired
		return
	}
	failure := OperationFailure{
		InvocationIndex:     outcome.InvocationIndex,
		InvocationCompleted: outcome.ExecutionCompleted,
		IsFailingInvocation: journal.failedIndex == outcome.InvocationIndex,
		Source:              journal.source,
		Completion:          report,
		Original:            journal.original,
		Cause:               journal.cause,
	}
	recoveryErr := f.callWith(cleanup, func(ctx context.Context, _ *Invocation) error { return call.compensate(ctx, failure) })
	outcome.Compensation = CompensationCompleted
	if recoveryErr != nil {
		outcome.Compensation, outcome.CompensationFailure = CompensationFailed, recoveryErr
	}
}

func (journal *operationJournal) compensationStatus() RecoveryStatus {
	for _, outcome := range journal.outcomes {
		if outcome.Compensation != CompensationCompleted {
			return RecoveryIncomplete
		}
	}
	return RecoveryCompleted
}

func (journal *operationJournal) summarizeRecovery(status RecoveryStatus, requires bool) {
	journal.summary = RecoverySummary{Status: status, StartedCount: len(journal.outcomes)}
	for _, outcome := range journal.outcomes {
		if outcome.ExecutionCompleted {
			journal.summary.CompletedCount++
		}
		switch outcome.Compensation {
		case CompensationCompleted:
			journal.summary.CompensatedCount++
		case CompensationFailed:
			journal.summary.FailedCompensationCount++
		}
	}
	if requires {
		journal.summary.UncompensatedCount = len(journal.outcomes) - journal.summary.CompensatedCount
	}
}

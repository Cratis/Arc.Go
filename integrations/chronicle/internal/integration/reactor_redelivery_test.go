//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package integration_test

import (
	"slices"
	"testing"

	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/observation"
)

func TestReactorCommandRedeliveryRetainsCommitsAndWaitsForCompletion(t *testing.T) {
	f := startRedeliveryFixture(t)
	f.appendRequest()
	awaitRedeliveryGate(t, f.ctx, f.state, 1)
	f.assertNotAcknowledged()
	f.assertHistoryLength(2, "prefix must commit before the later command completes")
	f.fail()
	f.awaitFailedPartition()
	f.assertSuffixHeldBeforeRecovery()
	f.retryPartition()
	awaitRedeliveryGate(t, f.ctx, f.state, 2)
	f.assertNotAcknowledged()
	f.assertRedeliveryReranPrefix()
	f.assertHistoryLength(3, "earlier committed prefix must remain and repeat without framework deduplication")
	f.recoverDelivery()
	f.awaitRecovered()
	f.join()
	f.assertCompleted()
}

func (f *redeliveryFixture) assertSuffixHeldBeforeRecovery() {
	f.t.Helper()
	calls, applied := f.state.snapshot()
	if slices.ContainsFunc(calls, func(call redeliveryCommand) bool { return call.Step == "suffix" }) {
		f.t.Fatal("command after rejection ran before recovery")
	}
	if applied != 1 {
		f.t.Fatalf("application effect count = %d, want 1", applied)
	}
}

// retryPartition is the single explicit recovery mutation; it targets only
// this test's unique store. Accepted recovery is not completion; the later
// gate and snapshots prove it.
func (f *redeliveryFixture) retryPartition() {
	f.t.Helper()
	outcome, err := f.store.Observers().RetryPartition(f.ctx, redeliveryObserver, events.EventLog, redeliverySource)
	require(f.t, err)
	// Kernel 19.240 accepts recovery as a job; earlier kernels start it directly.
	started := outcome == observation.RecoveryStarted || outcome == observation.RecoveryAccepted
	if !started {
		f.t.Fatal("recovery refused", outcome)
	}
}

func (f *redeliveryFixture) assertRedeliveryReranPrefix() {
	f.t.Helper()
	calls, applied := f.state.snapshot()
	rerunOnce := len(calls) == 6 && applied == 1
	if !rerunOnce {
		f.t.Fatalf("redelivery must rerun prefix/idempotent/gate, applying the app effect once: calls=%d effects=%d", len(calls), applied)
	}
	for index := range 3 {
		if calls[index].Delivery != calls[index+3].Delivery {
			f.t.Fatal("redelivery changed structured delivery identity")
		}
	}
}

// awaitRecovered waits for recovery to complete. Kernel 19.29.4 MongoDB
// storage deletes resolved failure records. Their absence alone is not
// completion evidence; also require progress and output.
func (f *redeliveryFixture) awaitRecovered() {
	f.t.Helper()
	awaitRedeliveryState(f.t, f.ctx, "recovered failure removed", func() bool {
		return len(f.failedPartitions()) == 0
	})
	awaitRedeliveryState(f.t, f.ctx, "observer acknowledged recovered input", func() bool {
		info := f.observer()
		return info != nil && info.LastHandled() != events.Unavailable && info.LastHandled() >= *f.request.Position
	})
}

func (f *redeliveryFixture) assertCompleted() {
	t := f.t
	t.Helper()
	if f.state.opened.Load() < 2 {
		t.Fatal("original and recovered deliveries did not open reactor resources")
	}
	records := f.history(redeliveryNamespace)
	steps := committedSteps(t, records, redeliveryCoordinates{
		store: f.storeName, namespace: redeliveryNamespace, source: redeliverySource, correlationID: f.request.CorrelationID,
	})
	if other := f.history("Default"); len(other) != 0 {
		t.Fatal("reactor command escaped its tenant namespace", other)
	}
	if len(records) == 6 {
		redeliveredAfterRecovery(t, steps, f.state)
		return
	}
	f.assertSuffixCommittedOnce(records, steps)
}

func (f *redeliveryFixture) assertSuffixCommittedOnce(records []events.Appended, steps []string) {
	t := f.t
	t.Helper()
	if len(records) != 4 {
		t.Fatalf("history count = %d, want request, prefix, prefix, suffix", len(records))
	}
	if !slices.Equal(steps, []string{"prefix", "prefix", "suffix"}) {
		t.Fatal("unexpected committed command order", steps)
	}
	calls, applied := f.state.snapshot()
	suffixLast := len(calls) == 7 && calls[6].Step == "suffix" && applied == 1
	if !suffixLast {
		t.Fatalf("unexpected final commands/effects: %+v / %d", calls, applied)
	}
}

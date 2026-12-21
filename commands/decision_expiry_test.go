// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
)

func TestDecisionIssuedReadRechecksProviderAndCurrentInvocation(t *testing.T) {
	f := decisionFrameForTest(t, false)
	var acquired, enrolled atomic.Int32
	target, source := decisionSourceForTest(&acquired, &enrolled)
	stale := errors.New("stale provider evidence")
	var invalid atomic.Bool
	source.check = func(context.Context, any) error {
		if invalid.Load() {
			return stale
		}
		return nil
	}
	callDecisionFrame(t, f, func(ctx context.Context, inv *Invocation) error {
		read, err := ReadDecision(ctx, inv, target, source)
		if err != nil {
			return err
		}
		changed := identity.WithPrincipal(ctx, identity.System())
		if err := VerifyDecision(changed, inv, read); !errors.Is(err, execution.ErrIdentityChanged) {
			t.Fatalf("foreign principal accepted: %v", err)
		}
		invalid.Store(true)
		if err := VerifyDecision(ctx, inv, read); !errors.Is(err, stale) {
			t.Fatalf("provided stale evidence accepted: %v", err)
		}
		if read, err := ReadDecision(ctx, inv, target, source); read != nil || !errors.Is(err, stale) {
			t.Fatalf("cached stale evidence accepted: %v, %v", read, err)
		}
		return nil
	})
	assertStaleDecisionWasNotReacquired(t, &acquired, &enrolled)
}

func TestDecisionLateAcquisitionCannotEnrollOrIssueAfterCallbackExpiry(t *testing.T) {
	f := decisionFrameForTest(t, false)
	var acquired, enrolled atomic.Int32
	target, source := decisionSourceForTest(&acquired, &enrolled)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	source.acquire = func(context.Context) (any, error) {
		acquired.Add(1)
		close(entered)
		<-release
		return new(int), nil
	}
	callDecisionFrame(t, f, func(ctx context.Context, inv *Invocation) error {
		go func() {
			read, err := ReadDecision(ctx, inv, target, source)
			if read != nil {
				t.Error("late acquisition issued a read")
			}
			done <- err
		}()
		<-entered
		return nil // deliberately violates callback ownership; test joins below
	})
	close(release)
	if err := <-done; err == nil {
		t.Fatal("expired callback accepted")
	}
	if acquired.Load() != 1 || enrolled.Load() != 0 {
		t.Fatal("late acquisition enrolled after expiry")
	}
}

func TestDecisionExpiredProviderCallbackCannotReachNextStage(t *testing.T) {
	for _, stage := range []string{"admission", "acquisition", "acquisition-check", "enrollment-check", "cached-check"} {
		t.Run(stage, func(t *testing.T) {
			f := decisionFrameForTest(t, false)
			var acquired, enrolled atomic.Int32
			target, source := decisionSourceForTest(&acquired, &enrolled)
			entered, release := make(chan struct{}), make(chan struct{})
			type result struct {
				read *DecisionRead
				err  error
			}
			done := make(chan result, 1)
			var checked atomic.Int32
			block := func() {
				close(entered)
				<-release
			}
			installDecisionAdmissionAndAcquisitionStop(&source, stage, &acquired, block)
			source.check = stopAtDecisionCheck(&checked, block, func(n int32) bool {
				return initialDecisionCheckMatches(stage, n) || (stage == "cached-check" && n == 3)
			})
			callDecisionFrame(t, f, func(ctx context.Context, inv *Invocation) error {
				if stage == "cached-check" {
					if _, err := ReadDecision(ctx, inv, target, source); err != nil {
						return err
					}
				}
				go func() {
					read, err := ReadDecision(ctx, inv, target, source)
					done <- result{read: read, err: err}
				}()
				<-entered
				return nil // expire this callback before the provider returns; joined below
			})
			close(release)
			got := <-done
			// Execution() no longer supplies a view after expiry; withState may
			// instead observe the retained view's closed callback directly.
			closed := errors.Is(got.err, ErrExecutionClosed) || errors.Is(got.err, ErrNoContext)
			switch {
			case got.read != nil, !closed, !errors.Is(got.err, ErrDecisionRead):
				t.Fatalf("expired read = %v, %v", got.read, got.err)
			}
			assertDecisionCallsAfterExpiry(t, stage, decisionStageCounters{acquired: &acquired, checked: &checked, enrolled: &enrolled})
		})
	}
}

func TestDecisionMidCallbackCancellationCannotReachNextStage(t *testing.T) {
	for _, stage := range []string{"admission", "acquisition", "acquisition-check", "enrollment-check"} {
		t.Run(stage, func(t *testing.T) {
			f := decisionFrameForTest(t, false)
			var acquired, enrolled atomic.Int32
			target, source := decisionSourceForTest(&acquired, &enrolled)
			var checked atomic.Int32
			callDecisionFrame(t, f, func(ctx context.Context, inv *Invocation) error {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				installDecisionAdmissionAndAcquisitionStop(&source, stage, &acquired, cancel)
				source.check = stopAtDecisionCheck(&checked, cancel, func(n int32) bool {
					return initialDecisionCheckMatches(stage, n)
				})
				read, err := ReadDecision(ctx, inv, target, source)
				switch {
				case read != nil, !errors.Is(err, context.Canceled), !errors.Is(err, ErrDecisionRead):
					t.Fatalf("canceled read = %v, %v", read, err)
				}
				return nil
			})
			assertDecisionCallsAfterCancellation(t, stage, decisionStageCounters{acquired: &acquired, checked: &checked, enrolled: &enrolled})
		})
	}
}

func TestDecisionCachedReadReenrollsAgainstCurrentOwner(t *testing.T) {
	f := decisionFrameForTest(t, false)
	var acquired, enrolled atomic.Int32
	target, source := decisionSourceForTest(&acquired, &enrolled)
	ownerMismatch := errors.New("another completion owner")
	callDecisionFrame(t, f, func(ctx context.Context, inv *Invocation) error {
		if _, err := ReadDecision(ctx, inv, target, source); err != nil {
			return err
		}
		otherSource := source
		otherSource.enroll = func(context.Context, any) error { return ownerMismatch }
		read, err := ReadDecision(ctx, inv, target, otherSource)
		if read != nil || !errors.Is(err, ownerMismatch) {
			t.Fatalf("cached read bypassed current owner: %v, %v", read, err)
		}
		return nil
	})
	if acquired.Load() != 1 || enrolled.Load() != 1 {
		t.Fatal("unexpected provider calls")
	}
}

func assertStaleDecisionWasNotReacquired(t *testing.T, acquired, enrolled *atomic.Int32) {
	t.Helper()
	if acquired.Load() != 1 || enrolled.Load() != 1 {
		t.Fatal("stale read reacquired or enrolled")
	}
}

type decisionStageCounters struct {
	acquired, checked, enrolled *atomic.Int32
}

func installDecisionAdmissionAndAcquisitionStop(source *testDecisionSource, stage string, acquired *atomic.Int32, stop func()) {
	source.admit = func(context.Context) error {
		if stage == "admission" {
			stop()
		}
		return nil
	}
	source.acquire = func(context.Context) (any, error) {
		acquired.Add(1)
		if stage == "acquisition" {
			stop()
		}
		return new(int), nil
	}
}

func assertDecisionCallsAfterExpiry(t *testing.T, stage string, calls decisionStageCounters) {
	t.Helper()
	wantAcquired, wantChecked := expectedInitialDecisionCalls(stage)
	wantEnrolled := int32(0)
	if stage == "cached-check" {
		wantChecked, wantEnrolled = 3, 1 // only the earlier, live read enrolled
	}
	switch {
	case calls.acquired.Load() != wantAcquired, calls.checked.Load() != wantChecked, calls.enrolled.Load() != wantEnrolled:
		t.Fatalf("callbacks after expiry: acquired=%d, checked=%d, enrolled=%d; want %d, %d, %d",
			calls.acquired.Load(), calls.checked.Load(), calls.enrolled.Load(), wantAcquired, wantChecked, wantEnrolled)
	}
}

func assertDecisionCallsAfterCancellation(t *testing.T, stage string, calls decisionStageCounters) {
	t.Helper()
	wantAcquired, wantChecked := expectedInitialDecisionCalls(stage)
	switch {
	case calls.acquired.Load() != wantAcquired, calls.checked.Load() != wantChecked, calls.enrolled.Load() != 0:
		t.Fatalf("callbacks after cancellation: acquired=%d, checked=%d, enrolled=%d; want %d, %d, 0",
			calls.acquired.Load(), calls.checked.Load(), calls.enrolled.Load(), wantAcquired, wantChecked)
	}
}

func stopAtDecisionCheck(checked *atomic.Int32, stop func(), matches func(int32) bool) func(context.Context, any) error {
	return func(context.Context, any) error {
		n := checked.Add(1)
		if matches(n) {
			stop()
		}
		return nil
	}
}

func initialDecisionCheckMatches(stage string, n int32) bool {
	if stage == "acquisition-check" && n == 1 {
		return true
	}
	return stage == "enrollment-check" && n == 2
}

func expectedInitialDecisionCalls(stage string) (acquired, checked int32) {
	switch stage {
	case "admission":
		return 0, 0
	case "acquisition-check":
		return 1, 1
	case "enrollment-check":
		return 1, 2
	default:
		return 1, 0
	}
}

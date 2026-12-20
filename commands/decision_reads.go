// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands

import (
	"context"
	"errors"
	"reflect"

	boundary "github.com/cratis/arc.go/internal/pipeline"
)

// ErrDecisionRead identifies a refused decision read: an inadmissible profile,
// an uncertified provider, a failed provider stage, or a read that was not issued
// to the current invocation. The original cause is retained for errors.Is/As.
// It is always an infrastructure failure, never an advisory validation finding,
// so no allowed validation severity can turn a refused read into success.
var ErrDecisionRead = errors.New("arc: decision read refused")

// DecisionTarget identifies one read. Every field takes part in the invocation
// cache key, so the same model and key from another provider, store or namespace
// is a separate read. All fields are required.
type DecisionTarget struct {
	// Provider must be certified with Registry.AddDecisionProvider.
	Provider *DecisionProvider
	// Model is the read-model type.
	Model reflect.Type
	// Store, Namespace and Key select the instance within the provider.
	Store, Namespace, Key string
}

// DecisionSource is the provider-neutral seam a decision-read provider supplies
// for one target. Arc calls the stages in order, re-checking callback and
// security continuity between them, and never holds a lock while calling them.
// A stage that panics is converted to an error.
//
// Admit refuses unsupported models (for example reducer-backed ones) before any
// acquisition. Acquire returns the provider's opaque read evidence; it must not
// be nil and must not be manufactured by the application. Check re-validates that
// evidence (lifetime, target) on every issue and verification. Enroll registers
// the evidence with the provider's current completion owner so a competing write
// rejects the whole batch; Arc calls it for every protected issue, including
// cached ones, and never in validation-only execution.
type DecisionSource interface {
	Admit(context.Context) error
	Acquire(context.Context) (any, error)
	Check(context.Context, any) error
	Enroll(context.Context, any) error
}

// DecisionEvidence is implemented by values that carry issued decision reads. A
// protected command's Provide payload that implements it is verified before
// Handle runs; *DecisionRead implements it. Arc does not inspect other payload
// shapes, so a provider-typed decision value should implement this interface. A protected
// command's evidence must carry at least one issued read. An unmarked or
// unprotected command may return evidence that carries no reads as an advisory
// snapshot; any read it does carry is refused, because it was never issued.
type DecisionEvidence interface{ DecisionReads() []*DecisionRead }

// DecisionRead is an issued read. Only ReadDecision issues one; a zero or copied
// value is never accepted. It is borrowed, invocation-owned evidence: verify it
// with VerifyDecision before relying on it in another callback.
type DecisionRead struct {
	issue *issuedRead
}

// Value returns the provider's opaque evidence. It is not a proof by itself.
func (r *DecisionRead) Value() any {
	if r == nil || r.issue == nil {
		return nil
	}
	return r.issue.value
}

// DecisionReads implements DecisionEvidence. A nil read yields one nil entry,
// which verification refuses.
func (r *DecisionRead) DecisionReads() []*DecisionRead { return []*DecisionRead{r} }

// issuedRead is the immutable issuance record for one handle. Verification uses
// it instead of the handle's own fields, which application code can overwrite by
// copying another DecisionRead over the handle.
type issuedRead struct {
	value any
	check func(context.Context, any) error
}

// ReadDecision issues a decision read for target within a protected command's
// invocation. It refuses, before any provider stage, an unmarked or unprotected
// command, an uncertified provider or a missing completion owner.
//
// One acquisition is shared per command frame and target, including concurrent
// callers; the first caller's context owns it and canceled waiters do not cancel
// it. Results, including failures, are cached for the frame and never retried.
// Every call re-checks the evidence and, outside validation-only execution,
// re-enrolls it with source's current owner. Validation-only execution uses a
// separate cache and never enrolls. Every failure wraps ErrDecisionRead.
func ReadDecision(ctx context.Context, inv *Invocation, target DecisionTarget, source DecisionSource) (read *DecisionRead, err error) {
	defer func() { err = decisionFailure(err) }()
	if !validDecisionTarget(target) || nilValue(source) {
		return nil, ErrInvalidRegistration
	}
	key := decisionTarget{provider: target.Provider, model: target.Model, store: target.Store, namespace: target.Namespace, key: target.Key}
	pending, state, first, err := prepareDecisionRead(ctx, inv, key)
	if err != nil {
		return nil, err
	}
	if first {
		pending.acquire(ctx, inv, state, source)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pending.done:
	}
	if pending.err != nil {
		return nil, pending.err
	}
	return pending.issueRead(ctx, inv, state, source)
}

func validDecisionTarget(target DecisionTarget) bool {
	if target.Provider == nil || target.Model == nil {
		return false
	}
	if target.Store == "" || target.Namespace == "" {
		return false
	}
	return target.Key != ""
}

func (p *decisionPending) issueRead(ctx context.Context, inv *Invocation, state *decisionReads, source DecisionSource) (*DecisionRead, error) {
	if err := inv.Execution().Check(ctx); err != nil {
		return nil, err
	}
	read, issue := p.read, p.issue
	if read == nil || issue == nil {
		return nil, ErrDecisionRead
	}
	if read.issue != issue {
		return nil, ErrDecisionRead
	}
	if err := boundary.Call(ctx, func(ctx context.Context) error {
		return issue.checkAndEnroll(ctx, inv, read, state, source)
	}); err != nil {
		return nil, err
	}
	if err := state.recordIssue(ctx, inv, read, issue); err != nil {
		return nil, err
	}
	return read, nil
}

func (i *issuedRead) checkAndEnroll(ctx context.Context, inv *Invocation, read *DecisionRead, state *decisionReads, source DecisionSource) error {
	if err := i.check(ctx, i.value); err != nil {
		return err
	}
	// Provider checks may outlive the callback or change security continuity.
	// Refuse the next effect even when checking itself reports success.
	if err := inv.Execution().Check(ctx); err != nil {
		return err
	}
	if read.issue != i {
		return ErrDecisionRead
	}
	if state.mode == decisionProtected {
		return source.Enroll(ctx, i.value)
	}
	return nil
}

func (s *decisionReads) recordIssue(ctx context.Context, inv *Invocation, read *DecisionRead, issue *issuedRead) error {
	return withState(ctx, inv, func(e *Execution) error {
		if !s.isCurrent(e) || read.issue != issue {
			return ErrDecisionRead
		}
		s.issued[read] = issue
		return nil
	})
}

// VerifyDecision refuses a nil, zero, foreign or expired read: one not issued to
// this command frame, issued to another command or a validation-only run, or
// whose evidence the provider no longer accepts. It re-checks callback and
// security continuity before and after the provider check. Checking only a
// provider token's type or progress does not prove provenance. Every failure
// wraps ErrDecisionRead.
func VerifyDecision(ctx context.Context, inv *Invocation, read *DecisionRead) (err error) {
	defer func() { err = decisionFailure(err) }()
	var issue *issuedRead
	verify := func(e *Execution) error {
		state, err := currentDecisionReads(e)
		if err != nil || read == nil {
			return ErrDecisionRead
		}
		recorded, issued := state.issued[read]
		if !issued || read.issue != recorded {
			return ErrDecisionRead
		}
		issue = recorded
		return nil
	}
	if err := withState(ctx, inv, verify); err != nil {
		return err
	}
	if err := boundary.Call(ctx, func(ctx context.Context) error { return issue.check(ctx, issue.value) }); err != nil {
		return err
	}
	return withState(ctx, inv, verify)
}

// verifyProvided verifies every read carried by a Provide payload before Handle,
// for every profile: an unmarked command has no issued reads, so any carried read
// is refused. A protected command must carry at least one read; unmarked and
// unprotected commands may return read-less DecisionEvidence as an advisory
// snapshot. Payloads that carry no DecisionEvidence are not inspected.
func (f *frame) verifyProvided(payload any, payloadEvidence bool) error {
	if payload == nil && payloadEvidence {
		if f.registration.decisions == DecisionsProtected {
			return decisionFailure(ErrDecisionRead)
		}
	}
	evidence, ok := payload.(DecisionEvidence)
	if !ok {
		return nil
	}
	return f.call(func(ctx context.Context, inv *Invocation) error {
		return f.verifyDecisionEvidence(ctx, inv, evidence)
	})
}

func (f *frame) verifyDecisionEvidence(ctx context.Context, inv *Invocation, evidence DecisionEvidence) error {
	if nilValue(evidence) {
		return decisionFailure(ErrDecisionRead)
	}
	reads := evidence.DecisionReads()
	if len(reads) == 0 && f.registration.decisions == DecisionsProtected {
		return decisionFailure(ErrDecisionRead)
	}
	// For unmarked or unprotected commands, evidence without reads is advisory.
	// Any read supplied by such a command still fails verification.
	for _, read := range reads {
		if err := VerifyDecision(ctx, inv, read); err != nil {
			return err
		}
	}
	return nil
}

// decisionFailure retains the original cause for errors.Is/As but always adds an
// infrastructure branch, so an allowed validation severity cannot turn a refused
// read into success.
func decisionFailure(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrDecisionRead) && len(boundary.Classify(err).Exceptions) > 0 {
		return err
	}
	return errors.Join(ErrDecisionRead, err)
}

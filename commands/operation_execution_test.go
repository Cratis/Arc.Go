// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/execution"
)

type operationProbe struct {
	calls    []string
	failures []commands.OperationFailure
	forward  func(context.Context, string) error
	reverse  func(context.Context, string, commands.OperationFailure) error
	closed   bool
	closeErr error
}

func (p *operationProbe) Close(context.Context) error {
	p.closed = true
	p.calls = append(p.calls, "dispose")
	return p.closeErr
}

type namedOperation struct{ Name string }

func (namedOperation) CommandOperation() {}
func (o namedOperation) Execute(ctx context.Context, p *operationProbe) error {
	if p.closed {
		return errors.New("dependency disposed before execution")
	}
	p.calls = append(p.calls, "execute:"+o.Name)
	if p.forward != nil {
		return p.forward(ctx, o.Name)
	}
	return nil
}
func (o namedOperation) Compensate(ctx context.Context, p *operationProbe, failure commands.OperationFailure) error {
	if p.closed {
		return errors.New("dependency disposed before recovery")
	}
	p.calls = append(p.calls, "compensate:"+o.Name)
	p.failures = append(p.failures, failure)
	if p.reverse != nil {
		return p.reverse(ctx, o.Name, failure)
	}
	return nil
}

type irreversibleOperation struct{ Name string }

func (irreversibleOperation) CommandOperation() {}
func (o irreversibleOperation) Execute(ctx context.Context, p *operationProbe) error {
	return namedOperation(o).Execute(ctx, p)
}

type operationBatchCommand struct{ Batch commands.Operations }

func (c operationBatchCommand) Handle(context.Context) (commands.Operations, error) {
	return c.Batch, nil
}

type operationOutcomeCommand struct{}
type ordinaryOperationChild struct{}

func operationBatch(t *testing.T, values ...commands.Operation) commands.Operations {
	t.Helper()
	batch, err := commands.NewOperations(values...)
	must(t, err)
	return batch
}
func registerOperations(t *testing.T, r *commands.Registry, p *operationProbe) {
	t.Helper()
	factory := func(context.Context, *execution.Scope) (*operationProbe, error) { return p, nil }
	registerNamedOperationProbe(t, r, factory)
	must(t, commands.RegisterOperation[irreversibleOperation](r, factory))
	registerOperationBatchCommand(t, r)
}
func registerNamedOperationProbe(t *testing.T, r *commands.Registry, factory func(context.Context, *execution.Scope) (*operationProbe, error)) {
	must(t, commands.RegisterOperation[namedOperation](r, factory))
}

func registerOperationBatchCommand(t *testing.T, r *commands.Registry) {
	t.Helper()
	must(t, commands.Register[operationBatchCommand](r, commands.Handle(operationBatchCommand.Handle)))
}

func assertOperationCalls(t *testing.T, p *operationProbe, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(p.calls, want) {
		t.Fatalf("calls = %v, want %v", p.calls, want)
	}
}
func operationSummary(t *testing.T, result commands.Result[any], status commands.RecoveryStatus, started, completed, compensated int) {
	t.Helper()
	summary, present := result.Recovery()
	switch {
	case !present, summary.Status != status, summary.StartedCount != started, summary.CompletedCount != completed, summary.CompensatedCount != compensated:
		t.Fatalf("summary = %+v, present %v", summary, present)
	}
}

type operationScope struct {
	probe    *operationProbe
	name     string
	complete func(commands.Result[any]) (commands.Result[commands.NoResponse], error)
}

func (s *operationScope) Begin(context.Context, *commands.Invocation) error {
	s.probe.calls = append(s.probe.calls, "begin:"+s.name)
	return nil
}
func (s *operationScope) Complete(_ context.Context, _ *commands.Invocation, result commands.Result[any]) (commands.Result[commands.NoResponse], error) {
	s.probe.calls = append(s.probe.calls, "complete:"+s.name)
	if s.complete != nil {
		return s.complete(result)
	}
	return commands.Success(result.Details().CorrelationID), nil
}

type operationTerminal struct {
	probe       *operationProbe
	before      commands.CompletionReport
	observeErr  error
	report      commands.CompletionReport
	completeErr error
	complete    func(context.Context, *commands.Invocation, commands.Result[any]) (commands.CompletionReport, error)
}

func (s *operationTerminal) Begin(context.Context, *commands.Invocation) error {
	s.probe.calls = append(s.probe.calls, "begin:terminal")
	return nil
}
func (s *operationTerminal) ObserveCommit(context.Context, *commands.Invocation) (commands.CompletionReport, error) {
	return s.before, s.observeErr
}
func (s *operationTerminal) Complete(ctx context.Context, inv *commands.Invocation, result commands.Result[any]) (commands.CompletionReport, error) {
	s.probe.calls = append(s.probe.calls, "complete:terminal")
	if s.complete != nil {
		return s.complete(ctx, inv, result)
	}
	return s.report, s.completeErr
}
func addOperationTerminal(t *testing.T, r *commands.Registry, terminal *operationTerminal) {
	t.Helper()
	must(t, r.AddOperationCommitParticipant("terminal", func(context.Context, *execution.Scope) (commands.OperationCommitParticipant, error) {
		return terminal, nil
	}))
}

func TestOperationsExecuteSequentiallyAndRecoverPartialFailingInvocation(t *testing.T) {
	original := errors.New("original:C")
	p := &operationProbe{forward: func(_ context.Context, name string) error {
		if name == "C" {
			return original
		}
		return nil
	}}
	var registry commands.Registry
	registerOperations(t, &registry, p)
	pipeline := build(t, &registry, commands.PipelineOptions{})
	result, err := pipeline.Execute(t.Context(), operationBatchCommand{operationBatch(t, namedOperation{"A"}, namedOperation{"B"}, namedOperation{"C"}, namedOperation{"D"})})
	switch {
	case !errors.Is(err, original), result.IsSuccess():
		t.Fatal(result.Details(), err)
	}
	assertOperationCalls(t, p, "execute:A", "execute:B", "execute:C", "compensate:C", "compensate:B", "compensate:A")
	operationSummary(t, result, commands.RecoveryCompleted, 3, 2, 3)
	if _, present := result.Response(); present {
		t.Fatal("operation response leaked")
	}
	outcomes := result.OperationOutcomes()
	switch {
	case len(outcomes) != 3, outcomes[2].ExecutionCompleted, outcomes[2].OperationType != reflect.TypeFor[namedOperation]():
		t.Fatal(outcomes)
	}
	outcomes[0].ExecutionCompleted = false
	if !result.OperationOutcomes()[0].ExecutionCompleted {
		t.Fatal("observation membership exposed")
	}
	for index, failure := range p.failures {
		switch {
		case failure.InvocationIndex != 2-index, failure.IsFailingInvocation != (index == 0), failure.InvocationCompleted != (index != 0), failure.Source != commands.FailureExecution, !errors.Is(failure.Cause, original), failure.Original.IsSuccess():
			t.Fatalf("failure = %+v", failure)
		}
	}
}

func TestOperationNestingStickyBoundAndOriginalPipeline(t *testing.T) {
	for _, phase := range []string{"prepare", "handle", "execute", "compensate", "ordinary parent"} {
		for _, originalPipeline := range []bool{false, true} {
			t.Run(phase+map[bool]string{false: " bound", true: " original"}[originalPipeline], func(t *testing.T) {
				assertOperationNesting(t, phase, originalPipeline)
			})
		}
	}
}

func assertOperationNesting(t *testing.T, phase string, originalPipeline bool) {
	t.Helper()
	probe := &operationProbe{}
	var registry commands.Registry
	registerOperations(t, &registry, probe)
	childCalls := 0
	must(t, commands.Register[ordinaryOperationChild](&registry, commands.Void(func(ordinaryOperationChild, context.Context) error { childCalls++; return nil })))
	var pipeline commands.Pipeline
	var callbackExecutor commands.Pipeline
	invokeChild := func(ctx context.Context) {
		executor := callbackExecutor
		if originalPipeline {
			executor = pipeline
		}
		_, _ = executor.Execute(ctx, ordinaryOperationChild{})
	}
	forwardFailure := errors.New("original")
	configureNestedOperationCallbacks(probe, phase, invokeChild, forwardFailure)
	registerNestedOperation(t, &registry, phase, func(inv *commands.Invocation) { callbackExecutor = inv.Pipeline() }, invokeChild)
	if phase == "ordinary parent" {
		must(t, commands.Register[Clear](&registry, commands.Invoke(func(ctx context.Context, inv *commands.Invocation, _ Clear) (commands.NoResponse, error) {
			executor := inv.Pipeline()
			if originalPipeline {
				executor = pipeline
			}
			_, _ = executor.Execute(ctx, operationOutcomeCommand{})
			return commands.NoResponse{}, nil
		})))
	}
	pipeline = build(t, &registry, commands.PipelineOptions{})
	var command any = operationOutcomeCommand{}
	if phase == "ordinary parent" {
		command = Clear{}
	}
	result, err := pipeline.Execute(t.Context(), command)
	switch {
	case result.IsSuccess(), err == nil, childCalls != 0:
		t.Fatal(result.Details(), err, childCalls)
	}
	assertNestedOperationRecovery(t, phase, result, nestingOperationOutcome{err: err, forwardFailure: forwardFailure, probe: probe})
}

func configureNestedOperationCallbacks(probe *operationProbe, phase string, invokeChild func(context.Context), forwardFailure error) {
	if phase == "execute" {
		probe.forward = func(ctx context.Context, _ string) error { invokeChild(ctx); return nil }
	}
	if phase == "compensate" {
		probe.forward = func(context.Context, string) error { return forwardFailure }
		probe.reverse = func(ctx context.Context, _ string, _ commands.OperationFailure) error { invokeChild(ctx); return nil }
	}
}

func registerNestedOperation(t *testing.T, registry *commands.Registry, phase string, setExecutor func(*commands.Invocation), invokeChild func(context.Context)) {
	t.Helper()
	// The bundle captures only the joined pipeline capability for this
	// test. Real execution dependencies must not retain expiring views.
	must(t, commands.Register[operationOutcomeCommand](registry, commands.Prepare(func(ctx context.Context, inv *commands.Invocation, _ operationOutcomeCommand) (commands.Preparation[int], error) {
		setExecutor(inv)
		if phase == "prepare" {
			invokeChild(ctx)
		}
		return commands.Provided(1), nil
	}, func(ctx context.Context, inv *commands.Invocation, _ operationOutcomeCommand, _ int) (commands.Operations, error) {
		setExecutor(inv)
		if phase == "handle" {
			invokeChild(ctx)
		}
		return operationBatch(t, namedOperation{"A"}, namedOperation{"B"}), nil
	})))
}

type nestingOperationOutcome struct {
	err, forwardFailure error
	probe               *operationProbe
}

func assertNestedOperationRecovery(t *testing.T, phase string, result commands.Result[any], outcome nestingOperationOutcome) {
	t.Helper()
	if phase == "compensate" {
		switch {
		case !errors.Is(outcome.err, outcome.forwardFailure), errors.Is(outcome.err, commands.ErrInvalidOperation):
			t.Fatal("recovery changed original cause", outcome.err)
		}
		operationSummary(t, result, commands.RecoveryIncomplete, 1, 0, 0)
	} else if phase == "execute" {
		operationSummary(t, result, commands.RecoveryCompleted, 1, 1, 1)
	} else if len(outcome.probe.calls) != 0 {
		t.Fatal(outcome.probe.calls)
	}
}

func TestOperationExplicitCommitGuardIsSticky(t *testing.T) {
	var registry commands.Registry
	must(t, commands.Register[operationOutcomeCommand](&registry, commands.Invoke(func(ctx context.Context, inv *commands.Invocation, _ operationOutcomeCommand) (commands.Operations, error) {
		if !errors.Is(inv.Execution().CheckExplicitCommit(ctx), commands.ErrInvalidOperation) {
			t.Fatal("guard allowed commit")
		}
		return commands.Operations{}, nil
	})))
	result, err := build(t, &registry, commands.PipelineOptions{}).Execute(t.Context(), operationOutcomeCommand{})
	if !operationRejected(result, err) {
		t.Fatal(result.Details(), err)
	}
}

func operationRejected(result commands.Result[any], err error) bool {
	return errors.Is(err, commands.ErrInvalidOperation) && !result.IsSuccess()
}

func TestOperationCommitObservationPreventsExternalEntry(t *testing.T) {
	for _, disposition := range []commands.CommitDisposition{commands.Committed, commands.OutcomeUnknown, commands.MixedCommit} {
		probe := &operationProbe{}
		var registry commands.Registry
		registerOperations(t, &registry, probe)
		terminal := &operationTerminal{probe: probe, before: commands.CompletionReport{Disposition: disposition}, report: commands.CompletionReport{Disposition: disposition}}
		addOperationTerminal(t, &registry, terminal)
		result, err := build(t, &registry, commands.PipelineOptions{}).Execute(t.Context(), operationBatchCommand{operationBatch(t, namedOperation{"A"})})
		if !operationRejected(result, err) {
			t.Fatal(result.Details(), err)
		}
		assertOperationCalls(t, probe, "begin:terminal", "complete:terminal")
		operationSummary(t, result, commands.RecoveryNotNeeded, 0, 0, 0)
	}
}

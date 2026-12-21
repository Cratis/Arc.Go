// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/validation"
)

type recoveryDependencyBundle struct{ Forward, Recovery *operationProbe }
type missingRecoveryOperation struct{ Name string }

func (missingRecoveryOperation) CommandOperation() {}
func (o missingRecoveryOperation) Execute(ctx context.Context, d recoveryDependencyBundle) error {
	return namedOperation(o).Execute(ctx, d.Forward)
}
func (o missingRecoveryOperation) Compensate(ctx context.Context, d recoveryDependencyBundle, failure commands.OperationFailure) error {
	return namedOperation(o).Compensate(ctx, d.Recovery, failure)
}

func TestOperationsRejectMissingCompensationBundleBeforeConsumers(t *testing.T) {
	missing := errors.New("missing compensation dependency")
	for _, malformed := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing dependency", true: "unregistered declaration"}[malformed], func(t *testing.T) {
			probe := &operationProbe{}
			var registry commands.Registry
			factories, consumers := 0, 0
			registerNamedOperationProbe(t, &registry, func(context.Context, *execution.Scope) (*operationProbe, error) { factories++; return probe, nil })
			must(t, commands.RegisterOperation[missingRecoveryOperation](&registry, func(context.Context, *execution.Scope) (recoveryDependencyBundle, error) {
				factories++
				// Resolving the reversal-only service fails: reject the entire bundle.
				return recoveryDependencyBundle{Forward: probe}, missing
			}))
			second := commands.Operation(missingRecoveryOperation{"B"})
			if malformed {
				second = declarationOperation{}
			}
			must(t, commands.Register[operationOutcomeCommand](&registry, commands.Handle(func(operationOutcomeCommand, context.Context) (commands.Outcome[int], error) {
				return commands.Respond(0, namedOperation{"A"}, second, "event"), nil
			}), commands.WithOperations[operationOutcomeCommand]()))
			must(t, registry.AddResponseValueHandler("consumer", func(context.Context, *execution.Scope) (commands.ResponseValueHandler, error) {
				consumers++
				return &operationConsumer{}, nil
			}))
			pipeline := build(t, &registry, commands.PipelineOptions{})
			result, err := pipeline.Execute(t.Context(), operationOutcomeCommand{})
			switch {
			case err == nil, result.IsSuccess(), len(probe.calls) != 0, consumers != 0:
				t.Fatal(result.Details(), err, probe.calls, consumers)
			}
			if malformed && factories != 0 {
				t.Fatal("dependencies resolved before whole declaration validation", factories)
			}
			if !malformed && !errors.Is(err, missing) {
				t.Fatal(err)
			}
			operationSummary(t, result, commands.RecoveryNotNeeded, 0, 0, 0)
		})
	}
}

type operationConsumer struct {
	seen         []any
	fragment     commands.Result[commands.NoResponse]
	fail         bool
	updaterCalls int
}

func (c *operationConsumer) CanHandle(_ commands.CommandContext, value any) bool {
	c.seen = append(c.seen, value)
	return true
}
func (c *operationConsumer) UpdateContext(context.Context, *commands.Invocation, any) error {
	c.updaterCalls++
	return nil
}
func (c *operationConsumer) Handle(_ context.Context, inv *commands.Invocation, value any) (commands.Result[commands.NoResponse], error) {
	c.seen = append(c.seen, value)
	if c.fail {
		return c.fragment, nil
	}
	return commands.Success(inv.CommandContext().CorrelationID()), nil
}

func TestOperationLeavesReservedAndControlSeverityBeforeConsumers(t *testing.T) {
	for _, blocking := range []bool{true, false} {
		t.Run(map[bool]string{true: "blocking", false: "allowed warning"}[blocking], func(t *testing.T) {
			probe, consumer := &operationProbe{}, &operationConsumer{}
			var registry commands.Registry
			registerOperations(t, &registry, probe)
			must(t, registry.AddResponseValueHandler("broad", func(context.Context, *execution.Scope) (commands.ResponseValueHandler, error) { return consumer, nil }))
			must(t, commands.Register[operationOutcomeCommand](&registry, commands.Handle(func(operationOutcomeCommand, context.Context) (commands.Outcome[int], error) {
				return commands.Respond(0, namedOperation{"A"}, validation.Result{Severity: validation.Warning, Message: "finding"}, "event"), nil
			}), commands.WithOperations[operationOutcomeCommand]()))
			pipeline := build(t, &registry, commands.PipelineOptions{})
			severity := validation.Information
			if !blocking {
				severity = validation.Warning
			}
			options := []commands.ExecuteOptions{{AllowedSeverity: &severity}}
			result, err := commands.Execute[int](t.Context(), pipeline, operationOutcomeCommand{}, options...)
			must(t, err)
			if result.IsSuccess() == blocking {
				t.Fatal(result.Details())
			}
			if blocking {
				assertBlockedOperationLeaves(t, result, probe, consumer)
				return
			}
			assertAllowedOperationLeaves(t, result, probe, consumer)
		})
	}
}

func assertBlockedOperationLeaves(t *testing.T, result commands.Result[int], probe *operationProbe, consumer *operationConsumer) {
	t.Helper()
	switch {
	case len(consumer.seen) != 0, consumer.updaterCalls != 0, len(probe.calls) != 0:
		t.Fatal("effects before blocking control", consumer, probe.calls)
	}
	if _, present := result.Response(); present {
		t.Fatal("failed zero response retained")
	}
}

func assertAllowedOperationLeaves(t *testing.T, result commands.Result[int], probe *operationProbe, consumer *operationConsumer) {
	t.Helper()
	assertOperationCalls(t, probe, "execute:A")
	switch value, present := result.Response(); {
	case !present, value != 0:
		t.Fatal(value, present)
	}
	for _, value := range consumer.seen {
		if _, isOperation := value.(commands.Operation); isOperation {
			t.Fatal("broad consumer saw operation")
		}
	}
	if _, present := result.Recovery(); !present {
		t.Fatal("typed execution lost recovery")
	}
}

func TestOperationsConsumerFailedFragmentStopsExecution(t *testing.T) {
	probe := &operationProbe{}
	var registry commands.Registry
	registerOperations(t, &registry, probe)
	consumer := &operationConsumer{fail: true, fragment: commands.WithValidationResults(correlation.ID{}, validation.Result{Severity: validation.Error, Message: "event rejected"})}
	must(t, registry.AddResponseValueHandler("event", func(context.Context, *execution.Scope) (commands.ResponseValueHandler, error) { return consumer, nil }))
	must(t, commands.Register[operationOutcomeCommand](&registry, commands.Handle(func(operationOutcomeCommand, context.Context) (commands.Outcome[int], error) {
		return commands.Respond(0, namedOperation{"A"}, "event", "later event"), nil
	}), commands.WithOperations[operationOutcomeCommand]()))
	result, err := build(t, &registry, commands.PipelineOptions{}).Execute(t.Context(), operationOutcomeCommand{})
	must(t, err)
	switch {
	case result.IsSuccess(), len(probe.calls) != 0:
		t.Fatal(result.Details(), probe.calls)
	}
}

func TestOperationsRejectExplicitOperationResponseAndAmbiguity(t *testing.T) {
	for _, kind := range []string{"operation response", "nested operation response", "two responses", "erased effect without opt in", "raw operation slice"} {
		t.Run(kind, func(t *testing.T) {
			probe := &operationProbe{}
			var registry commands.Registry
			registerOperations(t, &registry, probe)
			handler := commands.Handle(func(operationOutcomeCommand, context.Context) (commands.Outcome[any], error) {
				return rejectedOperationResponse(kind)
			})
			options := []commands.Option[operationOutcomeCommand]{handler}
			if kind != "erased effect without opt in" {
				options = append(options, commands.WithOperations[operationOutcomeCommand]())
			}
			must(t, commands.Register[operationOutcomeCommand](&registry, options...))
			result, err := build(t, &registry, commands.PipelineOptions{}).Execute(t.Context(), operationOutcomeCommand{})
			switch {
			case err == nil, result.IsSuccess(), len(probe.calls) != 0:
				t.Fatal(result.Details(), err, probe.calls)
			}
			if _, present := result.Response(); present {
				t.Fatal("ambiguous response published")
			}
		})
	}
}

func rejectedOperationResponse(kind string) (commands.Outcome[any], error) {
	switch kind {
	case "operation response":
		return commands.Respond[any](namedOperation{"response"}, namedOperation{"A"}), nil
	case "nested operation response":
		return commands.Respond[any](commands.Values[any](namedOperation{"response"}), namedOperation{"A"}), nil
	case "two responses":
		return commands.Values[any](0, "second", namedOperation{"A"}), nil
	case "raw operation slice":
		return commands.Effects[any]([]namedOperation{{"A"}}), nil
	default:
		return commands.Effects[any](namedOperation{"A"}), nil
	}
}

func TestOperationsNilEmptyAndOrdinaryContainerBoundaries(t *testing.T) {
	for _, kind := range []string{"nil concrete", "nil interface", "empty batch", "single", "ordinary DTO collection"} {
		t.Run(kind, func(t *testing.T) {
			probe := &operationProbe{}
			var registry commands.Registry
			must(t, commands.RegisterOperation[*namedOperation](&registry, func(context.Context, *execution.Scope) (*operationProbe, error) { return probe, nil }))
			registerNamedOperationProbe(t, &registry, func(context.Context, *execution.Scope) (*operationProbe, error) { return probe, nil })
			registerOperationContainerBoundary(t, &registry, kind)
			result, err := build(t, &registry, commands.PipelineOptions{}).Execute(t.Context(), operationOutcomeCommand{})
			must(t, err)
			if !result.IsSuccess() {
				t.Fatal(result.Details())
			}
			if kind == "single" {
				assertOperationCalls(t, probe, "execute:A")
				operationSummary(t, result, commands.RecoveryNotNeeded, 1, 1, 0)
			} else if len(probe.calls) != 0 {
				t.Fatal(probe.calls)
			}
			_, present := result.Response()
			if present != (kind == "ordinary DTO collection") {
				t.Fatal("response boundary", present)
			}
		})
	}
}

func registerOperationContainerBoundary(t *testing.T, registry *commands.Registry, kind string) {
	t.Helper()
	switch kind {
	case "nil concrete":
		must(t, commands.Register[operationOutcomeCommand](registry, commands.Handle(func(operationOutcomeCommand, context.Context) (*namedOperation, error) { return nil, nil })))
	case "nil interface":
		must(t, commands.Register[operationOutcomeCommand](registry, commands.Handle(func(operationOutcomeCommand, context.Context) (commands.Operation, error) { return nil, nil })))
	case "empty batch":
		must(t, commands.Register[operationOutcomeCommand](registry, commands.Handle(func(operationOutcomeCommand, context.Context) (commands.Operations, error) {
			return commands.Operations{}, nil
		})))
	case "single":
		must(t, commands.Register[operationOutcomeCommand](registry, commands.Handle(func(operationOutcomeCommand, context.Context) (commands.Operation, error) {
			return namedOperation{"A"}, nil
		})))
	default:
		must(t, commands.Register[operationOutcomeCommand](registry, commands.Handle(func(operationOutcomeCommand, context.Context) ([]any, error) {
			return []any{namedOperation{"hidden"}}, nil
		})))
	}
}

func TestOperationDenyAndValidateNeverActivateStagesOrParticipants(t *testing.T) {
	for _, denied := range []bool{true, false} {
		t.Run(map[bool]string{true: "denied execute", false: "validate only"}[denied], func(t *testing.T) {
			calls := 0
			var registry commands.Registry
			registerNamedOperationProbe(t, &registry, func(context.Context, *execution.Scope) (*operationProbe, error) {
				calls++
				return &operationProbe{}, nil
			})
			must(t, registry.AddOperationExecutionScope("ordinary", func(context.Context, *execution.Scope) (commands.ExecutionScope, error) {
				calls++
				return &operationScope{}, nil
			}))
			must(t, registry.AddOperationCommitParticipant("terminal", func(context.Context, *execution.Scope) (commands.OperationCommitParticipant, error) {
				calls++
				return &operationTerminal{}, nil
			}))
			options := []commands.Option[operationOutcomeCommand]{commands.WithProvide(func(operationOutcomeCommand, context.Context) (int, error) { calls++; return 1, nil }, func(operationOutcomeCommand, context.Context, int) (commands.Operations, error) {
				calls++
				return commands.Operations{}, nil
			})}
			if denied {
				options = append(options, commands.WithAuthorization[operationOutcomeCommand](metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Roles: []string{"admin"}}}}))
			}
			must(t, commands.Register[operationOutcomeCommand](&registry, options...))
			pipeline := build(t, &registry, commands.PipelineOptions{})
			assertOperationDenialOrValidation(t, pipeline, denied)
			if calls != 0 {
				t.Fatal("business stages activated", calls)
			}
		})
	}
}

func assertOperationDenialOrValidation(t *testing.T, pipeline commands.Pipeline, denied bool) {
	t.Helper()
	if denied {
		result, err := pipeline.Execute(t.Context(), operationOutcomeCommand{})
		must(t, err)
		if result.IsAuthorized() {
			t.Fatal("denied command authorized")
		}
		return
	}
	result, err := pipeline.Validate(t.Context(), operationOutcomeCommand{})
	must(t, err)
	if !result.IsSuccess() {
		t.Fatal(result.Details())
	}
}

func TestOperationScopeCompatibilityFailsBeforeAnyActivationEvenEmpty(t *testing.T) {
	for _, terminal := range []bool{true, false} {
		var registry commands.Registry
		registerOperationBatchCommand(t, &registry)
		if terminal {
			must(t, registry.AddDeferredCommitParticipant("legacy", func(context.Context, *execution.Scope) (commands.DeferredCommitParticipant, error) {
				t.Fatal("activated")
				return nil, nil
			}))
		} else {
			must(t, registry.AddExecutionScope("legacy", func(context.Context, *execution.Scope) (commands.ExecutionScope, error) {
				t.Fatal("activated")
				return nil, nil
			}))
		}
		if _, err := registry.Build(commands.PipelineOptions{}); !errors.Is(err, commands.ErrInvalidOperation) {
			t.Fatal(err)
		}
	}
}

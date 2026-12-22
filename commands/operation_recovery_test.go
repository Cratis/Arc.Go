// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/tenancy"
)

func TestOperationRecoveryUsesAllExistingDispositionsAfterTerminal(t *testing.T) {
	for _, disposition := range []commands.CommitDisposition{commands.NoPersistedWork, commands.NotCommitted, commands.Committed, commands.OutcomeUnknown, commands.MixedCommit} {
		t.Run(string(rune('A'+disposition)), func(t *testing.T) {
			original := errors.New("original")
			probe := &operationProbe{forward: func(context.Context, string) error { return original }}
			var registry commands.Registry
			registerOperations(t, &registry, probe)
			registerRecoveryDispositionObservers(t, &registry, probe)
			terminal := &operationTerminal{probe: probe, report: commands.CompletionReport{Disposition: disposition}}
			addOperationTerminal(t, &registry, terminal)
			pipeline := build(t, &registry, commands.PipelineOptions{OpenResources: func(context.Context) (execution.Resources, error) { return probe, nil }})
			result, err := pipeline.Execute(t.Context(), operationBatchCommand{operationBatch(t, namedOperation{"A"})})
			switch {
			case !errors.Is(err, original), result.Completion().Disposition != disposition:
				t.Fatal(err, result.Completion())
			}
			want := []string{"begin:terminal", "begin:one", "begin:two", "execute:A", "complete:two", "complete:one", "complete:terminal"}
			status, compensated := commands.RecoveryCompleted, 1
			switch disposition {
			case commands.NoPersistedWork, commands.NotCommitted:
				want = append(want, "compensate:A")
			default:
				status, compensated = commands.RecoveryIndeterminate, 0
				if disposition == commands.Committed {
					status = commands.RecoverySuppressed
				}
				if result.OperationOutcomes()[0].Compensation != commands.CompensationSuppressed {
					t.Fatal(result.OperationOutcomes())
				}
			}
			want = append(want, "dispose")
			assertOperationCalls(t, probe, want...)
			operationSummary(t, result, status, 1, 0, compensated)
		})
	}
}

func registerRecoveryDispositionObservers(t *testing.T, registry *commands.Registry, probe *operationProbe) {
	for _, name := range []string{"one", "two"} {
		scope := &operationScope{probe: probe, name: name, complete: func(result commands.Result[any]) (commands.Result[commands.NoResponse], error) {
			if result.IsSuccess() {
				t.Fatal("scope lost original failure")
			}
			return commands.Success(result.Details().CorrelationID), nil
		}}
		must(t, registry.AddOperationExecutionScope(name, func(context.Context, *execution.Scope) (commands.ExecutionScope, error) { return scope, nil }))
	}
}

func TestOperationCancellationDetachedMetadataAndCompletedReturn(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = identity.WithPrincipal(ctx, identity.Principal{})
	tenant, parseErr := tenancy.ParseID("team")
	must(t, parseErr)
	ctx = tenancy.WithTenant(ctx, tenant)
	probe := &operationProbe{}
	probe.forward = func(ctx context.Context, _ string) error { cancel(); return nil }
	probe.reverse = func(ctx context.Context, _ string, failure commands.OperationFailure) error {
		if ctx.Err() != nil {
			t.Fatal("cleanup reused canceled request")
		}
		if _, present := identity.PrincipalFrom(ctx); !present {
			t.Fatal("principal presence lost")
		}
		switch tenant, present := tenancy.TenantFrom(ctx); {
		case !present, tenant.String() != "team":
			t.Fatal(tenant, present)
		}
		snapshot, present := commands.ContextFrom(ctx)
		switch {
		case !present, snapshot.ReceivedAt().IsZero(), snapshot.CorrelationID() != correlation.FromContext(ctx):
			t.Fatal("metadata lost", snapshot)
		}
		deadline, present := ctx.Deadline()
		switch {
		case !present, time.Until(deadline) < 29*time.Second:
			t.Fatal("default cleanup budget", deadline, present)
		}
		switch {
		case failure.Source != commands.FailureCancellation, !failure.InvocationCompleted, failure.IsFailingInvocation:
			t.Fatal(failure)
		}
		return nil
	}
	var registry commands.Registry
	registerOperations(t, &registry, probe)
	result, err := build(t, &registry, commands.PipelineOptions{}).Execute(ctx, operationBatchCommand{operationBatch(t, namedOperation{"A"}, namedOperation{"B"})})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertOperationCalls(t, probe, "execute:A", "compensate:A")
	operationSummary(t, result, commands.RecoveryCompleted, 1, 1, 1)
}

func TestOperationPanicAndCompensationFailurePreserveOriginal(t *testing.T) {
	probe := &operationProbe{forward: func(context.Context, string) error { panic("original private panic") }, reverse: func(context.Context, string, commands.OperationFailure) error { panic("private recovery panic") }}
	var registry commands.Registry
	registerOperations(t, &registry, probe)
	result, err := build(t, &registry, commands.PipelineOptions{}).Execute(t.Context(), operationBatchCommand{operationBatch(t, namedOperation{"A"})})
	var panicErr *execution.PanicError
	switch {
	case !errors.As(err, &panicErr), panicErr.Value != "original private panic":
		t.Fatal(err)
	}
	operationSummary(t, result, commands.RecoveryIncomplete, 1, 0, 0)
	switch {
	case !errors.As(result.OperationOutcomes()[0].CompensationFailure, &panicErr), panicErr.Value != "private recovery panic":
		t.Fatal(result.OperationOutcomes())
	}
	body, err := json.Marshal(result)
	must(t, err)
	for _, private := range []string{"original private", "private recovery", "recovery", "operationType", "operationOutcomes", "Name"} {
		if strings.Contains(string(body), private) {
			t.Fatalf("private observation leaked: %s", body)
		}
	}
}

func TestOperationCompensationFailureContinuesAndMissingReversalIsIncomplete(t *testing.T) {
	original, recovery := errors.New("original"), errors.New("recovery")
	probe := &operationProbe{forward: func(_ context.Context, name string) error {
		if name == "C" {
			return original
		}
		return nil
	}, reverse: func(_ context.Context, name string, _ commands.OperationFailure) error {
		if name == "C" {
			return recovery
		}
		return nil
	}}
	var registry commands.Registry
	registerOperations(t, &registry, probe)
	result, err := build(t, &registry, commands.PipelineOptions{}).Execute(t.Context(), operationBatchCommand{operationBatch(t, irreversibleOperation{"A"}, namedOperation{"B"}, namedOperation{"C"})})
	switch {
	case !errors.Is(err, original), errors.Is(err, recovery):
		t.Fatal(err)
	}
	assertOperationCalls(t, probe, "execute:A", "execute:B", "execute:C", "compensate:C", "compensate:B")
	operationSummary(t, result, commands.RecoveryIncomplete, 3, 2, 1)
	switch {
	case result.OperationOutcomes()[0].Compensation != commands.CompensationNotAvailable, !errors.Is(result.OperationOutcomes()[2].CompensationFailure, recovery):
		t.Fatal(result.OperationOutcomes())
	}
	switch summary, _ := result.Recovery(); {
	case summary.FailedCompensationCount != 1, summary.UncompensatedCount != 2:
		t.Fatal(summary)
	}
}

func TestOperationRecoveryBudgetJoinsWithoutReentryOrLaterCallbacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := errors.New("original")
		probe := &operationProbe{forward: func(_ context.Context, name string) error {
			if name == "B" {
				return original
			}
			return nil
		}}
		probe.reverse = func(ctx context.Context, _ string, _ commands.OperationFailure) error {
			<-ctx.Done()
			time.Sleep(time.Second)
			return nil
		}
		var registry commands.Registry
		registerOperations(t, &registry, probe)
		pipeline := build(t, &registry, commands.PipelineOptions{Operations: commands.OperationOptions{CompensationTimeout: time.Second}, OpenResources: func(context.Context) (execution.Resources, error) { return probe, nil }})
		started := time.Now()
		result, err := pipeline.Execute(t.Context(), operationBatchCommand{operationBatch(t, namedOperation{"A"}, namedOperation{"B"})})
		switch {
		case !errors.Is(err, original), errors.Is(err, context.DeadlineExceeded), time.Since(started) < 2*time.Second:
			t.Fatal("not joined or changed error", err)
		}
		assertOperationCalls(t, probe, "execute:A", "execute:B", "compensate:B", "dispose")
		operationSummary(t, result, commands.RecoveryIncomplete, 2, 1, 0)
		outcomes := result.OperationOutcomes()
		switch {
		case outcomes[0].Compensation != commands.CompensationBudgetExpired, outcomes[1].Compensation != commands.CompensationFailed, !errors.Is(outcomes[1].CompensationFailure, context.DeadlineExceeded):
			t.Fatal(outcomes)
		}
	})
}

func TestOperationScopeCompletionFailureUsesFreshRecoveryBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := errors.New("scope rejection")
		probe := &operationProbe{}
		var registry commands.Registry
		registerOperations(t, &registry, probe)
		terminal := &operationTerminal{probe: probe, complete: func(ctx context.Context, _ *commands.Invocation, _ commands.Result[any]) (commands.CompletionReport, error) {
			<-ctx.Done()
			return commands.CompletionReport{Disposition: commands.NotCommitted}, original
		}}
		addOperationTerminal(t, &registry, terminal)
		probe.reverse = func(ctx context.Context, _ string, failure commands.OperationFailure) error {
			switch {
			case ctx.Err() != nil, failure.Source != commands.FailureScopeCompletion, !errors.Is(failure.Cause, original):
				t.Fatal(ctx.Err(), failure)
			}
			return nil
		}
		result, err := build(t, &registry, commands.PipelineOptions{CleanupTimeout: time.Second, Operations: commands.OperationOptions{CompensationTimeout: time.Second}}).Execute(t.Context(), operationBatchCommand{operationBatch(t, namedOperation{"A"})})
		switch {
		case !errors.Is(err, original), !errors.Is(err, context.DeadlineExceeded):
			t.Fatal(err)
		}
		assertOperationCalls(t, probe, "begin:terminal", "execute:A", "complete:terminal", "compensate:A")
		operationSummary(t, result, commands.RecoveryCompleted, 1, 1, 1)
	})
}

func TestOperationHTTPPrivacyUsesActualPipelineAndRootBudgetForwarding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe := &operationProbe{forward: func(context.Context, string) error { return errors.New("private original") }, reverse: func(ctx context.Context, _ string, _ commands.OperationFailure) error {
			<-ctx.Done()
			return errors.New("private recovery")
		}}
		builder, err := arc.NewBuilder(arc.Options{CommandOperations: commands.OperationOptions{CompensationTimeout: time.Second}})
		must(t, err)
		registerNamedOperationProbe(t, builder.Commands(), func(context.Context, *execution.Scope) (*operationProbe, error) { return probe, nil })
		must(t, commands.Register[operationOutcomeCommand](builder, commands.Handle(func(operationOutcomeCommand, context.Context) (commands.Outcome[int], error) {
			return commands.Respond(0, namedOperation{"private payload"}), nil
		}), commands.WithOperations[operationOutcomeCommand](), commands.WithPath[operationOutcomeCommand]("/operation")))
		application, err := builder.Build()
		must(t, err)
		must(t, application.Start(t.Context()))
		t.Cleanup(func() { must(t, application.Shutdown(context.Background())) })
		request := httptest.NewRequest("POST", "/operation", strings.NewReader(`{}`))
		request.Header.Set("x-correlation-id", "12345678-1234-1234-1234-123456789012")
		response := httptest.NewRecorder()
		started := time.Now()
		application.ServeHTTP(response, request)
		switch {
		case response.Code != 500, time.Since(started) != time.Second:
			t.Fatal(response.Code, time.Since(started), response.Body.String())
		}
		var envelope map[string]any
		must(t, json.Unmarshal(response.Body.Bytes(), &envelope))
		switch {
		case len(envelope) != 9, envelope["isSuccess"] != false:
			t.Fatal(envelope)
		}
		for _, private := range []string{"private", "recovery", "operationOutcomes", "operationType", "response"} {
			if strings.Contains(response.Body.String(), private) {
				t.Fatal(response.Body.String())
			}
		}
	})
}

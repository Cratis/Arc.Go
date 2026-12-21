// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle_test

import (
	"context"
	"errors"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/execution"
	c "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/chronicle.go/eventsequences"
)

type OriginCommand struct {
	ID          c.EventSourceID
	Depth       int
	Independent bool
}

func originApp(t *testing.T, factory *notifyingFactory) (*arc.Builder, *c.Integration) {
	t.Helper()
	builder, err := arc.NewBuilder(arc.Options{})
	must(t, err)
	integration, err := c.New(c.Options{StoreResolver: func(context.Context, commands.CommandContext) (c.Coordinates, error) {
		return c.Coordinates{Store: "store", Namespace: "tenant", Sequence: "event-log"}, nil
	}, Transactions: factory, Events: catalog{}, Appends: factory})
	must(t, err)
	must(t, integration.Install(builder))
	return builder, integration
}

func resolvedOrigin(t *testing.T, ctx context.Context) eventsequences.Origin {
	t.Helper()
	origin, handled, err := sdk.ResolveAppendOrigin(ctx)
	switch {
	case err != nil, !handled, origin == (eventsequences.Origin{}):
		t.Fatalf("executing origin = %v, %v, %v", origin, handled, err)
	}
	return origin
}

type originExecutionProbe struct {
	app           *arc.Application
	roots         []eventsequences.Origin
	validations   int
	preauthorized int
}

func TestOriginsJoinChildrenButIndependentRootsOverrideInheritedOrigin(t *testing.T) {
	factory := &notifyingFactory{}
	builder, _ := originApp(t, factory)
	probe := &originExecutionProbe{}
	probe.registerFilters(t, builder)
	must(t, commands.Register[OriginCommand](builder, commands.Invoke(func(ctx context.Context, inv *commands.Invocation, command OriginCommand) (commands.NoResponse, error) {
		return commands.NoResponse{}, probe.execute(t, ctx, inv, command)
	})))
	probe.app = start(t, builder)
	inherited := eventsequences.NewOrigin()
	ctx := eventsequences.WithOrigin(correlation.WithID(t.Context(), correlation.ID{1}), inherited)
	result, err := probe.app.Commands().Validate(ctx, OriginCommand{ID: "validation"})
	must(t, err)
	if !result.IsSuccess() || len(probe.roots) != 0 {
		t.Fatal("validation executed or subscribed")
	}
	if len(factory.subscriptions) != 0 || factory.origins != 0 {
		t.Fatal("validation executed or subscribed")
	}
	executed, err := probe.app.Commands().Execute(ctx, OriginCommand{ID: "root", Independent: true})
	must(t, err)
	probe.assertExecution(t, executed, inherited, factory.origins)
	assertOriginResolverFallback(t, ctx)
}

func (p *originExecutionProbe) registerFilters(t *testing.T, builder *arc.Builder) {
	t.Helper()
	must(t, builder.Commands().AddAuthorizationFilter("observe-before-publication", func(context.Context, *execution.Scope) (commands.AuthorizationFilter, error) {
		return commands.AsAuthorizationFilter(commands.FilterFunc(func(ctx context.Context, inv *commands.Invocation) (commands.Result[commands.NoResponse], error) {
			assertUnpublishedOrigin(t, ctx, "Arc snapshot without published token")
			p.preauthorized++
			return commands.Success(inv.CommandContext().CorrelationID()), nil
		})), nil
	}))
	must(t, builder.Commands().AddFilter("observe-validation", func(context.Context, *execution.Scope) (commands.Filter, error) {
		return commands.FilterFunc(func(ctx context.Context, inv *commands.Invocation) (commands.Result[commands.NoResponse], error) {
			if inv.CommandContext().IsValidationOnly() {
				assertUnpublishedOrigin(t, ctx, "validation origin")
				p.validations++
			}
			return commands.Success(inv.CommandContext().CorrelationID()), nil
		}), nil
	}))
}

func assertUnpublishedOrigin(t *testing.T, ctx context.Context, stage string) {
	t.Helper()
	origin, handled, err := sdk.ResolveAppendOrigin(ctx)
	switch {
	case err != nil, !handled, origin != (eventsequences.Origin{}):
		t.Errorf("%s = %v, %v, %v", stage, origin, handled, err)
	}
}

func (p *originExecutionProbe) execute(t *testing.T, ctx context.Context, inv *commands.Invocation, command OriginCommand) error {
	t.Helper()
	origin := resolvedOrigin(t, ctx)
	if command.Depth == 0 {
		p.roots = append(p.roots, origin)
	}
	if command.Depth < 2 {
		child := originChild{command: OriginCommand{ID: "child", Depth: command.Depth + 1}, parentOrigin: origin}
		if err := child.executeAndValidate(t, ctx, inv); err != nil {
			return err
		}
	}
	// The root token is shared even though each child has a new snapshot.
	if command.Depth > 0 && origin != p.roots[len(p.roots)-1] {
		t.Error("joined child or grandchild origin differs")
	}
	if command.Independent {
		return p.executeIndependent(ctx)
	}
	return nil
}

type originChild struct {
	command      OriginCommand
	parentOrigin eventsequences.Origin
}

func (child originChild) executeAndValidate(t *testing.T, ctx context.Context, inv *commands.Invocation) error {
	t.Helper()
	result, err := inv.Pipeline().Execute(ctx, child.command)
	if err != nil || !result.IsSuccess() {
		return errors.New("joined child failed")
	}
	if got := resolvedOrigin(t, ctx); got != child.parentOrigin {
		t.Error("parent token changed after child")
	}
	validated, err := inv.Pipeline().Validate(eventsequences.WithOrigin(ctx, child.parentOrigin), child.command)
	if err != nil || !validated.IsSuccess() {
		return errors.New("nested validation failed")
	}
	return nil
}

func (p *originExecutionProbe) executeIndependent(ctx context.Context) error {
	result, err := p.app.Commands().Execute(ctx, OriginCommand{ID: "independent"})
	if err != nil || !result.IsSuccess() {
		return errors.New("independent root failed")
	}
	return nil
}

func (p *originExecutionProbe) assertExecution(t *testing.T, executed commands.Result[any], inherited eventsequences.Origin, origins int) {
	t.Helper()
	if !executed.IsSuccess() || executed.Completion().Disposition != commands.NoPersistedWork {
		t.Fatal(executed, p.roots, p.validations)
	}
	if len(p.roots) != 2 {
		t.Fatal(executed, p.roots, p.validations)
	}
	if originsOverlap(p.roots[0], p.roots[1], inherited) {
		t.Fatal(executed, p.roots, p.validations)
	}
	if [3]int{p.validations, p.preauthorized, origins} != [3]int{5, 11, 2} {
		t.Fatal(executed, p.roots, p.validations)
	}
}

func originsOverlap(first, second, inherited eventsequences.Origin) bool {
	return first == second || first == inherited || second == inherited
}

func assertOriginResolverFallback(t *testing.T, ctx context.Context) {
	t.Helper()
	origin, handled, err := sdk.ResolveAppendOrigin(ctx)
	switch {
	case err != nil, handled, origin != (eventsequences.Origin{}):
		t.Fatal("non-Arc resolver must defer to SDK fallback", origin, handled, err)
	}
}

func TestDeniedExecutionNeverPublishesOriginOrSubscribes(t *testing.T) {
	factory := &notifyingFactory{}
	builder, _ := originApp(t, factory)
	must(t, builder.Commands().AddAuthorizationFilter("deny", func(context.Context, *execution.Scope) (commands.AuthorizationFilter, error) {
		return commands.AsAuthorizationFilter(commands.FilterFunc(func(ctx context.Context, _ *commands.Invocation) (commands.Result[commands.NoResponse], error) {
			origin, handled, err := sdk.ResolveAppendOrigin(ctx)
			switch {
			case err != nil, !handled, origin != (eventsequences.Origin{}):
				t.Error(origin, handled, err)
			}
			return commands.Result[commands.NoResponse]{}, nil
		})), nil
	}))
	must(t, commands.Register[OriginCommand](builder, commands.Handle(func(OriginCommand, context.Context) (commands.NoResponse, error) {
		t.Error("denied handler executed")
		return commands.NoResponse{}, nil
	})))
	app := start(t, builder)
	result, _ := app.Commands().Execute(eventsequences.WithOrigin(t.Context(), eventsequences.NewOrigin()), OriginCommand{ID: "denied"})
	if result.IsSuccess() || len(factory.subscriptions) != 0 {
		t.Fatal(result, factory.subscriptions)
	}
}

func TestConcurrentSameCorrelationImmediateRejectionOnlyPoisonsItsOwner(t *testing.T) {
	for _, rejectFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "rejected first", false: "accepted first"}[rejectFirst], func(t *testing.T) {
			factory := &notifyingFactory{}
			builder, _ := originApp(t, factory)
			entered := make(chan eventsequences.Origin, 2)
			firstDone := make(chan struct{})
			bothEntered := make(chan struct{})
			probe := concurrentOriginProbe{factory: factory, entered: entered, firstDone: firstDone, bothEntered: bothEntered}
			probe.register(t, builder)
			app := start(t, builder)
			inherited := eventsequences.NewOrigin()
			ctx := eventsequences.WithOrigin(correlation.WithID(t.Context(), correlation.ID{1}), inherited)
			results := make(chan concurrentOriginOutcome, 2)
			go func() {
				result, err := app.Commands().Execute(ctx, SharedCorrelationCommand{ID: "first", First: true, Reject: rejectFirst})
				results <- concurrentOriginOutcome{result, err, rejectFirst}
				close(firstDone)
			}()
			go func() {
				result, err := app.Commands().Execute(ctx, SharedCorrelationCommand{ID: "second", Reject: !rejectFirst})
				results <- concurrentOriginOutcome{result, err, !rejectFirst}
			}()
			first, second := <-entered, <-entered
			if originsOverlap(first, second, inherited) {
				t.Error("independent roots reused origin")
			}
			close(bothEntered)
			for range 2 {
				verifyConcurrentOriginOutcome(t, <-results)
			}
		})
	}
}

type concurrentOriginOutcome struct {
	result commands.Result[any]
	err    error
	reject bool
}

func verifyConcurrentOriginOutcome(t *testing.T, got concurrentOriginOutcome) {
	t.Helper()
	if got.reject {
		switch {
		case got.result.IsSuccess(), !errors.Is(got.err, c.ErrInvalid), got.result.Completion().Disposition != commands.NotCommitted:
			t.Error(got)
		}
		return
	}
	switch {
	case !got.result.IsSuccess(), got.err != nil, got.result.Completion().Disposition != commands.Committed:
		t.Error(got)
	}
}

type concurrentOriginProbe struct {
	factory     *notifyingFactory
	entered     chan<- eventsequences.Origin
	firstDone   <-chan struct{}
	bothEntered <-chan struct{}
}

func (p concurrentOriginProbe) register(t *testing.T, builder *arc.Builder) {
	t.Helper()
	must(t, commands.Register[SharedCorrelationCommand](builder, commands.Handle(func(command SharedCorrelationCommand, ctx context.Context) (commands.NoResponse, error) {
		origin := resolvedOrigin(t, ctx)
		p.entered <- origin
		wait := p.firstDone
		if command.First {
			wait = p.bothEntered
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return commands.NoResponse{}, ctx.Err()
		}
		disposition := commands.Committed
		var failure error
		if command.Reject {
			disposition, failure = commands.NotCommitted, c.ErrInvalid
		}
		p.factory.notify(origin, c.CommitResult{Report: commands.CompletionReport{Disposition: disposition}}, failure)
		return commands.NoResponse{}, nil
	})))
}

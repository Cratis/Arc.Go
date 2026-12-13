// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/identity"
	c "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
)

func TestRehearsalNamespacesFollowChronicle(t *testing.T) {
	if got := c.RehearsalNamespace("acme", "Staging"); got != "acme~staging" {
		t.Fatal(got)
	}
	if got := c.RehearsalNamespace("acme", ""); got != "acme" {
		t.Fatal(got)
	}
	for namespace, want := range map[c.Namespace]struct {
		production c.Namespace
		rehearsal  string
		ok         bool
	}{
		"Default":                {"Default", "", false},
		"Default~staging":        {"Default", "staging", true},
		"Default~staging~abcdef": {"Default", "staging", true},
		"Default~main~abcdef":    {"Default", "", false},
		"Default~":               {"Default", "", false},
		"Default~a~b~c":          {"Default", "", false},
	} {
		rehearsal, ok := c.RehearsalOf(namespace)
		if production := c.ProductionNamespaceOf(namespace); production != want.production || rehearsal != want.rehearsal || ok != want.ok {
			t.Fatal(namespace, production, rehearsal, ok)
		}
	}
}

// routedFactory records the coordinates every transaction begins at.
type routedFactory struct {
	fakeFactory
	coordinates []c.Coordinates
}

func (f *routedFactory) Begin(ctx context.Context, coordinates c.Coordinates) (c.Participant, c.CompletionOwner, error) {
	f.coordinates = append(f.coordinates, coordinates)
	return f.fakeFactory.Begin(ctx, coordinates)
}

func TestCommandsInARehearsalAppendToItsEventStore(t *testing.T) {
	f := &routedFactory{fakeFactory: fakeFactory{result: c.CommitResult{Report: committed()}}}
	builder, _ := setup(t, &f.fakeFactory)
	namespace := c.Namespace("Default")
	integration, err := c.New(c.Options{StoreResolver: func(context.Context, commands.CommandContext) (c.Coordinates, error) {
		return c.Coordinates{Store: "test", Namespace: namespace}, nil
	}, Transactions: f, Events: catalog{}})
	must(t, err)
	must(t, integration.Install(builder))
	must(t, builder.WithRehearsal(rehearsals.Definition{Name: "Staging"}))
	var seen []rehearsals.Name
	must(t, commands.Register[Change](builder, commands.Handle(func(_ Change, ctx context.Context) (Changed, error) {
		seen = append(seen, rehearsals.FromContext(ctx).Name())
		return Changed{Name: "changed"}, nil
	}), commands.WithNoResponse[Change]()))
	app := start(t, builder)

	staging, err := app.Rehearsals().Enter(t.Context(), "staging")
	must(t, err)
	for _, ctx := range []context.Context{t.Context(), staging} {
		result, err := app.Commands().Execute(ctx, Change{ID: "source"})
		if err != nil || !result.IsSuccess() {
			t.Fatal(result.Details(), err)
		}
	}
	if len(f.coordinates) != 2 || f.coordinates[0].Namespace != "Default" || f.coordinates[1].Namespace != "Default~staging" || seen[1] != "Staging" {
		t.Fatal(f.coordinates, seen)
	}

	namespace = "Default~other"
	if result, _ := app.Commands().Execute(staging, Change{ID: "source"}); result.IsSuccess() || len(f.coordinates) != 2 {
		t.Fatal("a resolver naming another rehearsal is refused", result.Details(), f.coordinates)
	}
}

func TestReactorCommandsRunInTheRehearsalOfTheirDelivery(t *testing.T) {
	f := &routedFactory{fakeFactory: fakeFactory{result: c.CommitResult{Report: committed()}}}
	builder, _ := setup(t, &f.fakeFactory)
	integration, err := c.New(c.Options{StoreResolver: func(_ context.Context, command commands.CommandContext) (c.Coordinates, error) {
		return c.Coordinates{Store: "test", Namespace: c.Namespace(command.Tenant().String())}, nil
	}, Transactions: f, Events: catalog{}})
	must(t, err)
	must(t, integration.Install(builder))
	must(t, builder.WithRehearsal(rehearsals.Definition{Name: "Staging", Description: "Against partners' test systems"}))
	type ran struct {
		rehearsal   rehearsals.Name
		description string
		tenant      tenancy.ID
	}
	var runs []ran
	must(t, commands.Register[Change](builder, commands.Handle(func(_ Change, ctx context.Context) (Changed, error) {
		current := rehearsals.FromContext(ctx)
		tenant, _ := tenancy.TenantFrom(ctx)
		runs = append(runs, ran{current.Name(), current.Rehearsal.Description, tenant})
		return Changed{Name: "changed"}, nil
	}), commands.WithNoResponse[Change]()))
	app := start(t, builder)
	principal := identity.System("automation")
	bridge, err := c.NewReactorCommands(c.ReactorCommandOptions{Store: "test", Principal: &principal, Replay: c.LiveOnly})
	must(t, err)
	must(t, bridge.Bind(app))

	in := func(namespace c.Namespace) c.Delivery {
		value := delivery(t)
		value.Coordinates.Namespace = namespace
		return value
	}
	// The work arrives in a rehearsal, even when the caller's context says otherwise.
	inherited := rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Elsewhere"}})
	for _, namespace := range []c.Namespace{"acme~staging", "acme~retired", "acme"} {
		must(t, bridge.Execute(inherited, in(namespace), Change{ID: "source"}))
	}
	acme, err := tenancy.ParseID("acme")
	must(t, err)
	if len(runs) != 3 || runs[0] != (ran{"Staging", "Against partners' test systems", acme}) || runs[1] != (ran{"retired", "", acme}) || runs[2] != (ran{"", "", acme}) {
		t.Fatal(runs)
	}
	if len(f.coordinates) != 3 || f.coordinates[0].Namespace != "acme~staging" || f.coordinates[1].Namespace != "acme~retired" || f.coordinates[2].Namespace != "acme" {
		t.Fatal(f.coordinates)
	}
	for _, branch := range []c.Namespace{"acme~staging~abcdefghij", "acme~main~abcdefghij"} {
		var failure *c.CommandFailure
		if err := bridge.Execute(t.Context(), in(branch), Change{ID: "source"}); !errors.As(err, &failure) || len(f.coordinates) != 3 {
			t.Fatal("commands from a branch are refused, never appended outside it", branch, err)
		}
	}
}

func committed() commands.CompletionReport {
	return commands.CompletionReport{Disposition: commands.Committed}
}

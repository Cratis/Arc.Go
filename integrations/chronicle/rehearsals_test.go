// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle_test

import (
	"context"
	"errors"
	"testing"

	arc "github.com/cratis/arc.go"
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
	type namespaceParts struct {
		production c.Namespace
		rehearsal  string
		ok         bool
	}
	for namespace, want := range map[c.Namespace]namespaceParts{
		"Default":                {"Default", "", false},
		"Default~staging":        {"Default", "staging", true},
		"Default~staging~abcdef": {"Default", "staging", true},
		"Default~main~abcdef":    {"Default", "", false},
		"Default~":               {"Default", "", false},
		"Default~a~b~c":          {"Default", "", false},
	} {
		rehearsal, ok := c.RehearsalOf(namespace)
		switch production := c.ProductionNamespaceOf(namespace); {
		case production != want.production, rehearsal != want.rehearsal, ok != want.ok:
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
	recordCommandRehearsals(t, builder, &seen)
	app := start(t, builder)

	staging, err := app.Rehearsals().Enter(t.Context(), "staging")
	must(t, err)
	for _, ctx := range []context.Context{t.Context(), staging} {
		result, err := app.Commands().Execute(ctx, Change{ID: "source"})
		if err != nil || !result.IsSuccess() {
			t.Fatal(result.Details(), err)
		}
	}
	switch {
	case len(f.coordinates) != 2, f.coordinates[0].Namespace != "Default", f.coordinates[1].Namespace != "Default~staging", seen[1] != "Staging":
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
	switch {
	case len(runs) != 3, runs[0] != (ran{"Staging", "Against partners' test systems", acme}), runs[1] != (ran{"retired", "", acme}), runs[2] != (ran{"", "", acme}):
		t.Fatal(runs)
	}
	switch {
	case len(f.coordinates) != 3, f.coordinates[0].Namespace != "acme~staging", f.coordinates[1].Namespace != "acme~retired", f.coordinates[2].Namespace != "acme":
		t.Fatal(f.coordinates)
	}
	checkReactorCommandsAppendToTheirBranch(t, inherited, bridge, f)
	switch {
	case len(runs) != 5, runs[3].rehearsal != "Staging", runs[4].rehearsal != "":
		t.Fatal(runs)
	}
}

func checkReactorCommandsAppendToTheirBranch(t *testing.T, ctx context.Context, bridge *c.ReactorCommands, f *routedFactory) {
	t.Helper()
	// A delivery in a branch runs its commands in the branch, and in its rehearsal.
	for _, branch := range []c.Namespace{"acme~staging~abcdefghij", "acme~main~abcdefghij"} {
		value := delivery(t)
		value.Coordinates.Namespace = branch
		must(t, bridge.Execute(ctx, value, Change{ID: "source"}))
		if last := f.coordinates[len(f.coordinates)-1]; last.Namespace != branch {
			t.Fatal("commands from a branch append to the branch", branch, f.coordinates)
		}
	}
}

func TestBranchNamespacesFollowChronicle(t *testing.T) {
	for namespace, want := range map[c.Namespace]bool{
		"acme": false, "acme~staging": false, "acme~main~abcdefghij": true, "acme~staging~abcdefghij": true,
		"acme~~abcdefghij": false, "acme~main~": false, "acme~a~b~c": false,
	} {
		if c.IsBranchNamespace(namespace) != want {
			t.Fatal(namespace)
		}
	}
	if _, err := c.EnterBranch(t.Context(), nil, "acme~staging"); !errors.Is(err, c.ErrInvalid) {
		t.Fatal("only a branch's namespace can be entered", err)
	}
	if _, ok := c.BranchFrom(t.Context()); ok {
		t.Fatal("work runs in no branch unless it enters one")
	}
}

func TestCommandsInABranchAppendToIt(t *testing.T) {
	f := &routedFactory{fakeFactory: fakeFactory{result: c.CommitResult{Report: committed()}}}
	builder, _ := setup(t, &f.fakeFactory)
	integration, err := c.New(c.Options{StoreResolver: func(context.Context, commands.CommandContext) (c.Coordinates, error) {
		return c.Coordinates{Store: "test", Namespace: "Default"}, nil
	}, Transactions: f, Events: catalog{}})
	must(t, err)
	must(t, integration.Install(builder))
	must(t, builder.WithRehearsal(rehearsals.Definition{Name: "Staging"}))
	var seen []rehearsals.Name
	recordCommandRehearsals(t, builder, &seen)
	app := start(t, builder)

	ofProduction, err := c.EnterBranch(t.Context(), app.Rehearsals(), "Default~main~abcdefghij")
	must(t, err)
	ofStaging, err := c.EnterBranch(t.Context(), app.Rehearsals(), "Default~staging~abcdefghij")
	must(t, err)
	for _, ctx := range []context.Context{ofProduction, ofStaging} {
		if result, err := app.Commands().Execute(ctx, Change{ID: "source"}); err != nil || !result.IsSuccess() {
			t.Fatal(result.Details(), err)
		}
	}
	switch {
	case len(f.coordinates) != 2, f.coordinates[0].Namespace != "Default~main~abcdefghij", f.coordinates[1].Namespace != "Default~staging~abcdefghij",
		seen[0] != "", seen[1] != "Staging":
		t.Fatal("a command in a branch appends to it, in the branch's rehearsal", f.coordinates, seen)
	}
	if got := c.CurrentNamespace(ofStaging, "Default"); got != "Default~staging~abcdefghij" {
		t.Fatal(got)
	}
	if got := c.CurrentNamespace(ofStaging, "acme"); got != "acme~staging" {
		t.Fatal("another tenant's namespace is not the branch's", got)
	}
	checkCommandsRejectForeignBranches(t, ofStaging, app, f)
}

func checkCommandsRejectForeignBranches(t *testing.T, stagingBranch context.Context, app *arc.Application, f *routedFactory) {
	t.Helper()
	// Work never lands in another tenant's branch, nor in a branch of a rehearsal it left.
	ofAcme, err := c.EnterBranch(t.Context(), app.Rehearsals(), "acme~main~abcdefghij")
	must(t, err)
	left := rehearsals.WithContext(stagingBranch, rehearsals.Context{})
	for _, ctx := range []context.Context{ofAcme, left} {
		if result, _ := app.Commands().Execute(ctx, Change{ID: "source"}); result.IsSuccess() || len(f.coordinates) != 2 {
			t.Fatal("the branch must belong to the work's namespace and rehearsal", result.Details(), f.coordinates)
		}
	}
}

func committed() commands.CompletionReport {
	return commands.CompletionReport{Disposition: commands.Committed}
}

func recordCommandRehearsals(t *testing.T, builder *arc.Builder, seen *[]rehearsals.Name) {
	t.Helper()
	must(t, commands.Register[Change](builder, commands.Handle(func(_ Change, ctx context.Context) (Changed, error) {
		*seen = append(*seen, rehearsals.FromContext(ctx).Name())
		return Changed{Name: "changed"}, nil
	}), commands.WithNoResponse[Change]()))
}

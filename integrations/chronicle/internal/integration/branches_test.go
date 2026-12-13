//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/concepts"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/branches"
	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/eventsequences"
)

// branchedApplication runs a Development host, so the rehearsal header is accepted as sent, with
// the BookTrial command appending TrialBooked through the Chronicle integration.
func branchedApplication(t *testing.T) (*arc.Application, *sdk.Branches, *chronicle.EventStore, context.Context) {
	t.Helper()
	client, store, ctx := clientFor(t, func(registry *chronicle.Registry) {
		_, err := chronicle.RegisterEvent[TrialBooked](registry)
		require(t, err)
	})
	config := sdk.Config{Store: store, Rehearsals: []sdk.Rehearsal{{Name: "Staging"}}, StartupNamespaces: []chronicle.Namespace{chronicle.DefaultNamespace}}
	builder, err := arc.NewBuilder(arc.Options{Namespace: "Trials", Environment: "Development", ExposeExceptionDetails: true})
	require(t, err)
	require(t, builder.WithRehearsal(rehearsals.Definition{Name: "Staging"}))
	adapter, err := sdk.New(client, config)
	require(t, err)
	require(t, adapter.Install(builder))
	require(t, commands.Register[BookTrial](builder, commands.Handle(func(c BookTrial, _ context.Context) (TrialBooked, error) {
		return TrialBooked{Name: c.Name}, nil
	}), commands.WithPath[BookTrial]("/book"), commands.WithNoResponse[BookTrial]()))
	app, err := builder.Build()
	require(t, err)
	require(t, app.Start(ctx))
	require(t, adapter.Start(ctx))
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require(t, app.Shutdown(shutdown))
	})
	all, err := sdk.NewBranches(client, config, app.Rehearsals())
	require(t, err)
	production, err := client.EventStore(ctx, store)
	require(t, err)
	return app, all, production, ctx
}

// booked lists the names a handle's event log holds for a source, in order.
func booked(t *testing.T, ctx context.Context, handle *chronicle.EventStore, source events.SourceID) []string {
	t.Helper()
	appended, err := handle.EventLog().ReadSource(ctx, source, eventsequences.SourceFilter{})
	require(t, err)
	names := []string{}
	for _, event := range appended {
		var trial TrialBooked
		require(t, json.Unmarshal(event.Content, &trial))
		names = append(names, trial.Name)
	}
	return names
}

// appendedIn lists, for each event a handle's event log holds for a source and in order, the
// branch it was appended in as "{name}/{id}", or "" for an event appended outside a branch.
func appendedIn(t *testing.T, ctx context.Context, handle *chronicle.EventStore, source events.SourceID) []string {
	t.Helper()
	appended, err := handle.EventLog().ReadSource(ctx, source, eventsequences.SourceFilter{})
	require(t, err)
	branchesOf := []string{}
	for _, event := range appended {
		branch := ""
		if reference := event.Context.Branch; reference != nil {
			branch = string(reference.Name) + "/" + string(reference.ID)
		}
		branchesOf = append(branchesOf, branch)
	}
	return branchesOf
}

// branchSuffix derives a branch's suffix as Chronicle does: the first ten characters of the
// lowercase base32 of the SHA-256 of its id. The MongoDB integration derives it the same way.
func branchSuffix(id branches.ID) string {
	hash := sha256.Sum256([]byte(id))
	return strings.ToLower(base32.StdEncoding.EncodeToString(hash[:]))[:10]
}

func newBranchID(t *testing.T) branches.ID {
	t.Helper()
	id, err := concepts.NewUUID()
	require(t, err)
	return branches.ID(id.String())
}

// TestBranchesThroughArc starts a branch of production with an application-supplied id, lease and
// tags, runs Arc work in it, and merges it; a caller can never select it.
func TestBranchesThroughArc(t *testing.T) {
	app, all, production, ctx := branchedApplication(t)
	book := func(ctx context.Context, source, name string) {
		t.Helper()
		result, err := app.Commands().Execute(ctx, BookTrial{ID: integration.EventSourceID(source), Name: name})
		if err != nil || !result.IsSuccess() {
			t.Fatal(name, result.Details(), err)
		}
	}
	book(ctx, "simulated", "before")

	lease := branches.Lease{Duration: time.Hour, GracePeriod: 2 * time.Hour}
	id := newBranchID(t)
	simulation, err := all.Start(ctx, "Simulation", id, lease, "pricing")
	require(t, err)
	if simulation.Name() != "Simulation" || simulation.ID() != id || !strings.EqualFold(simulation.Origin(), "Main") || simulation.Rehearsal() != "" ||
		!slices.Equal(simulation.Tags(), []string{"pricing"}) || simulation.Lease() != lease || simulation.Status() != branches.Active {
		t.Fatal("the branch starts from production with what the application supplied", simulation.Name(), simulation.ID(), simulation.Origin(), simulation.Tags(), simulation.Lease(), simulation.Status())
	}
	namespace := integration.Namespace(simulation.Namespace())
	if namespace != integration.Namespace("Default~main~"+branchSuffix(id)) {
		t.Fatal("Chronicle addresses a branch of production as {namespace}~main~{branch}", namespace, branchSuffix(id))
	}
	if overlayID, rehearsal, forkPoint := simulation.ReadModelOverlay(); overlayID != string(id) || rehearsal != "" || forkPoint == nil || *forkPoint != uint64(simulation.ForkPoint()) {
		t.Fatal("a branch of production reads production at its fork point", overlayID, rehearsal, forkPoint)
	}
	found, ok, err := all.Get(ctx, "Simulation", id)
	require(t, err)
	if !ok || found.Namespace() != simulation.Namespace() {
		t.Fatal("the branch is found by its name and id")
	}
	open, err := all.ListOpen(ctx, "Simulation")
	require(t, err)
	if len(open) != 1 || open[0].ID() != id {
		t.Fatal("the branch is open", open)
	}

	inBranch, err := simulation.Enter(ctx)
	require(t, err)
	book(inBranch, "simulated", "simulated")
	if _, err := all.Start(inBranch, "Simulation", newBranchID(t), lease); !errors.Is(err, integration.ErrBranchCannotStartInABranch) {
		t.Fatal("work in a branch cannot start another branch", err)
	}

	// A caller cannot select the branch: the header is ignored and the work runs in production.
	request := httptest.NewRequest(http.MethodPost, "/book", strings.NewReader(`{"id":"selected","name":"selected"}`)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(rehearsals.BranchHeader, string(namespace))
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
	if got := booked(t, ctx, production, "selected"); !slices.Equal(got, []string{"selected"}) {
		t.Fatal("x-cratis-branch is never read from a caller", got)
	}

	if got := booked(t, ctx, production, "simulated"); !slices.Equal(got, []string{"before"}) {
		t.Fatal("work in a branch never lands in production", got)
	}
	store, err := simulation.EventStore(ctx)
	require(t, err)
	// A branch of production reads production up to its fork point, then its own events.
	if got := booked(t, ctx, store, "simulated"); !slices.Equal(got, []string{"before", "simulated"}) {
		t.Fatal("work in the branch appends to the branch", got)
	}
	if got := appendedIn(t, ctx, store, "simulated"); !slices.Equal(got, []string{"", "Simulation/" + string(id)}) {
		t.Fatal("the branch's own events carry the branch, production's events read through it carry none", got)
	}

	renewed, err := simulation.Renew(ctx)
	require(t, err)
	if renewed.Status() != branches.Active || renewed.LeaseExpires().Before(simulation.LeaseExpires()) {
		t.Fatal("renewing extends the lease", renewed.Status(), renewed.LeaseExpires(), simulation.LeaseExpires())
	}
	merged, err := renewed.Merge(ctx)
	require(t, err)
	if merged.Status() != branches.Merged {
		t.Fatal("merging ends the branch", merged.Status())
	}
	deadline := time.Now().Add(20 * time.Second)
	for got := booked(t, ctx, production, "simulated"); len(got) != 2 || got[0] != "before" || !strings.HasPrefix(got[1], "simulated"); got = booked(t, ctx, production, "simulated") {
		if time.Now().After(deadline) {
			t.Fatal("the merged branch's events reach production", got)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestBranchesOfARehearsalThroughArc starts a branch while the work runs in a rehearsal, which
// makes it a branch of the rehearsal, runs work in it and discards it.
func TestBranchesOfARehearsalThroughArc(t *testing.T) {
	app, all, production, ctx := branchedApplication(t)
	staging, err := app.Rehearsals().Enter(ctx, "Staging")
	require(t, err)
	lease := branches.Lease{Duration: time.Hour, GracePeriod: time.Hour}
	id := newBranchID(t)
	trial, err := all.Start(staging, "Trial", id, lease)
	require(t, err)
	if trial.Rehearsal() != "Staging" || !rehearsals.Name(trial.Origin()).Matches("Staging") {
		t.Fatal("a branch started in a rehearsal is a branch of the rehearsal", trial.Origin())
	}
	if !strings.EqualFold(string(trial.Namespace()), "Default~staging~"+branchSuffix(id)) {
		t.Fatal("Chronicle addresses a branch of a rehearsal as {namespace}~{rehearsal}~{branch}", trial.Namespace())
	}
	if _, rehearsal, forkPoint := trial.ReadModelOverlay(); rehearsal != "Staging" || forkPoint != nil {
		t.Fatal("a branch of a rehearsal reads the rehearsal live", rehearsal, forkPoint)
	}

	inBranch, err := trial.Enter(ctx)
	require(t, err)
	if current := rehearsals.FromContext(inBranch); current.Name() != "Staging" {
		t.Fatal("work in a branch of a rehearsal runs in the rehearsal", current.Name())
	}
	result, err := app.Commands().Execute(inBranch, BookTrial{ID: "trial", Name: "branched"})
	if err != nil || !result.IsSuccess() {
		t.Fatal(result.Details(), err)
	}
	if _, err := all.Start(inBranch, "Trial", newBranchID(t), lease); !errors.Is(err, integration.ErrBranchCannotStartInABranch) {
		t.Fatal("work in a branch cannot start another branch", err)
	}
	store, err := trial.EventStore(ctx)
	require(t, err)
	if got := booked(t, ctx, store, "trial"); !slices.Equal(got, []string{"branched"}) {
		t.Fatal("work in the branch appends to the branch", got)
	}
	if got := appendedIn(t, ctx, store, "trial"); !slices.Equal(got, []string{"Trial/" + string(id)}) {
		t.Fatal("the branch's own events carry the branch", got)
	}
	rehearsal, err := production.Branches().ForRehearsal(ctx, "Staging")
	require(t, err)
	if got := booked(t, ctx, rehearsal, "trial"); len(got) != 0 {
		t.Fatal("work in a branch of a rehearsal stays out of the rehearsal", got)
	}
	if got := booked(t, ctx, production, "trial"); len(got) != 0 {
		t.Fatal("work in a branch of a rehearsal stays out of production", got)
	}

	if err := all.MergeRehearsal(ctx, "staging"); err == nil {
		t.Fatal("a rehearsal registered without merging cannot be merged")
	}

	discarded, err := trial.Discard(ctx)
	require(t, err)
	if discarded.Status() != branches.Discarded {
		t.Fatal("discarding ends the branch", discarded.Status())
	}
	open, err := all.ListOpen(staging, "Trial")
	require(t, err)
	if len(open) != 0 {
		t.Fatal("a discarded branch is not open", open)
	}
}

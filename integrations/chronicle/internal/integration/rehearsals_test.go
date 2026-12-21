//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/auditing"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/concepts"
	"github.com/cratis/arc.go/identity"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/branches"
	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/eventsequences"
	"github.com/cratis/chronicle.go/reactors"
)

type TrialBooked struct {
	Name string `json:"name"`
}
type BookTrial struct {
	ID   integration.EventSourceID `json:"id"`
	Name string                    `json:"name"`
}

// TrialConfirmed records the rehearsal the confirming command ran in.
type TrialConfirmed struct {
	Rehearsal string `json:"rehearsal"`
}
type ConfirmTrial struct {
	ID integration.EventSourceID `json:"id"`
}

// ConfirmBookedTrial reacts to a booked trial with an Arc command.
type ConfirmBookedTrial struct{}

func (ConfirmBookedTrial) Handle(_ TrialBooked, ctx events.Context) ConfirmTrial {
	return ConfirmTrial{ID: integration.EventSourceID(ctx.SourceID)}
}

// TestReactorCommandsRunInTheRehearsalOfTheirEvent proves the kernel delivers an event appended
// in a rehearsal to the reactor in that rehearsal, and that the command the reactor returns runs
// in the rehearsal and appends to the rehearsal's event store, never to production's.
func TestReactorCommandsRunInTheRehearsalOfTheirEvent(t *testing.T) {
	id, err := concepts.NewUUID()
	require(t, err)
	// The rehearsal's event store database, {store}+es+Default~staging, must fit MongoDB's 63 bytes.
	storeName := chronicle.StoreName("arc-rr-" + id.String())
	principal := identity.System("automation")
	bridge, err := integration.NewReactorCommands(integration.ReactorCommandOptions{Store: integration.StoreName(storeName), Principal: &principal, Replay: integration.LiveOnly})
	require(t, err)
	effects, err := sdk.CommandEffects(bridge, reflect.TypeFor[ConfirmTrial]())
	require(t, err)
	client, _, ctx := clientFor(t, func(registry *chronicle.Registry) {
		_, err := chronicle.RegisterEvent[TrialBooked](registry)
		require(t, err)
		_, err = chronicle.RegisterEvent[TrialConfirmed](registry)
		require(t, err)
		require(t, chronicle.RegisterReactorSideEffectHandler(registry, effects))
		require(t, chronicle.RegisterReactor[*ConfirmBookedTrial](registry, func() *ConfirmBookedTrial { return &ConfirmBookedTrial{} }, reactors.WithID("arc-confirm-trial"), reactors.OnceOnly()))
	}, storeName)
	config := sdk.Config{Store: storeName, Rehearsals: []sdk.Rehearsal{{Name: "Staging"}}, StartupNamespaces: []chronicle.Namespace{chronicle.DefaultNamespace}}
	builder, err := arc.NewBuilder(arc.Options{Namespace: "Trials", Environment: "Development", ExposeExceptionDetails: true})
	require(t, err)
	require(t, builder.WithRehearsal(rehearsals.Definition{Name: "Staging"}))
	adapter, err := sdk.New(client, config)
	require(t, err)
	require(t, adapter.Install(builder))
	require(t, commands.Register[BookTrial](builder, commands.Handle(func(c BookTrial, _ context.Context) (TrialBooked, error) {
		return TrialBooked{Name: c.Name}, nil
	}), commands.WithPath[BookTrial]("/book"), commands.WithNoResponse[BookTrial]()))
	require(t, commands.Register[ConfirmTrial](builder, commands.Handle(func(_ ConfirmTrial, ctx context.Context) (TrialConfirmed, error) {
		return TrialConfirmed{Rehearsal: string(rehearsals.FromContext(ctx).Name())}, nil
	}), commands.WithNoResponse[ConfirmTrial]()))
	app, err := builder.Build()
	require(t, err)
	require(t, bridge.Bind(app))
	require(t, app.Start(ctx))
	require(t, adapter.Start(ctx))
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require(t, app.Shutdown(shutdown))
	})
	production, err := client.EventStore(ctx, storeName)
	require(t, err)
	staging, err := production.Branches().ForRehearsal(ctx, "Staging")
	require(t, err)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require(t, staging.UnregisterReactor(cleanup, "arc-confirm-trial"))
		require(t, production.UnregisterReactor(cleanup, "arc-confirm-trial"))
	})

	request := httptest.NewRequest(http.MethodPost, "/book", strings.NewReader(`{"id":"trial","name":"rehearsed"}`)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(rehearsals.Header, "Staging")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatal("the command in the rehearsal is accepted", response.Code, response.Body.String())
	}

	assertReactorAppendedInStaging(t, ctx, staging)
	inProduction, err := production.EventLog().ReadSource(ctx, "trial", eventsequences.SourceFilter{})
	require(t, err)
	if len(inProduction) != 0 {
		t.Fatal("nothing the rehearsal does lands in production", inProduction)
	}
}

// TestWorkInARehearsalAppendsToItsEventStore runs a Development host so the rehearsal header is
// accepted as sent; the access gates are covered by the root module's tests.
func TestWorkInARehearsalAppendsToItsEventStore(t *testing.T) {
	client, store, ctx := clientFor(t, func(registry *chronicle.Registry) {
		_, err := chronicle.RegisterEvent[TrialBooked](registry)
		require(t, err)
		require(t, sdk.RegisterAuditEvents(registry))
	})
	config := sdk.Config{Store: store, Rehearsals: []sdk.Rehearsal{{Name: "Staging", AllowMerge: true}, {Name: "Trial"}},
		StartupNamespaces: []chronicle.Namespace{chronicle.DefaultNamespace}}
	audit, err := sdk.NewAudit(client, config, auditing.Logging(nil, nil))
	require(t, err)
	builder, err := arc.NewBuilder(arc.Options{Namespace: "Trials", Environment: "Development", Audit: audit, ExposeExceptionDetails: true})
	require(t, err)
	require(t, builder.WithRehearsal(rehearsals.Definition{Name: "Staging"}))
	require(t, builder.WithRehearsal(rehearsals.Definition{Name: "Trial"}))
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
	production, err := client.EventStore(ctx, store)
	require(t, err)

	// Start registered each rehearsal with its merge setting.
	if err := production.Branches().MergeRehearsal(ctx, "Trial"); err == nil {
		t.Fatal("a rehearsal registered without merging cannot be merged")
	}

	book := func(name string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/book", strings.NewReader(`{"id":"trial","name":"`+name+`"}`)).WithContext(ctx)
		request.Header.Set("Content-Type", "application/json")
		for i := 0; i < len(headers); i += 2 {
			request.Header.Set(headers[i], headers[i+1])
		}
		response := httptest.NewRecorder()
		app.ServeHTTP(response, request)
		return response
	}
	if response := book("production"); response.Code != 200 {
		t.Fatal(response.Code, response.Body.String())
	}
	rehearsed := book("rehearsed", rehearsals.Header, "Staging")

	assertDevelopmentRehearsalAudit(t, ctx, production)

	if rehearsed.Code != 200 {
		t.Fatal("the command in the rehearsal is accepted", rehearsed.Code, rehearsed.Body.String())
	}

	assertRehearsalBookingIsolation(t, ctx, production)

	mergeStagingAndWaitForBooking(t, ctx, production)
}

// TestRefusedRehearsalSelectionsAreAuditedWithTheirRefusal runs a production host, where a
// rehearsal without gates can never be selected, and checks that the refusal reaches the audit
// trail in production's event log.
func TestRefusedRehearsalSelectionsAreAuditedWithTheirRefusal(t *testing.T) {
	client, store, ctx := clientFor(t, func(registry *chronicle.Registry) {
		require(t, sdk.RegisterAuditEvents(registry))
	})
	audit, err := sdk.NewAudit(client, sdk.Config{Store: store}, auditing.Logging(nil, nil))
	require(t, err)
	builder, err := arc.NewBuilder(arc.Options{Namespace: "Trials", Audit: audit, Authentication: []authentication.Handler{authentication.HostPrincipal()},
		Switching: rehearsals.SwitchingOptions{AllowRehearsalSwitching: true}})
	require(t, err)
	require(t, builder.WithRehearsal(rehearsals.Definition{Name: "Trial"}))
	app, err := builder.Build()
	require(t, err)
	require(t, app.Start(ctx))
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require(t, app.Shutdown(shutdown))
	})
	ada := identity.NewPrincipal(identity.PrincipalData{ID: "ada", Name: "Ada", AuthenticationType: "test"})
	send := func(path string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil).WithContext(identity.WithPrincipal(ctx, ada))
		for i := 0; i < len(headers); i += 2 {
			request.Header.Set(headers[i], headers[i+1])
		}
		response := httptest.NewRecorder()
		app.ServeHTTP(response, request)
		return response
	}
	response := send("/.cratis/me", rehearsals.Header, "Trial")
	if response.Code != http.StatusForbidden || response.Body.String() != `{"refusal":"forbidden"}` {
		t.Fatal("a rehearsal without gates cannot be selected outside Development", response.Code, response.Body.String())
	}
	if response := send("/.cratis/rehearsals/selectable?purpose=revalidate&rehearsal=Trial"); response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}

	production, err := client.EventStore(ctx, store)
	require(t, err)
	assertRehearsalRefusalsInProduction(t, ctx, production)
}

func assertReactorAppendedInStaging(t *testing.T, ctx context.Context, staging *chronicle.EventStore) {
	t.Helper()
	var confirmed []events.Appended
	deadline := time.Now().Add(20 * time.Second)
	for len(confirmed) != 2 {
		if time.Now().After(deadline) {
			t.Fatal("the reactor's command appends in the rehearsal", len(confirmed))
		}
		time.Sleep(100 * time.Millisecond)
		var err error
		confirmed, err = staging.EventLog().ReadSource(ctx, "trial", eventsequences.SourceFilter{})
		require(t, err)
	}
	var trial TrialConfirmed
	require(t, json.Unmarshal(confirmed[1].Content, &trial))
	switch {
	case confirmed[1].Context.EventType.ID != "TrialConfirmed",
		trial.Rehearsal != "Staging",
		!rehearsals.Name(confirmed[1].Context.Rehearsal).Matches("Staging"),
		confirmed[1].Context.CausedBy.Subject != "[System]":
		t.Fatal("the reactor's command runs in the rehearsal of its event", confirmed[1].Context, trial)
	}
}

func assertRehearsalRefusalsInProduction(t *testing.T, ctx context.Context, production *chronicle.EventStore) {
	t.Helper()
	trail, err := production.EventLog().ReadSource(ctx, "ada", eventsequences.SourceFilter{})
	require(t, err)
	want := []string{"RehearsalSelectionRefused", "RehearsalRevalidationRefused"}
	if len(trail) != len(want) {
		t.Fatal("each refusal is appended to production's event log", trail)
	}
	for i, event := range trail {
		var refused struct {
			Rehearsal string `json:"rehearsal"`
			Refusal   string `json:"refusal"`
		}
		require(t, json.Unmarshal(event.Content, &refused))
		switch {
		case string(event.Context.EventType.ID) != want[i],
			refused.Rehearsal != "Trial",
			refused.Refusal != "forbidden":
			t.Fatal("the audit event carries the refusal", event.Context.EventType.ID, string(event.Content))
		}
	}
}

// bookedRehearsalNames lists the booked names in the handle's event log, each followed by the rehearsal
// its event context carries, if any: "production" or "rehearsed@staging". The kernel
// reports the rehearsal's physical (lowercased) name, so it is compared lowercased.
func bookedRehearsalNames(t *testing.T, ctx context.Context, handle *chronicle.EventStore) []string {
	t.Helper()
	appended, err := handle.EventLog().ReadSource(ctx, "trial", eventsequences.SourceFilter{})
	require(t, err)
	values := []string{}
	for _, event := range appended {
		var booked TrialBooked
		require(t, json.Unmarshal(event.Content, &booked))
		if event.Context.Rehearsal != "" {
			booked.Name += "@" + strings.ToLower(string(event.Context.Rehearsal))
		}
		values = append(values, booked.Name)
	}
	return values
}

func assertDevelopmentRehearsalAudit(t *testing.T, ctx context.Context, production *chronicle.EventStore) {
	t.Helper()
	// The audit trail stays in production.
	trail, err := production.EventLog().ReadSource(ctx, events.SourceID(sdk.AnonymousEventSource), eventsequences.SourceFilter{})
	require(t, err)
	var accepted sdk.NonDefaultContextAccepted
	switch {
	case len(trail) != 1,
		trail[0].Context.EventType.ID != "NonDefaultContextAccepted",
		json.Unmarshal(trail[0].Content, &accepted) != nil,
		accepted.Rehearsal != "Staging",
		accepted.Detail != "Development":
		t.Fatal(trail)
	}
}

func nonProductionBookings(t *testing.T, ctx context.Context, handle *chronicle.EventStore) string {
	t.Helper()
	var rehearsed []string
	for _, name := range bookedRehearsalNames(t, ctx, handle) {
		if name != "production" {
			rehearsed = append(rehearsed, name)
		}
	}
	return strings.Join(rehearsed, ",")
}

func assertRehearsalBookingIsolation(t *testing.T, ctx context.Context, production *chronicle.EventStore) {
	t.Helper()
	// The rehearsal's event store is its own: production's log does not hold the rehearsed
	// event, and the rehearsal's event carries the rehearsal in its context. A rehearsal may
	// also read production's events (it sees production live), but never another rehearsal's.
	staging, err := production.Branches().ForRehearsal(ctx, "Staging")
	require(t, err)
	if got := strings.Join(bookedRehearsalNames(t, ctx, production), ","); got != "production" {
		t.Fatal("work in a rehearsal never lands in production", got)
	}
	if got := nonProductionBookings(t, ctx, staging); got != "rehearsed@staging" {
		t.Fatal("the rehearsal appends to its own event store", bookedRehearsalNames(t, ctx, staging))
	}
	trial, err := production.Branches().ForRehearsal(ctx, branches.RehearsalName("Trial"))
	require(t, err)
	if got := nonProductionBookings(t, ctx, trial); got != "" {
		t.Fatal("each rehearsal has its own event store", bookedRehearsalNames(t, ctx, trial))
	}
}

func mergeStagingAndWaitForBooking(t *testing.T, ctx context.Context, production *chronicle.EventStore) {
	t.Helper()
	require(t, production.Branches().MergeRehearsal(ctx, "Staging"))
	deadline := time.Now().Add(20 * time.Second)
	for strings.Join(bookedRehearsalNames(t, ctx, production), ",") != "production,rehearsed" {
		if time.Now().After(deadline) {
			t.Fatal("the merged rehearsal's events reach production", bookedRehearsalNames(t, ctx, production))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

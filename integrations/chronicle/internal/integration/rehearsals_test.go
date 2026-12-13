//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/auditing"
	"github.com/cratis/arc.go/commands"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/eventsequences"
)

// chronicleGoScopedNamespace names the upstream client defect: Chronicle.Go v0.30.0 ensures a
// rehearsal's namespace ({namespace}~{rehearsal}) as a namespace when it opens its event store,
// and the kernel refuses a namespace name with '~', so no rehearsal event store opens.
const chronicleGoScopedNamespace = "known upstream Chronicle.Go v0.30.0 defect: opening a rehearsal's event store ensures its scoped namespace, which the kernel refuses"

type TrialBooked struct {
	Name string `json:"name"`
}
type BookTrial struct {
	ID   integration.EventSourceID `json:"id"`
	Name string                    `json:"name"`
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
	names := func(handle *chronicle.EventStore) []string {
		t.Helper()
		appended, err := handle.EventLog().ReadSource(ctx, "trial", eventsequences.SourceFilter{})
		require(t, err)
		values := []string{}
		for _, event := range appended {
			var booked TrialBooked
			require(t, json.Unmarshal(event.Content, &booked))
			values = append(values, booked.Name)
		}
		return values
	}
	if response := book("production"); response.Code != 200 {
		t.Fatal(response.Code, response.Body.String())
	}
	rehearsed := book("rehearsed", rehearsals.Header, "Staging")

	// The audit trail stays in production.
	trail, err := production.EventLog().ReadSource(ctx, events.SourceID(sdk.AnonymousEventSource), eventsequences.SourceFilter{})
	require(t, err)
	var accepted sdk.NonDefaultContextAccepted
	if len(trail) != 1 || trail[0].Context.EventType.ID != "NonDefaultContextAccepted" || json.Unmarshal(trail[0].Content, &accepted) != nil ||
		accepted.Rehearsal != "Staging" || accepted.Detail != "Development" {
		t.Fatal(trail)
	}

	staging, err := production.Branches().ForRehearsal(ctx, "Staging")
	var refused *chronicle.EnvelopeError
	if errors.As(err, &refused) && len(refused.ValidationResults) == 1 && strings.Contains(refused.ValidationResults[0].Message, "must not contain '~'") {
		if rehearsed.Code == 200 || strings.Join(names(production), ",") != "production" {
			t.Fatal("work in a rehearsal never lands in production", rehearsed.Code, names(production))
		}
		knownKernelDefectObserved(t, chronicleGoScopedNamespace, err, rehearsed.Body.String())
	}
	require(t, err)
	if rehearsed.Code != 200 || strings.Join(names(production), ",") != "production" || strings.Join(names(staging), ",") != "rehearsed" {
		t.Fatal("the rehearsal appends to its own event store", rehearsed.Code, rehearsed.Body.String(), names(production), names(staging))
	}
	require(t, production.Branches().MergeRehearsal(ctx, "Staging"))
	deadline := time.Now().Add(20 * time.Second)
	for strings.Join(names(production), ",") != "production,rehearsed" {
		if time.Now().After(deadline) {
			t.Fatal("the merged rehearsal's events reach production", names(production))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

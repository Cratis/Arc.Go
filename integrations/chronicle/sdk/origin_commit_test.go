// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package sdk

import (
	"context"
	"errors"
	"testing"

	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/eventsequences"
	"github.com/cratis/chronicle.go/transactions"
)

type originTransport struct {
	transport
	resolver eventsequences.AppendOriginResolver
}

func (t *originTransport) AppendOriginResolver() eventsequences.AppendOriginResolver {
	return t.resolver
}

func TestUnitCommitBypassesResolverAndCannotCountAsImmediateAppend(t *testing.T) {
	catalog := originCatalogForTest(t)
	resolved := 0
	connection := &originTransport{resolver: func(context.Context) (eventsequences.Origin, bool, error) {
		resolved++
		return eventsequences.Origin{}, true, errors.New("private resolver failure")
	}}
	sequence := originSequenceForTest(t, catalog, connection)
	immediate := eventsequences.NewOrigin()
	ctx := eventsequences.WithOrigin(t.Context(), immediate)
	var observed eventsequences.Origin
	stopAll := sequence.OnAppend(func(n eventsequences.AppendNotification) { observed = n.Origin })
	defer stopAll()
	calls := 0
	stopImmediate := subscribeAppends(sequence.OnAppend, immediate, func(integration.CommitResult, error) { calls++ })
	defer stopImmediate()
	unit, owner, err := transactions.Begin(auditContext(ctx), sequence)
	if err != nil {
		t.Fatal(err)
	}
	participant := participant{unit: unit, coordinates: integration.Coordinates{Store: "store", Namespace: "tenant", Sequence: "event-log"}}
	if err := participant.Stage(ctx, integration.Batch{Entries: []integration.Entry{{Source: "source", Event: event{Name: "event"}}}, Scopes: []integration.LabeledScope{{Label: "source", Expectation: integration.Expectation{Kind: integration.NoCheck}}}}); err != nil {
		t.Fatal(err)
	}
	result, err := owner.Commit(ctx)
	switch {
	case err != nil, result.Err() != nil, connection.calls != 1, resolved != 0, calls != 0,
		observed == immediate, observed == (eventsequences.Origin{}), observed != unit.Origin():
		t.Fatal(result, err, connection.calls, resolved, calls, observed)
	}
}

func TestResolverErrorAndPanicFailBeforeDispatchWithoutLeakingPayload(t *testing.T) {
	for _, panicked := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "panic"}[panicked], func(t *testing.T) {
			catalog := originCatalogForTest(t)
			secret := errors.New("private payload")
			connection := &originTransport{resolver: func(context.Context) (eventsequences.Origin, bool, error) {
				if panicked {
					panic(secret)
				}
				return eventsequences.NewOrigin(), false, secret
			}}
			sequence := originSequenceForTest(t, catalog, connection)
			notified := false
			stop := sequence.OnAppend(func(eventsequences.AppendNotification) { notified = true })
			defer stop()
			result, err := sequence.AppendBatch(eventsequences.WithOrigin(t.Context(), eventsequences.NewOrigin()), []eventsequences.Entry{{Source: "source", Event: event{Name: "event"}}})
			var failure *eventsequences.AppendOriginResolutionError
			switch {
			case !errors.As(err, &failure), failure.Panicked != panicked, errors.Is(err, secret),
				connection.calls != 0, notified, result.Disposition != eventsequences.Rejected:
				t.Fatal(result, err, connection.calls, notified)
			}
		})
	}
}

func originCatalogForTest(t *testing.T) *events.Catalog {
	definition, err := events.Define[event]()
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := events.NewCatalog(definition.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func originSequenceForTest(t *testing.T, catalog *events.Catalog, connection *originTransport) *eventsequences.Sequence {
	sequence, err := eventsequences.New("store", "tenant", "event-log", catalog, connection)
	if err != nil {
		t.Fatal(err)
	}
	return sequence
}

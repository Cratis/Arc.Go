// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package sdk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cratis/arc.go/auditing"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/branches"
	"github.com/cratis/chronicle.go/events"
)

type registered struct {
	production chronicle.Namespace
	rehearsal  branches.RehearsalName
	allowMerge bool
}

func TestRehearsalsAreRegisteredOncePerNamespaceWithTheirMergeSetting(t *testing.T) {
	var mu sync.Mutex
	var calls []registered
	failures := 1
	var logs bytes.Buffer
	r, err := newRegistrations([]Rehearsal{{Name: "Staging", AllowMerge: true}}, slog.New(slog.NewTextHandler(&logs, nil)), func(_ context.Context, production chronicle.Namespace, rehearsal branches.RehearsalName, allowMerge bool) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, registered{production, rehearsal, allowMerge})
		if failures > 0 {
			failures--
			return errors.New("the kernel is starting")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.ensure(t.Context(), "acme", "staging")
	if !strings.Contains(logs.String(), "tried again") {
		t.Fatal("a failed registration is logged, never failing the work", logs.String())
	}
	var wait sync.WaitGroup
	for range 4 {
		wait.Go(func() { r.ensure(t.Context(), "acme", "STAGING") })
	}
	wait.Wait()
	r.ensure(t.Context(), "other", "Trial")
	want := []registered{{"acme", "Staging", true}, {"acme", "Staging", true}, {"other", "Trial", false}}
	switch {
	case len(calls) != len(want), calls[0] != want[0], calls[1] != want[1], calls[2] != want[2]:
		t.Fatal(calls)
	}
	if _, err := newRegistrations([]Rehearsal{{Name: "Staging"}, {Name: "staging"}}, nil, nil); !errors.Is(err, integration.ErrInvalid) {
		t.Fatal("a rehearsal is configured once", err)
	}
	if _, err := newRegistrations([]Rehearsal{{Name: "Main"}}, nil, nil); !errors.Is(err, integration.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestReactorsEnterTheRehearsalOfTheirEvent(t *testing.T) {
	declared, err := rehearsals.NewSet(rehearsals.Definition{Name: "Staging", Description: "Against partners' test systems"})
	if err != nil {
		t.Fatal(err)
	}
	inherited := rehearsals.WithContext(t.Context(), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Elsewhere"}})
	for _, c := range []struct {
		event events.Context
		want  rehearsals.Name
	}{
		{events.Context{Namespace: "acme~staging", Rehearsal: "Staging"}, "Staging"},
		{events.Context{Namespace: "acme~staging~abcdefghij", Rehearsal: "Staging", Branch: &branches.Reference{}}, "Staging"},
		{events.Context{Rehearsal: "Staging"}, "Staging"},
		{events.Context{Namespace: "acme~main~abcdefghij", Branch: &branches.Reference{}}, ""},
		{events.Context{Namespace: "acme"}, ""},
	} {
		entered := EnterRehearsal(inherited, declared, c.event)
		assertRehearsalEventContext(t, entered, c.event, c.want)
		assertRehearsalBranchContext(t, entered, c.event)
	}
}

func assertRehearsalEventContext(t *testing.T, ctx context.Context, event events.Context, want rehearsals.Name) {
	t.Helper()
	current := rehearsals.FromContext(ctx)
	switch {
	case current.Name() != want, want != "" && current.Rehearsal.Description != "Against partners' test systems":
		t.Fatal(event, current)
	}
}

func assertRehearsalBranchContext(t *testing.T, ctx context.Context, event events.Context) {
	t.Helper()
	branch, inBranch := integration.BranchFrom(ctx)
	switch {
	case inBranch != (event.Branch != nil), inBranch && string(branch) != string(event.Namespace):
		t.Fatal("an event in a branch runs in the branch", event, branch)
	}
}

func TestEveryAuditedActionHasItsEvent(t *testing.T) {
	assertAuditActionTypes(t)
	assertAuditEventRefusals(t)
	if _, err := auditEventFor(auditing.Record{Action: auditing.Action(1)}); !errors.Is(err, integration.ErrUnsupported) {
		t.Fatal(err)
	}
	registry := chronicle.NewRegistry()
	if err := RegisterAuditEvents(registry); err != nil {
		t.Fatal(err)
	}
	client, err := chronicle.NewClient(chronicle.WithRegistry(registry))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	assertRegisteredRehearsalAuditEvent(t, client)
	if _, err := NewAudit(client, Config{Store: "store"}, auditing.Logging(nil, nil)); err != nil {
		t.Fatal(err)
	}
	bare, err := chronicle.NewClient()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bare.Close() }()
	if _, err := NewAudit(bare, Config{Store: "store"}, auditing.Logging(nil, nil)); !errors.Is(err, integration.ErrNotRegistered) {
		t.Fatal("the events must be registered", err)
	}
}

func assertAuditActionTypes(t *testing.T) {
	t.Helper()
	for _, action := range []auditing.Action{
		auditing.RehearsalSelectionConfirmed, auditing.RehearsalSelectionRefused, auditing.RehearsalRevalidationRefused,
		auditing.TenantSelectionConfirmed, auditing.TenantSelectionRefused, auditing.TenantRevalidationRefused,
		auditing.NonDefaultContextAccepted, auditing.AvailabilityOverridesUsed,
	} {
		event, err := auditEventFor(auditing.Record{Action: action, Tenant: "acme", Rehearsal: "Staging", Detail: "narrow"})
		if err != nil || fmt.Sprintf("%T", event) != "sdk."+action.String() {
			t.Fatal(action, event, err)
		}
	}
}

func assertAuditEventRefusals(t *testing.T) {
	t.Helper()
	for _, action := range []auditing.Action{auditing.RehearsalSelectionRefused, auditing.RehearsalRevalidationRefused} {
		event, _ := auditEventFor(auditing.Record{Action: action, Rehearsal: "Staging", Refusal: "not-available"})
		if refusal := reflect.ValueOf(event).FieldByName("Refusal").String(); refusal != "not-available" {
			t.Fatal(action, "carries the refusal", refusal)
		}
	}
}

func assertRegisteredRehearsalAuditEvent(t *testing.T, client *chronicle.Client) {
	t.Helper()
	catalog, _, err := client.Catalogs("store")
	if err != nil {
		t.Fatal(err)
	}
	descriptor, ok := catalog.Lookup(RehearsalSelectionRefused{})
	switch {
	case !ok, descriptor.Ref().ID != "RehearsalSelectionRefused", descriptor.Ref().Generation != 1:
		t.Fatal("the event has the identifier every Arc appends", descriptor.Ref())
	}
	if body, err := descriptor.Marshal(RehearsalSelectionRefused{Tenant: "acme", Rehearsal: "Staging", Refusal: "forbidden"}); err != nil ||
		string(body) != `{"tenant":"acme","rehearsal":"Staging","detail":"","refusal":"forbidden"}` {
		t.Fatal(string(body), err)
	}
}

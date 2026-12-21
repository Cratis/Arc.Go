// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package sdk

import (
	"context"
	"errors"
	"testing"
	"time"

	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/branches"
	"github.com/cratis/chronicle.go/events"
)

// recordedCatalog records what Branches asks of a production namespace's catalog.
type recordedCatalog struct {
	namespace chronicle.Namespace
	calls     *[]string
}

func (c recordedCatalog) record(call string) {
	*c.calls = append(*c.calls, string(c.namespace)+" "+call)
}

func (c recordedCatalog) Start(_ context.Context, name branches.Name, id branches.ID, _ branches.Lease, tags ...string) (*chronicle.Branch, error) {
	c.record("start " + string(name) + "/" + string(id) + " " + tags[0])
	return nil, nil
}

func (c recordedCatalog) StartFromRehearsal(_ context.Context, rehearsal branches.RehearsalName, name branches.Name, id branches.ID, _ branches.Lease, _ ...string) (*chronicle.Branch, error) {
	c.record("start " + string(name) + "/" + string(id) + " from " + string(rehearsal))
	return nil, nil
}

func (c recordedCatalog) Get(_ context.Context, name branches.Name, id branches.ID) (*chronicle.Branch, bool, error) {
	c.record("get " + string(name) + "/" + string(id))
	return nil, false, nil
}

func (c recordedCatalog) ListOpen(_ context.Context, name branches.Name) ([]*chronicle.Branch, error) {
	c.record("open " + string(name))
	return nil, nil
}

func (c recordedCatalog) MergeRehearsal(_ context.Context, rehearsal branches.RehearsalName, _ ...events.SequenceNumber) error {
	c.record("merge " + string(rehearsal))
	return nil
}

func branchesForTest(t *testing.T, config Config) (*Branches, *[]string) {
	t.Helper()
	client, err := chronicle.NewClient()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	declared, err := rehearsals.NewSet(rehearsals.Definition{Name: "Staging"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBranches(client, config, declared)
	if err != nil {
		t.Fatal(err)
	}
	calls := &[]string{}
	b.production = func(_ context.Context, namespace chronicle.Namespace) (catalog, error) {
		return recordedCatalog{namespace, calls}, nil
	}
	b.rehearsals.register = func(_ context.Context, namespace chronicle.Namespace, rehearsal branches.RehearsalName, allowMerge bool) error {
		merge := ""
		if allowMerge {
			merge = " allowing merge"
		}
		*calls = append(*calls, string(namespace)+" register "+string(rehearsal)+merge)
		return nil
	}
	return b, calls
}

func TestBranchesStartFromTheRehearsalTheWorkRunsIn(t *testing.T) {
	b, calls := branchesForTest(t, Config{Store: "store", Rehearsals: []Rehearsal{{Name: "Staging", AllowMerge: true}}})
	lease := branches.Lease{Duration: time.Hour, GracePeriod: time.Hour}
	acme, err := tenancy.ParseID("acme")
	if err != nil {
		t.Fatal(err)
	}
	staging := rehearsals.WithContext(tenancy.WithTenant(t.Context(), acme), rehearsals.Context{Rehearsal: rehearsals.Definition{Name: "Staging"}})
	for _, ctx := range []context.Context{t.Context(), staging} {
		if _, err := b.Start(ctx, "Simulation", "s-1", lease, "pricing"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.StartFromRehearsal(t.Context(), "staging", "Simulation", "s-2", lease); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Get(staging, "Simulation", "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ListOpen(staging, "Simulation"); err != nil {
		t.Fatal(err)
	}
	if err := b.MergeRehearsal(t.Context(), "staging"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Default start Simulation/s-1 pricing",
		"acme register Staging allowing merge", "acme start Simulation/s-1 from Staging",
		"Default register Staging allowing merge", "Default start Simulation/s-2 from Staging",
		"acme get Simulation/s-1", "acme open Simulation", "Default merge Staging",
	}
	assertBranchCatalogCalls(t, *calls, want)
}

func assertBranchCatalogCalls(t *testing.T, calls, want []string) {
	t.Helper()
	if len(calls) != len(want) {
		t.Fatal(calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatal("branches work on the catalog of the tenant's production namespace", calls)
		}
	}
}

func TestBranchesRefuseABranchInABranch(t *testing.T) {
	b, calls := branchesForTest(t, Config{Store: "store"})
	lease := branches.Lease{Duration: time.Hour, GracePeriod: time.Hour}
	for _, namespace := range []integration.Namespace{"Default~main~abcdefghij", "Default~staging~abcdefghij"} {
		inBranch, err := integration.EnterBranch(t.Context(), nil, namespace)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Start(inBranch, "Simulation", "s-1", lease); !errors.Is(err, integration.ErrBranchCannotStartInABranch) {
			t.Fatal(namespace, err)
		}
		if _, err := b.StartFromRehearsal(inBranch, "Staging", "Simulation", "s-1", lease); !errors.Is(err, integration.ErrBranchCannotStartInABranch) {
			t.Fatal(namespace, err)
		}
	}
	if len(*calls) != 0 {
		t.Fatal("nothing reaches Chronicle", *calls)
	}
}

func TestBranchesRefuseWhatCannotAddressAProductionNamespace(t *testing.T) {
	lease := branches.Lease{Duration: time.Hour, GracePeriod: time.Hour}
	scoped, calls := branchesForTest(t, Config{Store: "store", Namespace: func(tenancy.ID) (chronicle.Namespace, error) { return "Default~staging", nil }})
	if _, err := scoped.Start(t.Context(), "Simulation", "s-1", lease); !errors.Is(err, integration.ErrMismatch) {
		t.Fatal("a namespace mapping must select production", err)
	}
	if _, err := scoped.StartFromRehearsal(t.Context(), "Production", "Simulation", "s-1", lease); !errors.Is(err, integration.ErrInvalid) {
		t.Fatal("only a valid rehearsal name", err)
	}
	if len(*calls) != 0 {
		t.Fatal(*calls)
	}
	if _, err := NewBranches(nil, Config{Store: "store"}, nil); !errors.Is(err, integration.ErrInvalid) {
		t.Fatal(err)
	}
}

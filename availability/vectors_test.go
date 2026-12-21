// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/cratis/arc.go/availability"
)

type vectorFile struct {
	Format   string          `json:"format"`
	Version  int             `json:"version"`
	Manifest json.RawMessage `json:"manifest"`
	Cases    []vectorCase    `json:"cases"`
}

type vectorCase struct {
	Name    string `json:"name"`
	Part    string `json:"part"`
	Context struct {
		Tenant    string         `json:"tenant"`
		User      string         `json:"user"`
		Audiences []string       `json:"audiences"`
		Suspended []string       `json:"suspended"`
		Values    map[string]any `json:"values"`
	} `json:"context"`
	Arguments *json.RawMessage `json:"arguments"`
	Expect    struct {
		Available bool   `json:"available"`
		Reason    string `json:"reason"`
	} `json:"expect"`
}

func TestSharedVectors(t *testing.T) {
	data, err := os.ReadFile("testdata/gates.json")
	if err != nil {
		t.Fatal(err)
	}
	var file vectorFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	switch {
	case file.Format != "cratis-availability-vectors", file.Version != 1, len(file.Cases) == 0:
		t.Fatalf("unexpected vector file: %s v%d with %d cases", file.Format, file.Version, len(file.Cases))
	}
	manifest, err := availability.DecodeManifest(file.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			assertAvailabilityVectorCase(t, manifest, c)
		})
	}
}

func assertAvailabilityVectorCase(t *testing.T, manifest *availability.Manifest, c vectorCase) {
	t.Helper()
	mc := availability.ManifestContext{Tenant: c.Context.Tenant, User: c.Context.User, Audiences: c.Context.Audiences, Suspended: c.Context.Suspended, Values: c.Context.Values}
	if c.Arguments != nil {
		var arguments any
		if err := json.Unmarshal(*c.Arguments, &arguments); err != nil {
			t.Fatal(err)
		}
		mc.Arguments = arguments
	}
	decision, err := manifest.Decide(context.Background(), c.Part, mc)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Available != c.Expect.Available {
		t.Fatalf("available = %v, want %v (causes %v)", decision.Available, c.Expect.Available, decision.Causes)
	}
	if !c.Expect.Available && decision.Reason() != c.Expect.Reason {
		t.Fatalf("reason = %q, want %q", decision.Reason(), c.Expect.Reason)
	}
}

func TestManifestRefusesDocumentsThatAreNotVersionOne(t *testing.T) {
	for _, document := range []string{`{"format":"cratis-availability-manifest","version":2}`, `not json`} {
		if _, err := availability.DecodeManifest([]byte(document)); err == nil {
			t.Fatalf("%s was accepted", document)
		}
	}
}
